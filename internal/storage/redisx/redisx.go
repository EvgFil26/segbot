// Package redisx — клиент Redis и имена ключей из раздела «Контракты» SPEC.
package redisx

import (
	"context"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// Имена стримов и групп.
const (
	StreamJobs      = "segbot:jobs"
	StreamEvents    = "segbot:events"
	GroupDispatcher = "dispatchers"
	GroupNotifiers  = "notifiers"
	StreamMaxLen    = 10000
)

// KeyDialog — состояние диалога пользователя.
func KeyDialog(userID int64) string { return fmt.Sprintf("segbot:dialog:%d", userID) }

// KeyActive — блокировка активной задачи пользователя.
func KeyActive(userID int64) string { return fmt.Sprintf("segbot:active:%d", userID) }

// KeyQuota — счётчик бесплатной квоты за сутки.
func KeyQuota(userID int64, day string) string {
	return fmt.Sprintf("segbot:quota:%d:%s", userID, day)
}

// KeyPrompt — кэш разбора запроса.
func KeyPrompt(sha1hex string) string { return "segbot:prompt:" + sha1hex }

// KeyAlbum — сборка альбома по media_group_id.
func KeyAlbum(mediaGroupID string) string { return "segbot:album:" + mediaGroupID }

// Connect создаёт клиент и проверяет соединение.
func Connect(ctx context.Context, addr string) (*redis.Client, error) {
	c := redis.NewClient(&redis.Options{Addr: addr})
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := c.Ping(pingCtx).Err(); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("ping redis: %w", err)
	}
	return c, nil
}

// EnsureGroup создаёт consumer group со стримом, если их ещё нет.
func EnsureGroup(ctx context.Context, c *redis.Client, stream, group string) error {
	err := c.XGroupCreateMkStream(ctx, stream, group, "0").Err()
	if err != nil && err.Error() != "BUSYGROUP Consumer Group name already exists" {
		return fmt.Errorf("create group %s/%s: %w", stream, group, err)
	}
	return nil
}

// Enqueue кладёт задачу в segbot:jobs.
func Enqueue(ctx context.Context, c *redis.Client, jobID string) error {
	return c.XAdd(ctx, &redis.XAddArgs{
		Stream: StreamJobs,
		MaxLen: StreamMaxLen,
		Approx: true,
		Values: map[string]any{"job_id": jobID},
	}).Err()
}
