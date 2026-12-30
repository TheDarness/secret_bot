// Command bot — Telegram-бот одноразових секретів.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"secretbot/internal/config"
	"secretbot/internal/crypto"
	"secretbot/internal/domain"
	"secretbot/internal/ratelimit"
	"secretbot/internal/service"
	"secretbot/internal/storage"
	"secretbot/internal/telegram"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))

	if err := config.LoadDotEnv(".env"); err != nil {
		log.Error("cannot read .env", "error", err.Error())
		os.Exit(1)
	}
	cfg, err := config.FromEnv()
	if err != nil {
		log.Error("configuration error", "error", err.Error())
		os.Exit(1)
	}
	engine, err := crypto.NewEngine(cfg.MasterKey)
	if err != nil {
		log.Error("crypto init failed", "error", err.Error())
		os.Exit(1)
	}
	crypto.Wipe(cfg.MasterKey) // Engine тримає власну копію

	repo := storage.New()
	limiter := ratelimit.New()
	svc := service.New(engine, repo, limiter, time.Now)

	client := telegram.NewClient(cfg.BotToken, os.Getenv("TELEGRAM_API_URL"))
	gw := telegram.NewGateway(client, svc, log)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Фоновий воркер: раз на 60 с чистить прострочені секрети та застарілі лічильники.
	go repo.RunCleaner(ctx, 60*time.Second, func() {
		limiter.Cleanup()
		svc.CleanupSessions(domain.SessionIdleTimeout)
	})

	err = client.SetMyCommands(ctx, []telegram.BotCommand{
		{Command: "new", Description: "створити секрет"},
		{Command: "get", Description: "показати секрет за кодом"},
		{Command: "revoke", Description: "видалити свій секрет"},
		{Command: "cancel", Description: "скасувати створення"},
		{Command: "help", Description: "довідка"},
	})
	if err != nil {
		log.Warn("failed to register commands", "error", err.Error())
	}

	log.Info("bot started")
	poller := &telegram.Poller{Client: client, Handler: gw.HandleUpdate, Log: log}
	poller.Run(ctx)
	log.Info("bot stopped")
}
