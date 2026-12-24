package config

import (
	"cmp"
	"errors"
	"os"
	"strings"
)

type Config struct {
	DatabaseURL, TelegramToken, EncryptionKey string
	TelegramAPI                               string // bisa diarahkan ke Bot API server sendiri
	BaseURL, Addr                             string
	GoogleID, GoogleSecret                    string // opsional
	EmailDomain, EmailSecret                  string // opsional
	GeminiModel, GroqModel                    string
}

func Load() (Config, error) {
	c := Config{
		DatabaseURL:   os.Getenv("DATABASE_URL"),
		TelegramToken: os.Getenv("TELEGRAM_BOT_TOKEN"),
		EncryptionKey: os.Getenv("ENCRYPTION_KEY"),
		TelegramAPI:   strings.TrimRight(cmp.Or(os.Getenv("TELEGRAM_API_BASE"), "https://api.telegram.org"), "/"),
		BaseURL:       strings.TrimRight(cmp.Or(os.Getenv("BASE_URL"), "http://localhost:8090"), "/"),
		Addr:          cmp.Or(os.Getenv("HTTP_ADDR"), ":8090"),
		GoogleID:      os.Getenv("GOOGLE_CLIENT_ID"),
		GoogleSecret:  os.Getenv("GOOGLE_CLIENT_SECRET"),
		EmailDomain:   os.Getenv("EMAIL_DOMAIN"),
		EmailSecret:   os.Getenv("EMAIL_WEBHOOK_SECRET"),
		GeminiModel:   cmp.Or(os.Getenv("GEMINI_MODEL"), "gemini-3.5-flash-lite"),
		GroqModel:     cmp.Or(os.Getenv("GROQ_MODEL"), "openai/gpt-oss-120b"),
	}
	if c.DatabaseURL == "" || c.TelegramToken == "" || c.EncryptionKey == "" {
		return c, errors.New("DATABASE_URL, TELEGRAM_BOT_TOKEN, dan ENCRYPTION_KEY wajib diisi")
	}
	if c.EmailDomain != "" && len(c.EmailSecret) < 24 {
		return c, errors.New("EMAIL_WEBHOOK_SECRET minimal 24 karakter bila EMAIL_DOMAIN diisi")
	}
	return c, nil
}
