// Сервис bot: приём фото из Telegram, диалог, квоты, отправка результатов.
// M0: только инфраструктура. Логика Telegram — майлстоун M3.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/EvgFil26/segbot/internal/app"
	"github.com/EvgFil26/segbot/internal/config"
	"github.com/EvgFil26/segbot/internal/observability"
	"github.com/EvgFil26/segbot/internal/storage/redisx"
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

	if err := redisx.EnsureGroup(ctx, deps.Redis, redisx.StreamEvents, redisx.GroupNotifiers); err != nil {
		return err
	}

	// TODO(M3): telego long polling, internal/telegram, internal/notifier.
	log.Info("bot started (M0 skeleton, Telegram handlers come in M3)")

	return observability.NewServer(cfg.MetricsAddr, deps.Checks(), log).Run(ctx)
}
