// Package dialog — машина состояний диалога с пользователем (раздел «Сценарии бота» SPEC).
package dialog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/EvgFil26/segbot/internal/storage/redisx"
)

// State — состояние диалога.
type State string

// Состояния.
const (
	Idle           State = "idle"
	AwaitingPrompt State = "awaiting_prompt"
)

// Event — что прислал пользователь.
type Event int

// События.
const (
	PhotoWithCaption Event = iota
	PhotoNoCaption
	Text
	Cancel
	RetryButton
	TTLExpired
)

// Action — что сделать в ответ.
type Action int

// Действия.
const (
	CreateJobFromNewPhoto   Action = iota // задача по присланному фото, подпись = запрос
	SavePhotoAndAsk                       // сохранить фото, спросить «Что выделить?»
	AskPhotoFirst                         // «Сначала пришли фото»
	CreateJobFromSavedPhoto               // задача по сохранённому фото, текст = запрос
	ResetAndConfirm                       // удалить состояние, «Отменено»
	AskPromptForJobPhoto                  // взять фото из задачи, спросить «Что выделить?»
	Nothing                               // ничего не отправлять
)

// Decide — таблица переходов из SPEC. Возвращает действие и новое состояние.
func Decide(s State, e Event) (Action, State) {
	switch e {
	case Cancel:
		return ResetAndConfirm, Idle
	case RetryButton:
		return AskPromptForJobPhoto, AwaitingPrompt
	case TTLExpired:
		return Nothing, Idle
	case PhotoWithCaption:
		return CreateJobFromNewPhoto, Idle
	case PhotoNoCaption:
		return SavePhotoAndAsk, AwaitingPrompt
	case Text:
		if s == AwaitingPrompt {
			return CreateJobFromSavedPhoto, Idle
		}
		return AskPhotoFirst, Idle
	}
	return Nothing, s
}

// Session — сохранённое состояние пользователя.
type Session struct {
	State     State     `json:"state"`
	InputKeys []string  `json:"input_keys,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// Store хранит сессии в Redis-хэше segbot:dialog:{user_id} с TTL.
type Store struct {
	rdb *redis.Client
	ttl time.Duration
}

// NewStore создаёт хранилище.
func NewStore(rdb *redis.Client, ttl time.Duration) *Store { return &Store{rdb: rdb, ttl: ttl} }

// Get возвращает сессию; если её нет или истёк TTL — Idle.
func (s *Store) Get(ctx context.Context, userID int64) (Session, error) {
	vals, err := s.rdb.HGetAll(ctx, redisx.KeyDialog(userID)).Result()
	if errors.Is(err, redis.Nil) || (err == nil && len(vals) == 0) {
		return Session{State: Idle}, nil
	}
	if err != nil {
		return Session{}, fmt.Errorf("get dialog %d: %w", userID, err)
	}
	sess := Session{State: State(vals["state"])}
	if raw := vals["input_keys"]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &sess.InputKeys); err != nil {
			return Session{State: Idle}, nil // битое состояние = начать заново
		}
	}
	sess.CreatedAt, _ = time.Parse(time.RFC3339, vals["created_at"])
	if sess.State != AwaitingPrompt || len(sess.InputKeys) == 0 {
		return Session{State: Idle}, nil
	}
	return sess, nil
}

// SetAwaiting сохраняет фото и ждёт текст запроса.
func (s *Store) SetAwaiting(ctx context.Context, userID int64, inputKeys []string) error {
	raw, err := json.Marshal(inputKeys)
	if err != nil {
		return err
	}
	key := redisx.KeyDialog(userID)
	pipe := s.rdb.TxPipeline()
	pipe.Del(ctx, key)
	pipe.HSet(ctx, key, map[string]any{
		"state":      string(AwaitingPrompt),
		"input_keys": string(raw),
		"created_at": time.Now().UTC().Format(time.RFC3339),
	})
	pipe.Expire(ctx, key, s.ttl)
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("set dialog %d: %w", userID, err)
	}
	return nil
}

// Clear удаляет состояние (возврат в Idle).
func (s *Store) Clear(ctx context.Context, userID int64) error {
	return s.rdb.Del(ctx, redisx.KeyDialog(userID)).Err()
}
