// Package gcal menulis pengingat ke kalender khusus buatan aplikasi. Izin yang
// diminta hanya calendar.app.created, jadi kalender lain milik pengguna tidak terbaca.
package gcal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/fardannozami/pengingat/internal/schedule"
)

const scope = "https://www.googleapis.com/auth/calendar.app.created"

type Client struct {
	OAuth     *oauth2.Config
	API       string
	RevokeURL string
}

// New mengembalikan nil bila Google belum dikonfigurasi.
func New(id, secret, baseURL string) *Client {
	if id == "" || secret == "" {
		return nil
	}
	return &Client{&oauth2.Config{ClientID: id, ClientSecret: secret, RedirectURL: baseURL + "/google/callback", Scopes: []string{scope},
		Endpoint: oauth2.Endpoint{AuthURL: "https://accounts.google.com/o/oauth2/v2/auth", TokenURL: "https://oauth2.googleapis.com/token", AuthStyle: oauth2.AuthStyleInParams}},
		"https://www.googleapis.com/calendar/v3", "https://oauth2.googleapis.com/revoke"}
}

var (
	ErrRevoked    = errors.New("akses Google Calendar sudah dicabut")
	ErrNoCalendar = errors.New("kalender Pengingat tidak ditemukan")
	ErrScope      = errors.New("izin kalender tidak diberikan")
)

func (c *Client) AuthURL(state string) string {
	return c.OAuth.AuthCodeURL(state, oauth2.AccessTypeOffline, oauth2.ApprovalForce)
}

// Exchange menukar kode menjadi refresh token.
func (c *Client) Exchange(ctx context.Context, code string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	t, err := c.OAuth.Exchange(ctx, code)
	if err != nil {
		return "", errors.New("penukaran kode Google gagal")
	}
	if s, _ := t.Extra("scope").(string); !strings.Contains(s, scope) || t.RefreshToken == "" {
		return "", ErrScope
	}
	return t.RefreshToken, nil
}

func (c *Client) Revoke(ctx context.Context, refresh string) error {
	req, err := http.NewRequestWithContext(ctx, "POST", c.RevokeURL, strings.NewReader(url.Values{"token": {refresh}}.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	res.Body.Close()
	// 400 berarti token memang sudah tidak berlaku.
	if res.StatusCode != 200 && res.StatusCode != 400 {
		return fmt.Errorf("pencabutan akses Google membalas HTTP %d", res.StatusCode)
	}
	return nil
}

func (c *Client) do(ctx context.Context, refresh, method, path string, in, out any) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.API+path, body)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.OAuth.Client(ctx, &oauth2.Token{RefreshToken: refresh}).Do(req)
	if err != nil {
		var re *oauth2.RetrieveError
		if errors.As(err, &re) && re.ErrorCode == "invalid_grant" {
			return 0, ErrRevoked
		}
		return 0, errors.New("Google Calendar tidak bisa dihubungi")
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		return res.StatusCode, fmt.Errorf("Google Calendar membalas HTTP %d", res.StatusCode)
	}
	if out != nil {
		return res.StatusCode, json.NewDecoder(res.Body).Decode(out)
	}
	return res.StatusCode, nil
}

// EnsureCalendar memakai kalender lama bila masih ada, atau membuat yang baru.
func (c *Client) EnsureCalendar(ctx context.Context, refresh, id, tz string) (string, error) {
	if id != "" {
		code, err := c.do(ctx, refresh, "GET", "/calendars/"+url.PathEscape(id), nil, nil)
		if err == nil {
			return id, nil
		}
		// 403 terjadi bila pengguna menghubungkan akun Google yang berbeda.
		if code != 404 && code != 403 && code != 410 {
			return "", err
		}
	}
	var out struct {
		ID string `json:"id"`
	}
	_, err := c.do(ctx, refresh, "POST", "/calendars", map[string]string{"summary": "Pengingat", "timeZone": tz}, &out)
	return out.ID, err
}

type Event struct {
	ID           int64
	Title, Notes string
	Rule         schedule.Rule
	TZ           string
	AllDay       bool
}

// eventID tetap untuk tiap pengingat, jadi percobaan ulang tidak membuat acara ganda.
func eventID(id int64) string { return fmt.Sprintf("ingat%08d", id) }

func (c *Client) Insert(ctx context.Context, refresh, cal string, e Event) error {
	start, end := map[string]string{}, map[string]string{}
	if a := e.Rule.Anchor; e.AllDay {
		start["date"], end["date"] = a.Format(time.DateOnly), a.AddDate(0, 0, 1).Format(time.DateOnly)
	} else {
		start["dateTime"], end["dateTime"] = a.Format(time.RFC3339), a.Add(time.Hour).Format(time.RFC3339)
		start["timeZone"], end["timeZone"] = e.TZ, e.TZ
	}
	body := map[string]any{"id": eventID(e.ID), "summary": e.Title, "description": e.Notes, "start": start, "end": end,
		// Notifikasi sudah dikirim lewat Telegram.
		"reminders": map[string]any{"useDefault": false}}
	if rr := e.Rule.RRule(); rr != "" {
		body["recurrence"] = []string{rr}
	}
	code, err := c.do(ctx, refresh, "POST", "/calendars/"+url.PathEscape(cal)+"/events", body, nil)
	switch code {
	case 409:
		return nil
	case 404:
		return ErrNoCalendar
	}
	return err
}

func (c *Client) Delete(ctx context.Context, refresh, cal string, id int64) error {
	code, err := c.do(ctx, refresh, "DELETE", "/calendars/"+url.PathEscape(cal)+"/events/"+eventID(id), nil, nil)
	if code == 404 || code == 410 {
		return nil
	}
	return err
}
