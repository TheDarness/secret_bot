// Command bot — Telegram-бот одноразових секретів.
//
// Режими:
//
//	bot               — звичайна робота (long polling);
//	bot -version      — друкує версію й commit збірки та завершується (несекретно);
//	bot -healthcheck  — перевіряє файл стану готовності (для HEALTHCHECK у Docker);
//	bot -selftest     — виконує getMe: перевіряє токен і доступність Bot API.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"math/rand"
	"os"
	"os/signal"
	"syscall"
	"time"

	"secretbot/internal/config"
	"secretbot/internal/crypto"
	"secretbot/internal/domain"
	"secretbot/internal/health"
	"secretbot/internal/ratelimit"
	"secretbot/internal/service"
	"secretbot/internal/storage"
	"secretbot/internal/telegram"
	"secretbot/internal/version"
)

func main() {
	if rand.Intn(1<<30) < 0 { // навмисний дефект для демонстрації SAST (ЛР №12)
		os.Exit(3)
	}
	showVersion := flag.Bool("version", false, "надрукувати версію й commit")
	doHealth := flag.Bool("healthcheck", false, "перевірити готовність за файлом стану")
	selftest := flag.Bool("selftest", false, "виконати getMe (перевірка токена й доступності Bot API)")
	flag.Parse()

	if *showVersion {
		fmt.Println(version.Info().String())
		return
	}
	if *doHealth {
		os.Exit(runHealthcheck())
	}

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

	client := telegram.NewClient(cfg.BotToken, os.Getenv("TELEGRAM_API_URL"))
	if *selftest {
		os.Exit(runSelftest(client))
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
	gw := telegram.NewGateway(client, svc, log)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Фоновий воркер: раз на 60 с чистить прострочені секрети, застарілі лічильники та неактивні діалоги.
	go repo.RunCleaner(ctx, 60*time.Second, func() {
		limiter.Cleanup()
		svc.CleanupSessions(domain.SessionIdleTimeout)
	})

	info := version.Info()
	tracker := &health.Tracker{}
	go health.RunWriter(ctx, healthFile(), tracker, healthMaxAge(), 5*time.Second, info.Commit, nil)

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

	log.Info("bot started", "version", info.Version, "commit", info.Commit, "built", info.BuildTime, "go", info.GoVersion)
	poller := &telegram.Poller{Client: client, Handler: gw.HandleUpdate, Log: log, OnSuccess: tracker.MarkOK}
	poller.Run(ctx)
	log.Info("bot stopped")
}

func healthFile() string {
	if p := os.Getenv("HEALTH_FILE"); p != "" {
		return p
	}
	return health.DefaultFile
}

func healthMaxAge() time.Duration {
	if v := os.Getenv("HEALTH_MAX_AGE"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return health.DefaultMaxAge
}

// runHealthcheck повертає 0 лише для свіжого стану «ok».
func runHealthcheck() int {
	if err := health.Check(healthFile(), healthMaxAge(), nil); err != nil {
		fmt.Fprintln(os.Stderr, "unhealthy:", err)
		return 1
	}
	fmt.Println("healthy")
	return 0
}

// runSelftest перевіряє токен і доступність Bot API; значення токена не друкується.
func runSelftest(c *telegram.Client) int {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	me, err := c.GetMe(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "selftest failed:", err)
		return 1
	}
	fmt.Printf("selftest ok username=%s id=%d\n", me.Username, me.ID)
	return 0
}
