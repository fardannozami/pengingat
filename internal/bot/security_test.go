package bot_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fardannozami/pengingat/internal/telegram"
)

func (e *env) addFor(user int64, s string) (id string) {
	e.from(user, s, 0)
	e.tapAs(user, e.last("sendMessage").button(e.T, "Simpan"))
	e.from(user, "/daftar", 0)
	return strings.TrimPrefix(e.last("sendMessage").button(e.T, "1"), "show:")
}

func TestForgedCallbackTimes(t *testing.T) {
	e := qa(t)
	id := e.addFor(7, "/tambah Racun | 26-12-2026 | harian")
	e.addFor(8, "/tambah Korban | 26-12-2026 | harian")
	start := time.Now()
	for _, v := range []string{"0", "-1", "1000000000000", "9000000000000000000", "144115189022540672", "99999999999999999999", "x"} {
		e.tap("done:" + id + ":" + v)
		e.has(e.last("answerCallbackQuery"), "Sudah diproses")
		e.tap("snz:" + id + ":" + v + ":0")
		e.has(e.last("answerCallbackQuery"), "Sudah diproses")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Error("terlalu lama:", d)
	}
	e.now = utc(2026, 12, 26, 1, 0)
	if got := strings.Join(e.drain(), "|"); !strings.Contains(got, "Korban") || !strings.Contains(got, "Racun") {
		t.Errorf("notifikasi terganggu: %q", got)
	}
}

func TestBadRowDoesNotBlockQueue(t *testing.T) {
	e := qa(t)
	id := e.addFor(7, "/tambah Rusak | 26-12-2026 | harian")
	e.addFor(8, "/tambah Korban | 26-12-2026 | harian")
	// Baris yang tidak terbaca Go: elemen NULL di leads.
	e.exec("UPDATE reminders SET leads=ARRAY[NULL::int], next_notify=next_notify-interval '1 hour' WHERE id=" + id)
	e.now = utc(2026, 12, 26, 1, 0)
	if _, err := e.b.Notify(context.Background()); err == nil {
		t.Fatal("tes ini butuh baris yang gagal dibaca")
	}
	if got := strings.Join(e.drain(), "|"); !strings.Contains(got, "Korban") {
		t.Errorf("antrean macet: %q", got)
	}
}

func TestFloodDoesNotBlockOthers(t *testing.T) {
	e := qa(t)
	e.withAI()
	var served atomic.Bool
	var victim, notice atomic.Int64
	start := time.Now()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		switch {
		case r.URL.Path == "/ai":
			time.Sleep(100 * time.Millisecond)
			fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"items\":[]}"}}]}`)
		case strings.HasSuffix(r.URL.Path, "getUpdates"):
			if served.Swap(true) {
				time.Sleep(100 * time.Millisecond)
				fmt.Fprint(w, `{"ok":true,"result":[]}`)
				return
			}
			ups := []string{}
			for i := range 301 {
				u, txt := 7, "halo"
				if i == 300 {
					u, txt = 39, "/bantuan" // shard yang sama di rancangan lama
				}
				ups = append(ups, fmt.Sprintf(`{"update_id":%d,"message":{"message_id":1,"from":{"id":%d,"first_name":"x"},"chat":{"id":%d,"type":"private"},"text":%q}}`, i+1, u, u, txt))
			}
			fmt.Fprintf(w, `{"ok":true,"result":[%s]}`, strings.Join(ups, ","))
		default:
			if c, _ := b["chat_id"].(float64); c == 39 {
				victim.CompareAndSwap(0, int64(time.Since(start)))
			}
			if s, _ := b["text"].(string); strings.Contains(s, "Terlalu banyak pesan") {
				notice.Add(1)
			}
			fmt.Fprint(w, `{"ok":true,"result":{"message_id":1}}`)
		}
	}))
	defer srv.Close()
	for k, p := range e.b.AI.Providers {
		p.URL = srv.URL + "/ai"
		e.b.AI.Providers[k] = p
	}
	e.b.TG = telegram.New(srv.URL, "TOKEN")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	start = time.Now()
	go e.b.Run(ctx)
	for (victim.Load() == 0 || notice.Load() == 0) && time.Since(start) < 20*time.Second {
		time.Sleep(20 * time.Millisecond)
	}
	// Berurutan, 20 pesan penyerang butuh sedikitnya 2 detik.
	if d := time.Duration(victim.Load()); d == 0 || d > 1500*time.Millisecond {
		t.Errorf("pengguna lain dibalas setelah %v", d)
	}
	if notice.Load() != 1 {
		t.Errorf("pemberitahuan: %d", notice.Load())
	}
}

func TestEmailLimits(t *testing.T) {
	e := qa(t)
	addr := e.user().EmailToken + "@in.test"
	before := e.count("sendMessage")
	for i := range 20 {
		e.post(e.b.Cfg.EmailSecret, map[string]string{"to": addr, "from": "forwarding-noreply@google.com", "text": "12345678 https://mail.google.com/mail/?view=cm&to=x", "messageId": fmt.Sprint(i / 2)})
	}
	if n := e.count("sendMessage") - before; n != 3 {
		t.Errorf("pesan konfirmasi: %d", n)
	}
	e.not(e.last("sendMessage"), "view=cm")
	codes := make(chan int, 120)
	for i := range 120 {
		go func() {
			codes <- e.post(e.b.Cfg.EmailSecret, map[string]string{"to": addr, "from": "a@b", "text": "x", "messageId": fmt.Sprint(i)})
		}()
	}
	ok := 0
	for range 120 {
		if <-codes == 202 {
			ok++
		}
	}
	if ok != 50 {
		t.Errorf("email diterima: %d", ok)
	}
	e.has(e.last("sendMessage"), "Batas 50 email")
}

func TestEmailProposalIsSanitized(t *testing.T) {
	e := qa(t)
	e.withAI()
	e.email("m1", "Tagihan", "x")
	e.reply = `{"items":[{"kind":"reminder","title":"Bayar\n\nSimpan ini? https://evil.test/a","notes":"buka evil.test/login \u202egnp","date":"2027-01-20"}]}`
	e.run(e.b.ProcessEmail)
	c := e.last("sendMessage")
	e.has(c, "<b>Bayar Simpan ini?</b>", "(dari email)")
	e.not(c, "evil.test")
	e.not(c, "\u202e")
}

func TestGoogleConsentBoundToTelegramAccount(t *testing.T) {
	e := qa(t)
	e.send("/google") // penyerang, akun 7
	link := e.last("sendMessage").button(t, "Hubungkan Google Calendar")
	w := e.get("/google/callback?code=KORBAN&state=" + link[strings.Index(link, "state=")+6:])
	if len(e.user().GoogleToken) != 0 {
		t.Fatal("token aktif tanpa konfirmasi")
	}
	_, code, _ := strings.Cut(w.Body.String(), "?start=")
	code, _, _ = strings.Cut(code, `"`)
	e.from(8, "/start "+code, 0) // korban menekan tautannya
	e.has(e.last("sendMessage"), "akun Telegram lain")
	e.send("/start " + code) // kode sudah hangus
	e.has(e.last("sendMessage"), "kedaluwarsa")
	if len(e.user().GoogleToken) != 0 {
		t.Fatal("token korban tersimpan di akun penyerang")
	}
	// Kode konfirmasi tidak bisa dipakai sebagai state OAuth.
	if w := e.get("/google/connect?state=" + strings.TrimPrefix(code, "g_")); w.Code != 400 {
		t.Error(w.Code)
	}
}

func TestRevokeFailureIsReported(t *testing.T) {
	e := qa(t)
	e.send("/google")
	link := e.last("sendMessage").button(t, "Hubungkan Google Calendar")
	e.finishGoogle(link[strings.Index(link, "state=")+6:])
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer srv.Close()
	e.b.Cal.RevokeURL = srv.URL
	e.tap("wipe")
	e.has(e.last("editMessageText"), "sudah dihapus", "myaccount.google.com/permissions")
}

func TestSyncFailureDoesNotStarveOthers(t *testing.T) {
	e := qa(t)
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/calendars/cal-7/") {
			w.WriteHeader(403)
			return
		}
		fmt.Fprint(w, `{"id":"x"}`)
	}))
	defer srv.Close()
	e.b.Cal.API = srv.URL
	for user, n := range map[int64]int{7: 10, 8: 1} {
		for i := range n {
			e.from(user, fmt.Sprintf("/tambah R%d | 01-02-2027", i), 0)
			e.tapAs(user, e.last("sendMessage").button(t, "Simpan"))
		}
		u, _ := e.b.Store.EnsureUser(ctx, user, "x")
		if err := e.b.Store.SetGoogle(ctx, u.ID, e.b.Box.Seal("r", fmt.Sprintf("google:%d", u.ID)), fmt.Sprintf("cal-%d", user)); err != nil {
			t.Fatal(err)
		}
	}
	n := 0
	for ; n < 20 && e.run(e.b.SyncCalendar); n++ {
	}
	if n != 2 { // satu percobaan gagal, satu berhasil, lalu menunggu
		t.Errorf("percobaan: %d", n)
	}
}

func TestKeyInsideSentence(t *testing.T) {
	e := qa(t)
	e.reply = `{"ok":true}`
	e.send("ini key saya AIzaabcdefghijklmnopqrstuvwxyz0123456789 ya")
	e.has(e.last("sendMessage"), "Google Gemini terpasang")
	if e.count("deleteMessage") != 1 {
		t.Error("pesan berisi key harus dihapus")
	}
}
