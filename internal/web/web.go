// Package web melayani halaman publik, OAuth Google, dan webhook email.
package web

import (
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"html"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/fardannozami/pengingat/internal/bot"
	"github.com/fardannozami/pengingat/internal/gcal"
	"github.com/fardannozami/pengingat/internal/store"
)

//go:embed static templates
var files embed.FS

type Server struct {
	Bot         *bot.Bot
	BotUsername string
	pages       map[string]*template.Template
}

func (s *Server) Handler() http.Handler {
	s.pages = map[string]*template.Template{}
	for _, n := range []string{"home", "privacy", "connect", "message"} {
		s.pages[n] = template.Must(template.ParseFS(files, "templates/base.html", "templates/"+n+".html"))
	}
	static, _ := fs.Sub(files, "static")
	mux := http.NewServeMux()
	fileServer := http.StripPrefix("/static/", http.FileServerFS(static))
	mux.HandleFunc("GET /static/{file}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		fileServer.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) { s.render(w, 200, "home", nil) })
	mux.HandleFunc("GET /privasi", func(w http.ResponseWriter, r *http.Request) { s.render(w, 200, "privacy", nil) })
	mux.HandleFunc("GET /google/connect", s.connect)
	mux.HandleFunc("GET /google/callback", s.callback)
	mux.HandleFunc("POST /inbound/email", s.inbound)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if s.Bot.Store.Ping(ctx) != nil {
			http.Error(w, "database", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ok"))
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; script-src 'self'; font-src 'self'; img-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer") // state OAuth ada di URL
		if strings.HasPrefix(s.Bot.Cfg.BaseURL, "https://") {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		mux.ServeHTTP(w, r)
	})
}

func (s *Server) render(w http.ResponseWriter, code int, page string, data map[string]any) {
	if data == nil {
		data = map[string]any{}
	}
	data["Bot"] = "https://t.me/" + s.BotUsername
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if page != "home" && page != "privacy" {
		w.Header().Set("Cache-Control", "no-store")
	}
	w.WriteHeader(code)
	if err := s.pages[page].ExecuteTemplate(w, "base", data); err != nil {
		slog.Error("render", "page", page, "err", err)
	}
}

func (s *Server) message(w http.ResponseWriter, code int, title, body string) {
	s.render(w, code, "message", map[string]any{"Title": title, "Body": body})
}

func (s *Server) expired(w http.ResponseWriter) {
	s.message(w, http.StatusBadRequest, "Tautan sudah tidak berlaku", "Kirim /google di bot untuk mendapat tautan baru.")
}

func (s *Server) connect(w http.ResponseWriter, r *http.Request) {
	state := r.URL.Query().Get("state")
	if s.Bot.Cal == nil || state == "" {
		s.expired(w)
		return
	}
	u, err := s.Bot.Store.StateUser(r.Context(), state)
	if err != nil {
		s.failState(w, err)
		return
	}
	// Nama akun ditampilkan supaya korban tautan kiriman orang lain menyadarinya.
	s.render(w, 200, "connect", map[string]any{"Title": "Hubungkan Google Calendar", "Name": u.Name, "URL": s.Bot.Cal.AuthURL(state)})
}

func (s *Server) failState(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrNotFound) {
		s.expired(w)
		return
	}
	slog.Error("state OAuth", "err", err)
	s.message(w, 500, "Ada gangguan di server", "Buka lagi tautannya sebentar lagi.")
}

func (s *Server) callback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if s.Bot.Cal == nil || q.Get("state") == "" {
		s.expired(w)
		return
	}
	u, err := s.Bot.Store.TakeState(r.Context(), q.Get("state"))
	if err != nil {
		s.failState(w, err)
		return
	}
	if q.Get("code") == "" {
		s.message(w, 200, "Google Calendar tidak dihubungkan", "Anda membatalkan izinnya. Kirim /google di bot kalau berubah pikiran.")
		return
	}
	refresh, err := s.Bot.Cal.Exchange(r.Context(), q.Get("code"))
	code := ""
	if err == nil {
		code, err = s.Bot.HoldGoogle(r.Context(), u, refresh)
	}
	if errors.Is(err, gcal.ErrScope) {
		s.message(w, 400, "Izin kalender belum dicentang", "Kirim /google di bot, lalu centang izin kalender di halaman Google.")
		return
	}
	if err != nil {
		slog.Error("hubungkan Google", "user", u.ID, "err", err)
		s.message(w, 502, "Google Calendar gagal dihubungkan", "Kirim /google di bot untuk mencoba lagi.")
		return
	}
	// Penyerang bisa mengirim tautan izinnya ke orang lain. Kode ini hanya muncul di
	// browser yang memberi izin dan hanya berlaku untuk akun Telegram yang meminta.
	s.render(w, 200, "message", map[string]any{"Title": "Satu langkah lagi", "Button": "Selesaikan di Telegram",
		"Body": "Buka Telegram dan tekan Mulai untuk menghubungkan kalender ini. Kalau Anda tidak meminta ini lewat bot Pengingat, tutup halaman ini.",
		"Link": "https://t.me/" + s.BotUsername + "?start=g_" + code})
}

var (
	// Hanya tautan resmi Google yang diteruskan; pengirim email bisa dipalsukan.
	gmailLink = regexp.MustCompile(`https://(?:mail-settings|mail)\.google\.com/mail/vf-[A-Za-z0-9%_\-\[\]]+`)
	gmailCode = regexp.MustCompile(`\b\d{8,10}\b`)
)

func (s *Server) inbound(w http.ResponseWriter, r *http.Request) {
	cfg := s.Bot.Cfg
	got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if cfg.EmailDomain == "" || subtle.ConstantTimeCompare([]byte(got), []byte(cfg.EmailSecret)) != 1 {
		http.Error(w, "tidak diizinkan", http.StatusUnauthorized)
		return
	}
	var m struct{ To, From, Subject, Text, MessageID string }
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&m); err != nil || m.MessageID == "" {
		http.Error(w, "isi tidak valid", http.StatusBadRequest)
		return
	}
	token, domain, _ := strings.Cut(strings.ToLower(strings.TrimSpace(m.To)), "@")
	if domain != strings.ToLower(cfg.EmailDomain) {
		http.Error(w, "alamat tidak dikenal", http.StatusNotFound)
		return
	}
	u, err := s.Bot.Store.UserByEmailToken(r.Context(), token)
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "alamat tidak dikenal", http.StatusNotFound)
		return
	}
	if err == nil {
		if strings.EqualFold(m.From, "forwarding-noreply@google.com") {
			var ok bool
			if ok, err = s.Bot.Store.AllowConfirm(r.Context(), u.ID, trunc(clean(m.MessageID), 300)); ok {
				err = s.gmailConfirm(r.Context(), u, m.Subject+"\n"+m.Text)
			}
		} else {
			var full bool
			full, err = s.Bot.Store.QueueEmail(r.Context(), u.ID, trunc(clean(m.MessageID), 300), trunc(clean(m.Subject), 200), trunc(clean(m.Text), 8000))
			if full {
				if _, e := s.Bot.TG.Send(r.Context(), u.TelegramID, "Batas 50 email per hari sudah tercapai, jadi email berikutnya hari ini tidak dibaca. Kalau bukan Anda yang meneruskannya, ganti alamat dengan <code>/email ganti</code>."); e != nil {
					slog.Warn("kabar batas email", "err", e)
				}
			}
		}
	}
	switch {
	case errors.Is(err, store.ErrLimit):
		http.Error(w, "batas email harian tercapai", http.StatusTooManyRequests)
	case err != nil:
		slog.Error("email masuk", "err", err)
		http.Error(w, "gangguan server", http.StatusInternalServerError)
	default:
		w.WriteHeader(http.StatusAccepted)
	}
}

func (s *Server) gmailConfirm(ctx context.Context, u store.User, text string) error {
	link, code := gmailLink.FindString(text), gmailCode.FindString(text)
	if link == "" && code == "" {
		return nil
	}
	msg := "Gmail meminta konfirmasi penerusan email ke bot ini. Lanjutkan hanya kalau Anda baru saja mengaturnya."
	if code != "" {
		msg += "\n\nKode: <code>" + code + "</code>"
	}
	if link != "" {
		msg += "\n\nAtau buka: " + html.EscapeString(link)
	}
	_, err := s.Bot.TG.Send(ctx, u.TelegramID, msg)
	return err
}

// clean membuang byte yang ditolak kolom text PostgreSQL.
func clean(s string) string { return strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\x00", "") }

func trunc(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
