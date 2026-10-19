// Сервис dispatcher: читает очередь задач, вызывает LLM и воркер, пишет статусы.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/EvgFil26/segbot/internal/app"
	"github.com/EvgFil26/segbot/internal/config"
	"github.com/EvgFil26/segbot/internal/dispatcher"
	"github.com/EvgFil26/segbot/internal/inference"
	"github.com/EvgFil26/segbot/internal/observability"
	"github.com/EvgFil26/segbot/internal/prompt"
	"github.com/EvgFil26/segbot/internal/storage/postgres"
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

	worker, err := inference.Dial(cfg.WorkerGRPCAddr)
	if err != nil {
		return err
	}
	defer worker.Close()

	metrics := dispatcher.NewMetrics(prometheus.DefaultRegisterer)

	var parser prompt.Parser = prompt.StaticParser{MaxConcepts: cfg.MaxConcepts}
	if cfg.PromptParser == "llm" {
		parser = prompt.NewLLMParser(cfg.LLMBaseURL, cfg.LLMAPIKey, cfg.LLMModel, cfg.LLMTimeout, cfg.MaxConcepts)
	}
	parser = &prompt.CachedParser{
		Next: parser, Cache: prompt.RedisCache{C: deps.Redis}, Log: log, Observe: metrics.ObserveLLM,
	}

	proc := &dispatcher.Processor{
		Store:  postgres.NewRepo(deps.DB),
		Parser: parser,
		Worker: worker,
		Events: dispatcher.RedisPublisher{C: deps.Redis},
		Settings: dispatcher.Settings{
			JobTimeout:     cfg.JobTimeout,
			MaxAttempts:    cfg.JobMaxAttempts,
			ScoreThreshold: cfg.ScoreThreshold,
			MaskThreshold:  cfg.MaskThreshold,
		},
		Log:     log,
		Metrics: metrics,
	}
	host, _ := os.Hostname()
	runner := dispatcher.NewRunner(deps.Redis, proc, dispatcher.RunnerConfig{
		Consumer:    host,
		MaxInflight: cfg.WorkerMaxInflight,
	}, log)

	checks := deps.Checks()
	checks["worker"] = worker.Ready

	log.Info("dispatcher started", "worker", cfg.WorkerGRPCAddr, "parser", cfg.PromptParser,
		"max_inflight", cfg.WorkerMaxInflight)

	// Если HTTP-сервер упал, останавливаем и обработку очереди.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	httpErr := make(chan error, 1)
	go func() {
		httpErr <- observability.NewServer(cfg.MetricsAddr, checks, log).Run(ctx)
		cancel()
	}()
	if err := runner.Run(ctx); err != nil {
		return err
	}
	cancel()
	return <-httpErr
}
