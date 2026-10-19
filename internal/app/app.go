// Package app — общий запуск инфраструктуры для cmd/bot и cmd/dispatcher.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/EvgFil26/segbot/internal/config"
	"github.com/EvgFil26/segbot/internal/observability"
	"github.com/EvgFil26/segbot/internal/storage/postgres"
	"github.com/EvgFil26/segbot/internal/storage/redisx"
	"github.com/EvgFil26/segbot/internal/storage/s3"
)

// Deps — подключения к хранилищам.
type Deps struct {
	DB    *pgxpool.Pool
	Redis *redis.Client
	S3    *s3.Store
}

// Connect подключается к Postgres, Redis и S3 и готовит бакет.
func Connect(ctx context.Context, c config.Common, log *slog.Logger) (*Deps, error) {
	db, err := postgres.Connect(ctx, c.PostgresDSN)
	if err != nil {
		return nil, err
	}
	rdb, err := redisx.Connect(ctx, c.RedisAddr)
	if err != nil {
		db.Close()
		return nil, err
	}
	store, err := s3.New(s3.Config{
		Endpoint: c.S3Endpoint, AccessKey: c.S3AccessKey, SecretKey: c.S3SecretKey,
		Bucket: c.S3Bucket, UseSSL: c.S3UseSSL,
	})
	if err != nil {
		db.Close()
		_ = rdb.Close()
		return nil, err
	}
	if err := store.EnsureBucket(ctx, c.S3RetentionDays); errors.Is(err, s3.ErrLifecycleUnsupported) {
		log.Warn("s3 lifecycle not applied, old files will not expire automatically", "error", err)
	} else if err != nil {
		db.Close()
		_ = rdb.Close()
		return nil, fmt.Errorf("ensure bucket: %w", err)
	}
	log.Info("storage connected")
	return &Deps{DB: db, Redis: rdb, S3: store}, nil
}

// Checks — проверки для /readyz.
func (d *Deps) Checks() map[string]observability.Check {
	return map[string]observability.Check{
		"postgres": func(ctx context.Context) error { return d.DB.Ping(ctx) },
		"redis":    func(ctx context.Context) error { return d.Redis.Ping(ctx).Err() },
		"s3":       d.S3.Ping,
	}
}

// Close закрывает подключения.
func (d *Deps) Close() {
	d.DB.Close()
	_ = d.Redis.Close()
}
