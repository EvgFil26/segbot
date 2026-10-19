// Сервис bot: приём фото из Telegram, диалог, квоты, доставка результатов.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/EvgFil26/segbot/internal/app"
	"github.com/EvgFil26/segbot/internal/config"
	"github.com/EvgFil26/segbot/internal/dialog"
	"github.com/EvgFil26/segbot/internal/jobs"
	"github.com/EvgFil26/segbot/internal/notifier"
	"github.com/EvgFil26/segbot/internal/observability"
	"github.com/EvgFil26/segbot/internal/storage/postgres"
	"github.com/EvgFil26/segbot/internal/telegram"
	"github.com/EvgFil26/segbot/internal/telegram/api"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "bot:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.LoadBot()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	log := observability.NewLogger("bot", cfg.LogLevel)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	deps, err := app.Connect(ctx, cfg.Common, log)
	if err != nil {
		return err
	}
	defer deps.Close()

	created := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "segbot_jobs_created_total", Help: "Созданные задачи по режиму",
	}, []string{"mode"})
	tgErrors := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "segbot_telegram_errors_total", Help: "Ошибки вызовов Telegram Bot API",
	}, []string{"method", "code"})
	prometheus.MustRegister(created, tgErrors)

	tg := api.New(cfg.TelegramToken, cfg.TelegramAPIURL)
	tg.OnError = func(method string, code int) { tgErrors.WithLabelValues(method, strconv.Itoa(code)).Inc() }
	meCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	me, err := tg.GetMe(meCtx)
	cancel()
	if err != nil {
		return fmt.Errorf("check telegram token: %w", err)
	}

	repo := postgres.NewRepo(deps.DB)
	jobsSvc, err := jobs.New(repo, deps.Redis, jobs.Config{
		FreeDailyQuota: cfg.FreeDailyQuota,
		PromptMaxLen:   cfg.PromptMaxLen,
		ActiveLockTTL:  cfg.JobTimeout*time.Duration(cfg.JobMaxAttempts) + 60*time.Second,
	})
	if err != nil {
		return err
	}

	bot := telegram.NewBot(tg, jobsSvc, dialog.NewStore(deps.Redis, cfg.DialogTTL), repo, deps.S3,
		telegram.Config{FreeDailyQuota: cfg.FreeDailyQuota, PromptMaxLen: cfg.PromptMaxLen, MaxConcepts: cfg.MaxConcepts},
		log, created)

	host, _ := os.Hostname()
	notif := notifier.New(deps.Redis, tg, repo, deps.S3, jobsSvc, telegram.Renderer{},
		notifier.Config{Consumer: host, ChargeEmptyResults: cfg.ChargeEmptyResults}, log)

	log.Info("bot started", "username", me.Username)

	ctx, cancelAll := context.WithCancel(ctx)
	defer cancelAll()
	errs := make(chan error, 3)
	go func() { errs <- observability.NewServer(cfg.MetricsAddr, deps.Checks(), log).Run(ctx); cancelAll() }()
	go func() { errs <- notif.Run(ctx); cancelAll() }()
	go func() { errs <- bot.Run(ctx); cancelAll() }()

	var first error
	for range 3 {
		if err := <-errs; err != nil && first == nil {
			first = err
		}
	}
	return first
}
