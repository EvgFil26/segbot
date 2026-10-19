package prompt

import (
	"context"
	"crypto/sha1" //nolint:gosec // ключ кэша, не криптография
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/EvgFil26/segbot/internal/domain"
	"github.com/EvgFil26/segbot/internal/storage/redisx"
)

// CacheTTL — сколько хранится разобранный запрос.
const CacheTTL = 30 * 24 * time.Hour

// Cache — хранилище кэша (Redis в бою, map в тестах).
type Cache interface {
	Get(ctx context.Context, key string) (string, bool, error)
	Set(ctx context.Context, key, value string, ttl time.Duration) error
}

// Observer получает исход каждого разбора: ok | cache | shortcut | error.
type Observer func(result string)

// CachedParser — декоратор: сначала кэш, потом вложенный парсер.
type CachedParser struct {
	Next    Parser
	Cache   Cache
	Log     *slog.Logger
	Observe Observer
}

// Parse реализует Parser. Ошибки кэша не роняют разбор.
func (p *CachedParser) Parse(ctx context.Context, raw string) ([]domain.Concept, error) {
	if _, ok := Shortcut(raw); ok {
		p.observe("shortcut")
		return p.Next.Parse(ctx, raw)
	}
	key := CacheKey(raw)
	if v, ok, err := p.Cache.Get(ctx, key); err != nil {
		p.Log.Warn("prompt cache get failed", "error", err)
	} else if ok {
		var cs []domain.Concept
		if err := json.Unmarshal([]byte(v), &cs); err == nil && len(cs) > 0 {
			p.observe("cache")
			return cs, nil
		}
	}
	cs, err := p.Next.Parse(ctx, raw)
	if err != nil {
		p.observe("error")
		return nil, err
	}
	p.observe("ok")
	if b, err := json.Marshal(cs); err == nil {
		if err := p.Cache.Set(ctx, key, string(b), CacheTTL); err != nil {
			p.Log.Warn("prompt cache set failed", "error", err)
		}
	}
	return cs, nil
}

func (p *CachedParser) observe(r string) {
	if p.Observe != nil {
		p.Observe(r)
	}
}

// CacheKey = segbot:prompt:{sha1(lower(trim(prompt)))}.
func CacheKey(raw string) string {
	sum := sha1.Sum([]byte(strings.ToLower(strings.TrimSpace(raw)))) //nolint:gosec
	return redisx.KeyPrompt(hex.EncodeToString(sum[:]))
}

// RedisCache реализует Cache поверх Redis.
type RedisCache struct{ C *redis.Client }

// Get реализует Cache.
func (c RedisCache) Get(ctx context.Context, key string) (string, bool, error) {
	v, err := c.C.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return v, true, nil
}

// Set реализует Cache.
func (c RedisCache) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	return c.C.Set(ctx, key, value, ttl).Err()
}
