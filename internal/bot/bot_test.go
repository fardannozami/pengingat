package bot_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/fardannozami/pengingat/internal/ai"
	"github.com/fardannozami/pengingat/internal/bot"
	"github.com/fardannozami/pengingat/internal/config"
	"github.com/fardannozami/pengingat/internal/gcal"
	"github.com/fardannozami/pengingat/internal/secret"
	"github.com/fardannozami/pengingat/internal/store"
	"github.com/fardannozami/pengingat/internal/telegram"
	"github.com/fardannozami/pengingat/internal/web"
)

type call struct {
	Method string
	Body   map[string]any
}

func (c call) text() string { s, _ := c.Body["text"].(string); return s }

// button mengembalikan callback_data tombol dengan label tertentu.
func (c call) button(t *testing.T, name string) string {
	t.Helper()
	var m struct {
		R struct {
			K [][]telegram.Button `json:"inline_keyboard"`
		} `json:"reply_markup"`
	}
	raw, _ := json.Marshal(c.Body)
	json.Unmarshal(raw, &m)
	for _, row := range m.R.K {
		for _, b := range row {
			if b.Text == name {
				return b.Data + b.URL
			}
		}
	}
	t.Fatalf("tombol %q tidak ada di %s", name, raw)
	return ""
}

type env struct {
	*testing.T
	b      *bot.Bot
	web    http.Handler
	mu     sync.Mutex
	calls  []call
	gcalls []call
	reply  string // jawaban AI berikutnya
	aiCode int
	tgCode int
	now    time.Time
	msg    int64
	exec   func(string)
}

func setup(t *testing.T) *env {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL kosong")
	}
	ctx := context.Background()
	// Tiap tes memakai schema sendiri, jadi database lain tidak tersentuh.
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	schema := "t_" + secret.Token(6)
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	sep := "?"
	if strings.Contains(url, "?") {
		sep = "&"
	}
	st, err := store.Open(ctx, url+sep+"search_path="+schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		st.Close()
		conn.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
		conn.Close(ctx)
	})

	e := &env{T: t, exec: func(q string) {
		if _, err := conn.Exec(ctx, "SET search_path="+schema+"; "+q); err != nil {
			t.Fatal(err)
		}
	}, aiCode: 200, msg: 1000, now: time.Date(2026, 12, 25, 3, 0, 0, 0, time.UTC)} // 10.00 WIB
	srv := httptest.NewServer(http.HandlerFunc(e.fake))
	t.Cleanup(srv.Close)
	box, _ := secret.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	a := ai.New("m", "m")
	for k, p := range a.Providers {
		p.URL = srv.URL + "/ai"
		a.Providers[k] = p
	}
	cfg := config.Config{BaseURL: "https://ingat.test", EmailDomain: "in.test", EmailSecret: "rahasia-webhook-panjang-sekali"}
	cal := gcal.New("id", "secret", cfg.BaseURL)
	cal.API, cal.RevokeURL, cal.OAuth.Endpoint.TokenURL = srv.URL+"/gcal", srv.URL+"/gcal/revoke", srv.URL+"/token"
	e.b = &bot.Bot{TG: telegram.New(srv.URL, "TOKEN"), Store: st, AI: a, Cal: cal, Box: box, Cfg: cfg, Now: func() time.Time { return e.now }}
	e.web = (&web.Server{Bot: e.b, BotUsername: "ingat_bot"}).Handler()
	return e
}

func (e *env) fake(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var body map[string]any
	if r.URL.Path != "/token" {
		json.NewDecoder(r.Body).Decode(&body)
	}
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.URL.Path == "/ai":
		w.WriteHeader(e.aiCode)
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": e.reply}}}})
	case r.URL.Path == "/token":
		fmt.Fprint(w, `{"access_token":"a","refresh_token":"r","expires_in":3600,"token_type":"Bearer","scope":"https://www.googleapis.com/auth/calendar.app.created"}`)
	case strings.HasPrefix(r.URL.Path, "/gcal"):
		e.gcalls = append(e.gcalls, call{r.Method + " " + strings.TrimPrefix(r.URL.Path, "/gcal"), body})
		fmt.Fprint(w, `{"id":"cal1"}`)
	default:
		m := strings.TrimPrefix(r.URL.Path, "/botTOKEN/")
		if m == "sendMessage" && e.tgCode != 0 {
			fmt.Fprintf(w, `{"ok":false,"error_code":%d,"description":"x"}`, e.tgCode)
			return
		}
		e.msg++
		e.calls = append(e.calls, call{m, body})
		fmt.Fprintf(w, `{"ok":true,"result":{"message_id":%d}}`, e.msg)
	}
}

func (e *env) lastID() int64 { e.mu.Lock(); defer e.mu.Unlock(); return e.msg }

// last mengembalikan panggilan terakhir dengan metode tertentu.
func (e *env) last(method string) call {
	e.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	for i := len(e.calls) - 1; i >= 0; i-- {
		if e.calls[i].Method == method {
			return e.calls[i]
		}
	}
	e.Fatalf("tidak ada %s", method)
	return call{}
}

func (e *env) count(method string) (n int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, c := range e.calls {
		if c.Method == method {
			n++
		}
	}
	return
}

func (e *env) from(user int64, text string, replyTo int64) {
	m := &telegram.Message{ID: 1, From: &telegram.User{ID: user, FirstName: "Budi <b>"}, Chat: telegram.Chat{ID: user, Type: "private"}, Text: text}
	if replyTo != 0 {
		m.ReplyTo = &telegram.Message{ID: replyTo}
	}
	e.b.Handle(context.Background(), telegram.Update{Message: m})
}
func (e *env) send(text string) { e.from(7, text, 0) }
func (e *env) tapAs(user int64, data string) {
	e.b.Handle(context.Background(), telegram.Update{Callback: &telegram.Callback{ID: "q", From: telegram.User{ID: user}, Data: data,
		Message: &telegram.Message{ID: 5, Chat: telegram.Chat{ID: user, Type: "private"}}}})
}
func (e *env) tap(data string) { e.tapAs(7, data) }
func (e *env) has(c call, parts ...string) {
	e.Helper()
	for _, p := range parts {
		if !strings.Contains(c.text(), p) {
			e.Errorf("%q tidak memuat %q", c.text(), p)
		}
	}
}
func (e *env) run(step func(context.Context) (bool, error)) bool {
	e.Helper()
	found, err := step(context.Background())
	if err != nil {
		e.Fatal(err)
	}
	return found
}
func (e *env) withAI() {
	e.reply = `{"ok":true}`
	e.send("gsk_abcdefghijklmnopqrstuvwxyz0123456789")
	e.has(e.last("sendMessage"), "Groq terpasang")
}

func TestReminderLifecycle(t *testing.T) {
	e := setup(t)
	e.send("bayar listrik tiap tanggal 20")
	e.has(e.last("sendMessage"), "/ai")
	e.withAI()
	if e.count("deleteMessage") != 1 {
		t.Error("pesan berisi key harus dihapus")
	}
	e.reply = `{"items":[{"kind":"reminder","title":"Bayar listrik <PLN>","date":"2027-01-20","freq":"monthly","every":1}]}`
	e.send("bayar listrik tiap tanggal 20")
	p := e.last("sendMessage")
	e.has(p, "Simpan ini?", "&lt;PLN&gt;", "Rabu, 20 Januari 2027, tiap bulan", "H-3")

	ok := p.button(t, "Simpan")
	e.tapAs(99, ok) // orang lain tidak bisa menyetujui
	e.has(e.last("answerCallbackQuery"), "Sudah diproses")
	e.tap(ok)
	e.has(e.last("editMessageText"), "Tersimpan")
	e.tap(ok) // ketukan kedua tidak menggandakan
	e.has(e.last("answerCallbackQuery"), "Sudah diproses")

	if e.run(e.b.Notify) {
		t.Fatal("belum waktunya")
	}
	e.now = time.Date(2027, 1, 17, 1, 0, 0, 0, time.UTC)
	if !e.run(e.b.Notify) || e.run(e.b.Notify) {
		t.Fatal("harus tepat satu notifikasi H-3")
	}
	n := e.last("sendMessage")
	e.has(n, "3 hari lagi: Bayar listrik")

	// Selesai lebih awal: tidak ada notifikasi tanggal 20, lanjut bulan depan.
	e.tapAs(99, n.button(t, "Selesai"))
	e.has(e.last("answerCallbackQuery"), "Sudah diproses")
	e.tap(n.button(t, "Selesai"))
	e.has(e.last("editMessageText"), "Berikutnya Sabtu, 20 Februari 2027")
	e.now = time.Date(2027, 1, 21, 1, 0, 0, 0, time.UTC)
	if e.run(e.b.Notify) {
		t.Fatal("yang sudah selesai tidak boleh diingatkan")
	}

	// Tunda.
	e.tap(n.button(t, "1 jam lagi"))
	e.now = e.now.Add(61 * time.Minute)
	if !e.run(e.b.Notify) || e.run(e.b.Notify) {
		t.Fatal("tundaan harus muncul sekali")
	}
	e.has(e.last("sendMessage"), "Terlewat: Bayar listrik")

	e.send("/daftar")
	l := e.last("sendMessage")
	e.has(l, "1 pengingat", "20 Februari")
	e.tap(l.button(t, "1"))
	e.tap(e.last("sendMessage").button(t, "Hapus"))
	e.send("/daftar")
	e.has(e.last("sendMessage"), "Belum ada pengingat")
}

func TestNotifyFailures(t *testing.T) {
	e := setup(t)
	e.send("/tambah Dokter gigi | 26-12-2026 10:00")
	e.tap(e.last("sendMessage").button(t, "Simpan"))
	e.now = e.now.Add(time.Hour * 23) // satu jam sebelumnya
	e.tgCode = 500
	e.run(e.b.Notify)
	e.tgCode = 0
	if e.run(e.b.Notify) {
		t.Fatal("harus menunggu sebelum mencoba lagi")
	}
	e.now = e.now.Add(3 * time.Minute)
	if !e.run(e.b.Notify) {
		t.Fatal("harus dicoba lagi")
	}
	e.has(e.last("sendMessage"), "Hari ini: Dokter gigi")
}

func TestManualFormats(t *testing.T) {
	e := setup(t)
	for in, want := range map[string]string{
		"/tambah Perpanjang SIM | 12-03-2027 | 5 tahun": "12 Maret 2027, tiap 5 tahun",
		"/tambah Kas RT | 2027-01-05 | tiap bulan":      "5 Januari 2027, tiap bulan",
		"/tambah Rapat | 05/01/2027 09.30 | 2 minggu":   "pukul 09.30, tiap 2 minggu",
		"/tambah Ngawur | 31-02-2027":                   "Formatnya",
		"/tambah Kosong":                                "Formatnya",
		"/oli Beat | 12.000 | 2.000":                    "Terakhir di KM 12.000",
		"/oli Beat | abc":                               "Formatnya",
		"/zona WITA":                                    "Asia/Makassar",
		"/zona ../../etc/passwd":                        "Zona waktu sekarang",
	} {
		e.send(in)
		e.has(e.last("sendMessage"), want)
	}
	e.send("/tambah Kemarin | 24-12-2026")
	e.tap(e.last("sendMessage").button(t, "Simpan"))
	e.has(e.last("editMessageText"), "sudah lewat")
}

func TestVehicle(t *testing.T) {
	e := setup(t)
	e.send("/oli Beat | 12000 | 2000")
	e.tap(e.last("sendMessage").button(t, "Simpan"))
	if e.run(e.b.CheckVehicle) {
		t.Fatal("belum sebulan")
	}
	e.now = time.Date(2027, 1, 25, 2, 0, 0, 0, time.UTC)
	if !e.run(e.b.CheckVehicle) || e.run(e.b.CheckVehicle) {
		t.Fatal("harus bertanya tepat sekali")
	}
	e.has(e.last("sendMessage"), "Beat", "KM 14.000")
	ask := e.lastID()
	e.from(7, "13.000 km", ask)
	e.has(e.last("sendMessage"), "1.000 km lagi", "Perkiraan Kamis, 25 Februari 2027")
	e.from(7, "11000", ask)
	e.has(e.last("sendMessage"), "sepertinya keliru")
	e.send("14200")
	c := e.last("sendMessage")
	e.has(c, "Waktunya ganti oli", "Lewat 200 km")
	e.tapAs(99, c.button(t, "Sudah ganti oli"))
	e.tap(c.button(t, "Sudah ganti oli"))
	e.has(e.last("editMessageText"), "di KM 16.200")
}

func (e *env) post(auth string, m map[string]string) int {
	b, _ := json.Marshal(m)
	r := httptest.NewRequest("POST", "/inbound/email", bytes.NewReader(b))
	r.Header.Set("Authorization", "Bearer "+auth)
	w := httptest.NewRecorder()
	e.web.ServeHTTP(w, r)
	return w.Code
}

func TestEmail(t *testing.T) {
	e := setup(t)
	e.withAI()
	e.send("/email")
	s := e.last("sendMessage").text()
	addr := s[strings.Index(s, "<code>")+6 : strings.Index(s, "</code>")]
	mail := map[string]string{"to": strings.ToUpper(addr), "from": "pln@x", "subject": "Tagihan", "text": "Jatuh tempo 20 Jan\x00", "messageId": "m1"}
	sec := e.b.Cfg.EmailSecret
	for _, c := range []struct {
		auth string
		to   string
		want int
	}{{"salah", addr, 401}, {"", addr, 401}, {sec, "x@in.test", 404}, {sec, strings.Replace(addr, "in.test", "lain.test", 1), 404}, {sec, addr, 202}, {sec, addr, 202}} {
		mail["to"] = c.to
		if got := e.post(c.auth, mail); got != c.want {
			t.Errorf("%+v: %d", c, got)
		}
	}
	e.reply = `{"items":[{"kind":"reminder","title":"Tagihan PLN","date":"2027-01-20"},{"kind":"km","title":"x","km":5}]}`
	before := e.count("sendMessage")
	if !e.run(e.b.ProcessEmail) || e.run(e.b.ProcessEmail) {
		t.Fatal("email ganda harus diproses sekali")
	}
	if e.count("sendMessage") != before+1 {
		t.Fatal("harus tepat satu usulan")
	}
	e.has(e.last("sendMessage"), "Dari email", "Tagihan PLN")
	e.last("sendMessage").button(t, "Jangan simpan")

	mail["from"], mail["text"] = "forwarding-noreply@google.com", "kode 123456789 https://evil.test/x https://mail-settings.google.com/mail/vf-abc"
	e.post(sec, mail)
	c := e.last("sendMessage")
	e.has(c, "123456789", "https://mail-settings.google.com/mail/vf-abc")
	if strings.Contains(c.text(), "evil") {
		t.Error("tautan asing tidak boleh diteruskan")
	}
}

func (e *env) get(path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	e.web.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	return w
}

// finishGoogle menjalankan callback lalu konfirmasi di Telegram.
func (e *env) finishGoogle(state string) {
	e.Helper()
	w := e.get("/google/callback?code=c&state=" + state)
	_, code, ok := strings.Cut(w.Body.String(), "?start=")
	if w.Code != 200 || !ok {
		e.Fatal(w.Code, w.Body)
	}
	code, _, _ = strings.Cut(code, `"`)
	e.send("/start " + code)
	e.has(e.last("sendMessage"), "Google Calendar terhubung")
}

func TestGoogle(t *testing.T) {
	e := setup(t)
	e.send("/tambah Kas | 31-01-2027 | bulanan")
	e.tap(e.last("sendMessage").button(t, "Simpan"))
	e.send("/google")
	link := e.last("sendMessage").button(t, "Hubungkan Google Calendar")
	state := link[strings.Index(link, "state=")+6:]
	if w := e.get("/google/connect?state=" + state); w.Code != 200 || !strings.Contains(w.Body.String(), "Budi &lt;b&gt;") || !strings.Contains(w.Body.String(), "accounts.google.com") {
		t.Fatal(w.Code, w.Body)
	}
	e.finishGoogle(state)
	if w := e.get("/google/callback?code=c&state=" + state); w.Code != 400 {
		t.Fatal("state harus sekali pakai", w.Code)
	}
	if !e.run(e.b.SyncCalendar) || e.run(e.b.SyncCalendar) {
		t.Fatal("harus sinkron tepat sekali")
	}
	c := e.gcalls[len(e.gcalls)-1]
	if c.Method != "POST /calendars/cal1/events" || !strings.Contains(fmt.Sprint(c.Body["recurrence"]), "BYSETPOS=-1") {
		t.Fatalf("%+v", c)
	}
	e.send("/daftar")
	e.tap(e.last("sendMessage").button(t, "1"))
	e.tap(e.last("sendMessage").button(t, "Hapus"))
	e.run(e.b.SyncCalendar)
	if c := e.gcalls[len(e.gcalls)-1]; !strings.HasPrefix(c.Method, "DELETE /calendars/cal1/events/ingat") {
		t.Fatalf("%+v", c)
	}
	e.send("/hapusakun")
	e.tap(e.last("sendMessage").button(t, "Hapus semua data"))
	if c := e.gcalls[len(e.gcalls)-1]; c.Method != "POST /revoke" {
		t.Fatalf("%+v", c)
	}
}

func TestPages(t *testing.T) {
	e := setup(t)
	for path, want := range map[string]int{"/": 200, "/privasi": 200, "/static/style.css": 200, "/healthz": 200, "/google/connect": 400, "/x": 404, "/static/": 404} {
		if w := e.get(path); w.Code != want {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}
