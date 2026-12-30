// Package notifier читает segbot:events и доставляет результат пользователю.
package notifier

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"google.golang.org/protobuf/encoding/protojson"

	segv1 "github.com/EvgFil26/segbot/gen/go/segmentation/v1"
	"github.com/EvgFil26/segbot/internal/domain"
	"github.com/EvgFil26/segbot/internal/storage/redisx"
	"github.com/EvgFil26/segbot/internal/telegram/api"
)

// Repo — нужные notifier операции с БД.
type Repo interface {
	GetJob(ctx context.Context, id uuid.UUID) (*domain.Job, error)
	MarkNotified(ctx context.Context, id uuid.UUID) (bool, error)
}

// Store — чтение картинок из S3.
type Store interface {
	Get(ctx context.Context, key string) ([]byte, error)
}

// Finisher снимает блокировку активной задачи и при необходимости возвращает квоту.
type Finisher interface {
	Finish(ctx context.Context, j *domain.Job, refund bool) error
}

// Renderer — тексты и клавиатура (из пакета telegram, чтобы тексты жили в одном месте).
type Renderer interface {
	Processing() string
	Result(concepts []*segv1.ConceptResult) string
	NothingFound(prompt string, concepts []*segv1.ConceptResult) string
	Failed() string
	Keyboard(jobID uuid.UUID) *api.InlineKeyboardMarkup
}

// Config — параметры.
type Config struct {
	Consumer           string
	ChargeEmptyResults bool
	Block              time.Duration // по умолчанию 5 с
	ClaimInterval      time.Duration // по умолчанию 30 с
	ClaimMinIdle       time.Duration // по умолчанию 60 с
}

// Notifier — consumer группы notifiers.
type Notifier struct {
	rdb    *redis.Client
	tg     *api.Client
	repo   Repo
	store  Store
	finish Finisher
	render Renderer
	cfg    Config
	log    *slog.Logger
}

// New создаёт notifier.
func New(rdb *redis.Client, tg *api.Client, repo Repo, store Store, finish Finisher, render Renderer,
	cfg Config, log *slog.Logger) *Notifier {
	if cfg.Block <= 0 {
		cfg.Block = 5 * time.Second
	}
	if cfg.ClaimInterval <= 0 {
		cfg.ClaimInterval = 30 * time.Second
	}
	if cfg.ClaimMinIdle <= 0 {
		cfg.ClaimMinIdle = time.Minute
	}
	return &Notifier{rdb: rdb, tg: tg, repo: repo, store: store, finish: finish, render: render, cfg: cfg, log: log}
}

// Run читает события до отмены ctx. События обрабатываются по одному: их мало,
// а порядок running → done для одной задачи так сохраняется.
func (n *Notifier) Run(ctx context.Context) error {
	if err := redisx.EnsureGroup(ctx, n.rdb, redisx.StreamEvents, redisx.GroupNotifiers); err != nil {
		return err
	}
	lastClaim := time.Now()
	for ctx.Err() == nil {
		if time.Since(lastClaim) >= n.cfg.ClaimInterval {
			n.claim(ctx)
			lastClaim = time.Now()
		}
		res, err := n.rdb.XReadGroup(ctx, &redis.XReadGroupArgs{
			Group: redisx.GroupNotifiers, Consumer: n.cfg.Consumer,
			Streams: []string{redisx.StreamEvents, ">"}, Count: 10, Block: n.cfg.Block,
		}).Result()
		if err != nil {
			if errors.Is(err, redis.Nil) || ctx.Err() != nil {
				continue
			}
			n.log.Error("xreadgroup events failed", "error", err)
			sleep(ctx, time.Second)
			continue
		}
		for _, s := range res {
			for _, m := range s.Messages {
				n.process(context.WithoutCancel(ctx), m)
			}
		}
	}
	return nil
}

func (n *Notifier) claim(ctx context.Context) {
	msgs, _, err := n.rdb.XAutoClaim(ctx, &redis.XAutoClaimArgs{
		Stream: redisx.StreamEvents, Group: redisx.GroupNotifiers, Consumer: n.cfg.Consumer,
		MinIdle: n.cfg.ClaimMinIdle, Start: "0-0", Count: 20,
	}).Result()
	if err != nil {
		if ctx.Err() == nil {
			n.log.Error("xautoclaim events failed", "error", err)
		}
		return
	}
	for _, m := range msgs {
		n.process(context.WithoutCancel(ctx), m)
	}
}

func (n *Notifier) process(ctx context.Context, m redis.XMessage) {
	raw, _ := m.Values["job_id"].(string)
	typ, _ := m.Values["type"].(string)
	id, err := uuid.Parse(raw)
	if err != nil {
		n.log.Error("bad event, dropping", "msg_id", m.ID, "values", m.Values)
		n.ack(ctx, m.ID)
		return
	}
	if err := n.Handle(ctx, id, typ); err != nil {
		n.log.Error("event handling failed, will retry", "job_id", raw, "type", typ, "error", err)
		return
	}
	n.ack(ctx, m.ID)
}

func (n *Notifier) ack(ctx context.Context, msgID string) {
	if err := n.rdb.XAck(ctx, redisx.StreamEvents, redisx.GroupNotifiers, msgID).Err(); err != nil {
		n.log.Error("xack event failed", "msg_id", msgID, "error", err)
	}
}

// Handle обрабатывает одно событие. Ошибка = повторить позже.
func (n *Notifier) Handle(ctx context.Context, id uuid.UUID, typ string) error {
	job, err := n.repo.GetJob(ctx, id)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if job.NotifiedAt != nil {
		return nil // уже доставлено
	}
	log := n.log.With("job_id", id.String(), "user_id", job.UserID)

	switch typ {
	case "running":
		if job.StatusMessageID != 0 && !job.Status.IsFinal() {
			if err := n.withRetry(ctx, func() error {
				return n.tg.EditMessageText(ctx, job.ChatID, job.StatusMessageID, n.render.Processing())
			}); err != nil {
				log.Warn("update status message", "error", err)
			}
		}
		return nil
	case "done", "failed":
		refund, err := n.deliver(ctx, log, job)
		if err != nil {
			return err
		}
		first, err := n.repo.MarkNotified(ctx, id)
		if err != nil {
			return err
		}
		if !first {
			return nil // параллельный экземпляр успел раньше
		}
		if err := n.finish.Finish(ctx, job, refund); err != nil {
			return err
		}
		log.Info("result delivered", "status", job.Status, "refund", refund)
		return nil
	default:
		log.Warn("unknown event type", "type", typ)
		return nil
	}
}

// deliver отправляет итог. refund=true — квоту нужно вернуть.
func (n *Notifier) deliver(ctx context.Context, log *slog.Logger, job *domain.Job) (bool, error) {
	if job.Status != domain.JobDone {
		n.replaceStatus(ctx, job, n.render.Failed())
		return true, nil
	}
	var resp segv1.SegmentResponse
	if err := protojson.Unmarshal(job.Result, &resp); err != nil || len(resp.GetImages()) == 0 {
		log.Error("bad job result", "error", err)
		n.replaceStatus(ctx, job, n.render.Failed())
		return true, nil
	}
	img := resp.GetImages()[0]
	total := 0
	for _, c := range img.GetConcepts() {
		total += int(c.GetCount())
	}
	if total == 0 {
		n.replaceStatus(ctx, job, n.render.NothingFound(job.PromptRaw, img.GetConcepts()))
		return !n.cfg.ChargeEmptyResults, nil
	}

	overlay, err := n.store.Get(ctx, img.GetOverlayKey())
	if err != nil {
		return false, fmt.Errorf("get overlay: %w", err)
	}
	err = n.withRetry(ctx, func() error {
		_, err := n.tg.SendPhoto(ctx, job.ChatID, "result.jpg", overlay,
			n.render.Result(img.GetConcepts()), n.render.Keyboard(job.ID))
		return err
	})
	if err != nil && !permanent(err) {
		return false, err
	}
	if err != nil {
		log.Warn("result not delivered, user unreachable", "error", err)
	}
	if job.StatusMessageID != 0 {
		_ = n.tg.DeleteMessage(ctx, job.ChatID, job.StatusMessageID)
	}
	return false, nil
}

// replaceStatus редактирует статусное сообщение, а если его нет — шлёт новое.
func (n *Notifier) replaceStatus(ctx context.Context, job *domain.Job, text string) {
	err := n.withRetry(ctx, func() error {
		if job.StatusMessageID != 0 {
			return n.tg.EditMessageText(ctx, job.ChatID, job.StatusMessageID, text)
		}
		_, err := n.tg.SendMessage(ctx, job.ChatID, text, nil)
		return err
	})
	if err != nil {
		n.log.Warn("status update failed", "job_id", job.ID.String(), "error", err)
	}
}

// withRetry повторяет вызов один раз после паузы из ответа 429.
func (n *Notifier) withRetry(ctx context.Context, f func() error) error {
	err := f()
	if wait := api.RetryAfter(err); wait > 0 {
		sleep(ctx, wait)
		err = f()
	}
	return err
}

// permanent — ошибки, которые не исправятся повтором (бот заблокирован, чат удалён).
func permanent(err error) bool {
	var te *api.Error
	return errors.As(err, &te) && te.Code >= 400 && te.Code < 500 && te.Code != http.StatusTooManyRequests
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
