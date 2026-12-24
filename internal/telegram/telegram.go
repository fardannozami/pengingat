// Package telegram adalah klien Bot API minimal.
package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

type Client struct {
	base string
	http *http.Client
}

func New(apiBase, token string) *Client {
	return &Client{apiBase + "/bot" + token + "/", &http.Client{Timeout: 65 * time.Second}}
}

type (
	User struct {
		ID        int64  `json:"id"`
		FirstName string `json:"first_name"`
		Username  string `json:"username"`
	}
	Chat struct {
		ID   int64  `json:"id"`
		Type string `json:"type"`
	}
	Message struct {
		ID      int64    `json:"message_id"`
		From    *User    `json:"from"`
		Chat    Chat     `json:"chat"`
		Text    string   `json:"text"`
		Caption string   `json:"caption"`
		ReplyTo *Message `json:"reply_to_message"`
	}
	Callback struct {
		ID      string   `json:"id"`
		From    User     `json:"from"`
		Message *Message `json:"message"`
		Data    string   `json:"data"`
	}
	Update struct {
		ID       int64     `json:"update_id"`
		Message  *Message  `json:"message"`
		Callback *Callback `json:"callback_query"`
	}
	Button struct {
		Text string `json:"text"`
		Data string `json:"callback_data,omitempty"`
		URL  string `json:"url,omitempty"`
	}
	Error struct {
		Code       int
		Desc       string
		RetryAfter int
	}
)

func (e *Error) Error() string { return fmt.Sprintf("telegram %d: %s", e.Code, e.Desc) }

// Blocked berarti pengguna memblokir bot atau akunnya sudah tidak ada.
func Blocked(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == http.StatusForbidden
}

func (c *Client) call(ctx context.Context, method string, params, out any) error {
	body, err := json.Marshal(params)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.base+method, bytes.NewReader(body))
	if err != nil {
		return errors.New("telegram: URL tidak valid")
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		// url.Error memuat URL lengkap, termasuk token bot. Jangan sampai masuk log.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("telegram %s: %w", method, err)
	}
	defer res.Body.Close()
	var r struct {
		OK          bool            `json:"ok"`
		Result      json.RawMessage `json:"result"`
		ErrorCode   int             `json:"error_code"`
		Description string          `json:"description"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	if err := json.NewDecoder(res.Body).Decode(&r); err != nil {
		return fmt.Errorf("telegram %s: respons HTTP %d tidak terbaca", method, res.StatusCode)
	}
	if !r.OK {
		return &Error{r.ErrorCode, r.Description, r.Parameters.RetryAfter}
	}
	if out != nil {
		return json.Unmarshal(r.Result, out)
	}
	return nil
}

func (c *Client) Me(ctx context.Context) (u User, err error) {
	err = c.call(ctx, "getMe", struct{}{}, &u)
	return
}

func (c *Client) Updates(ctx context.Context, offset int64) (u []Update, err error) {
	err = c.call(ctx, "getUpdates", map[string]any{
		"offset": offset, "timeout": 50, "allowed_updates": []string{"message", "callback_query"},
	}, &u)
	return
}

func (c *Client) Send(ctx context.Context, chat int64, html string, rows ...[]Button) (int64, error) {
	p := map[string]any{"chat_id": chat, "text": html, "parse_mode": "HTML",
		"link_preview_options": map[string]bool{"is_disabled": true}}
	if len(rows) > 0 {
		p["reply_markup"] = map[string]any{"inline_keyboard": rows}
	}
	var m Message
	err := c.call(ctx, "sendMessage", p, &m)
	return m.ID, err
}

// Ask mengirim pertanyaan yang langsung membuka kolom balasan.
func (c *Client) Ask(ctx context.Context, chat int64, html, placeholder string) (int64, error) {
	var m Message
	err := c.call(ctx, "sendMessage", map[string]any{"chat_id": chat, "text": html, "parse_mode": "HTML",
		"reply_markup": map[string]any{"force_reply": true, "input_field_placeholder": placeholder}}, &m)
	return m.ID, err
}

// Edit mengganti teks sekaligus menghapus tombol.
func (c *Client) Edit(ctx context.Context, chat, msg int64, html string) error {
	return c.call(ctx, "editMessageText", map[string]any{"chat_id": chat, "message_id": msg, "text": html, "parse_mode": "HTML"}, nil)
}

func (c *Client) Delete(ctx context.Context, chat, msg int64) error {
	return c.call(ctx, "deleteMessage", map[string]any{"chat_id": chat, "message_id": msg}, nil)
}

func (c *Client) Answer(ctx context.Context, id, text string) error {
	return c.call(ctx, "answerCallbackQuery", map[string]any{"callback_query_id": id, "text": text}, nil)
}

func (c *Client) SetCommands(ctx context.Context, cmds [][2]string) error {
	list := []map[string]string{}
	for _, x := range cmds {
		list = append(list, map[string]string{"command": x[0], "description": x[1]})
	}
	return c.call(ctx, "setMyCommands", map[string]any{"commands": list}, nil)
}
