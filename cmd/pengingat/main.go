package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/joho/godotenv"

	"github.com/fardannozami/pengingat/internal/ai"
	"github.com/fardannozami/pengingat/internal/bot"
	"github.com/fardannozami/pengingat/internal/config"
	"github.com/fardannozami/pengingat/internal/gcal"
	"github.com/fardannozami/pengingat/internal/secret"
	"github.com/fardannozami/pengingat/internal/store"
	"github.com/fardannozami/pengingat/internal/telegram"
	"github.com/fardannozami/pengingat/internal/web"
)

func main() {
	if err := run(); err != nil {
		slog.Error("berhenti", "err", err)
		os.Exit(1)
	}
}

func run() error {
	if err := godotenv.Load(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New(".env tidak bisa dibaca")
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	box, err := secret.New(cfg.EncryptionKey)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	st, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()

	tg := telegram.New(cfg.TelegramAPI, cfg.TelegramToken)
	me, err := tg.Me(ctx)
	if err != nil {
		return err
	}
	if err := tg.SetCommands(ctx, bot.Commands); err != nil {
		slog.Warn("daftar perintah", "err", err)
	}
	b := &bot.Bot{TG: tg, Store: st, AI: ai.New(cfg.GeminiModel, cfg.GroqModel),
		Cal: gcal.New(cfg.GoogleID, cfg.GoogleSecret, cfg.BaseURL), Box: box, Cfg: cfg, Now: time.Now}
	b.RunJobs(ctx)
	go b.Run(ctx)

	srv := &http.Server{Addr: cfg.Addr, Handler: (&web.Server{Bot: b, BotUsername: me.Username}).Handler(),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 60 * time.Second, IdleTimeout: time.Minute}
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(c)
	}()
	slog.Info("berjalan", "bot", me.Username, "addr", cfg.Addr, "google", b.Cal != nil, "email", cfg.EmailDomain != "")
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
