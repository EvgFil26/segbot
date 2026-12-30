// Package dispatcher обрабатывает задачи из очереди segbot:jobs.
package dispatcher

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/encoding/protojson"

	segv1 "github.com/EvgFil26/segbot/gen/go/segmentation/v1"
	"github.com/EvgFil26/segbot/internal/domain"
	"github.com/EvgFil26/segbot/internal/inference"
	"github.com/EvgFil26/segbot/internal/prompt"
)

// JobStore — операции с задачами, которые нужны dispatcher (реализует postgres.Repo).
type JobStore interface {
	GetJob(ctx context.Context, id uuid.UUID) (*domain.Job, error)
	StartParsing(ctx context.Context, id uuid.UUID) error
	StartRunning(ctx context.Context, id uuid.UUID, concepts []domain.Concept) error
	IncAttempts(ctx context.Context, id uuid.UUID) (int, error)
	MarkDone(ctx context.Context, id uuid.UUID, result []byte) error
	MarkFailed(ctx context.Context, id uuid.UUID, code domain.ErrorCode, msg string) error
}

// EventType — тип события в segbot:events.
type EventType string

// Типы событий.
const (
	EventRunning EventType = "running"
	EventDone    EventType = "done"
	EventFailed  EventType = "failed"
)

// Publisher публикует события для notifier.
type Publisher interface {
	Publish(ctx context.Context, jobID uuid.UUID, typ EventType) error
}

// Settings — параметры обработки.
type Settings struct {
	JobTimeout     time.Duration
	MaxAttempts    int
	ScoreThreshold float32
	MaskThreshold  float32
}

// Processor проводит одну задачу от queued до done/failed.
type Processor struct {
	Store    JobStore
	Parser   prompt.Parser
	Worker   inference.Client
	Events   Publisher
	Settings Settings
	Log      *slog.Logger
	Metrics  *Metrics
	Sleep    func(ctx context.Context, d time.Duration) error // подменяется в тестах
	Backoff  func(attempt int) time.Duration
	nowFunc  func() time.Time
}

// errLLMUnavailable отличает недоступную LLM от ошибок воркера при ретраях.
const llmUnavailable domain.ErrorCode = "llm_unavailable"

// Handle обрабатывает задачу. Ошибка означает сбой инфраструктуры (БД, Redis):
// сообщение не подтверждается и будет подобрано повторно. Ошибки самой задачи
// записываются в БД, и Handle возвращает nil.
func (p *Processor) Handle(ctx context.Context, id uuid.UUID) error {
	log := p.Log.With("job_id", id.String())
	job, err := p.Store.GetJob(ctx, id)
	if errors.Is(err, domain.ErrNotFound) {
		log.Warn("job not found, dropping message")
		return nil
	}
	if err != nil {
		return err
	}
	log = log.With("user_id", job.UserID)

	switch job.Status {
	case domain.JobDone:
		return p.Events.Publish(ctx, id, EventDone) // повторная доставка: событие могло потеряться
	case domain.JobFailed:
		return p.Events.Publish(ctx, id, EventFailed)
	case domain.JobQueued:
		if err := p.Store.StartParsing(ctx, id); err != nil {
			return fmt.Errorf("start parsing: %w", err)
		}
		fallthrough
	case domain.JobParsing:
		concepts, failed, err := p.parse(ctx, log, job)
		if err != nil || failed {
			return err
		}
		if err := p.Store.StartRunning(ctx, id, concepts); err != nil {
			return fmt.Errorf("start running: %w", err)
		}
		job.Concepts = concepts
		if err := p.Events.Publish(ctx, id, EventRunning); err != nil {
			return err
		}
	case domain.JobRunning:
		log.Info("resuming job after redelivery", "attempts", job.Attempts)
	}
	return p.run(ctx, log, job)
}

// parse разбирает запрос. failed=true — задача уже переведена в failed.
func (p *Processor) parse(ctx context.Context, log *slog.Logger, job *domain.Job) ([]domain.Concept, bool, error) {
	start := p.now()
	defer func() { p.Metrics.observeStage("parse", p.now().Sub(start)) }()

	var lastErr error
	for attempt := 1; attempt <= p.Settings.MaxAttempts; attempt++ {
		concepts, err := p.Parser.Parse(ctx, job.PromptRaw)
		if err == nil {
			log.Info("prompt parsed", "concepts", concepts)
			return concepts, false, nil
		}
		lastErr = err
		if !errors.Is(err, prompt.ErrUnavailable) {
			break
		}
		log.Warn("llm unavailable, retrying", "attempt", attempt, "error", err)
		if attempt < p.Settings.MaxAttempts {
			if err := p.sleep(ctx, p.backoff(attempt)); err != nil {
				return nil, false, err
			}
		}
	}
	code := domain.ErrPromptUnparsed
	if errors.Is(lastErr, prompt.ErrUnavailable) {
		code = llmUnavailable
	}
	return nil, true, p.fail(ctx, log, job, code, lastErr)
}

// run вызывает воркер с повторами.
func (p *Processor) run(ctx context.Context, log *slog.Logger, job *domain.Job) error {
	req := &segv1.SegmentRequest{
		JobId:          job.ID.String(),
		InputKeys:      job.InputKeys,
		Mode:           segv1.Mode_MODE_GENERAL,
		ScoreThreshold: p.Settings.ScoreThreshold,
		MaskThreshold:  p.Settings.MaskThreshold,
	}
	if job.Mode == domain.ModeProduct {
		req.Mode = segv1.Mode_MODE_PRODUCT
	}
	for _, c := range job.Concepts {
		req.Concepts = append(req.Concepts, &segv1.Concept{TextEn: c.TextEN, LabelRu: c.LabelRU})
	}

	for {
		attempt, err := p.Store.IncAttempts(ctx, job.ID)
		if err != nil {
			return fmt.Errorf("inc attempts: %w", err)
		}
		if attempt > p.Settings.MaxAttempts {
			// Повторная доставка после того, как попытки уже исчерпаны.
			return p.fail(ctx, log, job, domain.ErrInternal, errors.New("attempts exhausted"))
		}

		start := p.now()
		callCtx, cancel := context.WithTimeout(ctx, p.Settings.JobTimeout)
		resp, err := p.Worker.Segment(callCtx, req)
		cancel()
		p.Metrics.observeStage("inference", p.now().Sub(start))

		if err == nil {
			result, err := protojson.Marshal(resp)
			if err != nil {
				return fmt.Errorf("encode result: %w", err)
			}
			if err := p.Store.MarkDone(ctx, job.ID, result); err != nil {
				return fmt.Errorf("mark done: %w", err)
			}
			p.Metrics.finished(domain.JobDone, "")
			p.Metrics.observeStage("total", p.now().Sub(job.CreatedAt))
			log.Info("job done", "attempt", attempt, "inference_ms", resp.GetInferenceMs())
			return p.Events.Publish(ctx, job.ID, EventDone)
		}
		if ctx.Err() != nil {
			return ctx.Err() // сервис останавливается: задачу подберут после рестарта
		}

		code, retry := inference.Classify(err)
		log.Warn("worker call failed", "attempt", attempt, "code", code, "retry", retry, "error", err)
		if !retry || attempt >= p.Settings.MaxAttempts {
			return p.fail(ctx, log, job, code, err)
		}
		if err := p.sleep(ctx, p.backoff(attempt)); err != nil {
			return err
		}
	}
}

func (p *Processor) fail(ctx context.Context, log *slog.Logger, job *domain.Job, code domain.ErrorCode, cause error) error {
	msg := ""
	if cause != nil {
		msg = cause.Error()
	}
	if err := p.Store.MarkFailed(ctx, job.ID, code, msg); err != nil {
		return fmt.Errorf("mark failed: %w", err)
	}
	p.Metrics.finished(domain.JobFailed, code)
	log.Warn("job failed", "error_code", code, "error", msg)
	return p.Events.Publish(ctx, job.ID, EventFailed)
}

func (p *Processor) sleep(ctx context.Context, d time.Duration) error {
	if p.Sleep != nil {
		return p.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (p *Processor) backoff(attempt int) time.Duration {
	if p.Backoff != nil {
		return p.Backoff(attempt)
	}
	return Backoff(attempt)
}

func (p *Processor) now() time.Time {
	if p.nowFunc != nil {
		return p.nowFunc()
	}
	return time.Now()
}

// Backoff возвращает паузу перед повтором: 2 с после первой неудачи, 8 с после второй, далее ×4; джиттер ±20%.
func Backoff(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	base := 2 * time.Second
	for i := 1; i < attempt && base < time.Minute; i++ {
		base *= 4
	}
	jitter := 0.8 + 0.4*rand.Float64() //nolint:gosec // джиттер, не криптография
	return time.Duration(float64(base) * jitter)
}
