package main

import (
	"cmp"
	"context"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"rossi99/stor/internal/api"
	"rossi99/stor/internal/backup"
	"rossi99/stor/internal/store"
)

func main() {
	ctx := context.Background()
	database := os.Getenv("DATABASE_URL")
	if database == "" {
		slog.Error("DATABASE_URL is not set")
		os.Exit(1)
	}
	pool, err := pgxpool.New(ctx, database)
	if err != nil {
		slog.Error("database config", "err", err)
		os.Exit(1)
	}
	if err := store.Migrate(ctx, pool); err != nil {
		slog.Error("migrations failed", "err", err)
		os.Exit(1)
	}
	cfg := api.Config{
		GoogleClientID: os.Getenv("GOOGLE_CLIENT_ID"),
		AppleBundleID:  os.Getenv("APPLE_BUNDLE_ID"),
		AppleTeamID:    os.Getenv("APPLE_TEAM_ID"),
		AppleKeyID:     os.Getenv("APPLE_KEY_ID"),
		ClientIPHeader: os.Getenv("CLIENT_IP_HEADER"),
		CronSecret:     os.Getenv("CRON_SECRET"),
		Backups:        backup.Blob{Token: os.Getenv("BLOB_READ_WRITE_TOKEN")},
		LogMail:        os.Getenv("LOG_MAIL") == "1",
	}
	if smtp := os.Getenv("SMTP_ADDR"); smtp != "" {
		cfg.Mail = &api.SMTP{Addr: smtp, User: os.Getenv("SMTP_USER"), Password: os.Getenv("SMTP_PASSWORD"), From: os.Getenv("SMTP_FROM")}
	}
	if pemText := os.Getenv("APPLE_PRIVATE_KEY"); pemText != "" {
		if cfg.AppleBundleID == "" || cfg.AppleTeamID == "" || cfg.AppleKeyID == "" {
			slog.Error("APPLE_PRIVATE_KEY needs APPLE_BUNDLE_ID, APPLE_TEAM_ID and APPLE_KEY_ID")
			os.Exit(1)
		}
		if cfg.AppleKey, err = api.ParseAppleKey(pemText); err != nil {
			slog.Error("apple key", "err", err)
			os.Exit(1)
		}
	}
	addr := ":" + cmp.Or(os.Getenv("PORT"), "8080")
	srv := &http.Server{Addr: addr, Handler: api.New(pool, cfg), ReadTimeout: 15 * time.Second}
	slog.Info("listening", "addr", addr)
	if err := srv.ListenAndServe(); err != nil {
		slog.Error("server stopped", "err", err)
		os.Exit(1)
	}
}
