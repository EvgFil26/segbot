// Сервис dispatcher: читает очередь задач, вызывает LLM и воркер, пишет статусы.
// M0: только инфраструктура. Обработка очереди — майлстоун M2.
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
		fmt.Fprintln(os.Stderr, "dispatcher:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.LoadDispatcher()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	log := observability.NewLogger("dispatcher", cfg.LogLevel)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	deps, err := app.Connect(ctx, cfg.Common, log)
	if err != nil {
		return err
	}
	defer deps.Close()

	if err := redisx.EnsureGroup(ctx, deps.Redis, redisx.StreamJobs, redisx.GroupDispatcher); err != nil {
		return err
	}

	// TODO(M2): consumer group, prompt.Parser, gRPC-клиент к воркеру, ретраи, XAUTOCLAIM.
	log.Info("dispatcher started (M0 skeleton, queue processing comes in M2)", "worker", cfg.WorkerGRPCAddr)

	return observability.NewServer(cfg.MetricsAddr, deps.Checks(), log).Run(ctx)
}
