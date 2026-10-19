// Package jobs — создание задач: проверки, квота, блокировка, постановка в очередь.
//
// Создание идёт в два шага, чтобы id статусного сообщения попал в задачу до того,
// как dispatcher может её закончить:
//
//	res, err := svc.Reserve(...)   // проверки 1–4 из SPEC: блок, активная задача, длина, квота
//	... скачать фото, отправить статусное сообщение ...
//	id, err := svc.Commit(ctx, res, ...) // вставка в БД + XADD
//	// при любой ошибке между ними: svc.Release(ctx, res)
package jobs

import (
	"context"
	"errors"
	"fmt"
	"time"
	_ "time/tzdata" // зона Europe/Moscow в distroless-образе
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/EvgFil26/segbot/internal/domain"
	"github.com/EvgFil26/segbot/internal/storage/redisx"
)

// Ошибки проверок — их тексты для пользователя выбирает бот.
var (
	ErrBlocked      = errors.New("user is blocked")
	ErrBusy         = errors.New("user already has an active job")
	ErrPromptLength = errors.New("prompt length out of range")
	ErrQuota        = errors.New("daily quota exhausted")
)

// Repo — нужные сервису операции с БД (реализует postgres.Repo).
type Repo interface {
	GetUser(ctx context.Context, id int64) (*domain.User, error)
	CreateJob(ctx context.Context, j domain.Job) error
	CountQueuedBefore(ctx context.Context, id uuid.UUID) (int, error)
}

// Config — лимиты.
type Config struct {
	FreeDailyQuota int
	PromptMaxLen   int
	ActiveLockTTL  time.Duration // JOB_TIMEOUT × JOB_MAX_ATTEMPTS + 60 с
}

// Service создаёт задачи.
type Service struct {
	repo Repo
	rdb  *redis.Client
	cfg  Config
	loc  *time.Location
	now  func() time.Time
}

// New создаёт сервис.
func New(repo Repo, rdb *redis.Client, cfg Config) (*Service, error) {
	loc, err := time.LoadLocation("Europe/Moscow")
	if err != nil {
		return nil, fmt.Errorf("load Europe/Moscow: %w", err)
	}
	return &Service{repo: repo, rdb: rdb, cfg: cfg, loc: loc, now: time.Now}, nil
}

// Reservation — занятые слот активной задачи и единица квоты.
type Reservation struct {
	UserID int64
	Prompt string
	day    string
}

// Day — сутки по Москве, к которым относится квота.
func (s *Service) Day(t time.Time) string { return t.In(s.loc).Format("2006-01-02") }

// Reserve выполняет проверки 1–4 по порядку из SPEC.
func (s *Service) Reserve(ctx context.Context, userID int64, prompt string) (*Reservation, error) {
	u, err := s.repo.GetUser(ctx, userID)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return nil, err
	}
	if u != nil && u.IsBlocked {
		return nil, ErrBlocked
	}

	ok, err := s.rdb.SetNX(ctx, redisx.KeyActive(userID), "pending", s.cfg.ActiveLockTTL).Result()
	if err != nil {
		return nil, fmt.Errorf("set active lock: %w", err)
	}
	if !ok {
		return nil, ErrBusy
	}
	res := &Reservation{UserID: userID, Prompt: prompt, day: s.Day(s.now())}

	if n := utf8.RuneCountInString(prompt); n < 1 || n > s.cfg.PromptMaxLen {
		s.releaseLock(ctx, userID)
		return nil, ErrPromptLength
	}

	used, err := s.rdb.Incr(ctx, redisx.KeyQuota(userID, res.day)).Result()
	if err != nil {
		s.releaseLock(ctx, userID)
		return nil, fmt.Errorf("incr quota: %w", err)
	}
	if used == 1 {
		s.rdb.Expire(ctx, redisx.KeyQuota(userID, res.day), 48*time.Hour)
	}
	if used > int64(s.cfg.FreeDailyQuota) {
		s.rdb.Decr(ctx, redisx.KeyQuota(userID, res.day))
		s.releaseLock(ctx, userID)
		return nil, ErrQuota
	}
	return res, nil
}

// CommitParams — данные задачи.
type CommitParams struct {
	ChatID          int64
	Mode            domain.Mode
	InputKeys       []string
	StatusMessageID int64
}

// Commit вставляет задачу и ставит её в очередь. Возвращает id и позицию в очереди.
// При ошибке резерв не освобождается — вызывающий делает Release.
func (s *Service) Commit(ctx context.Context, res *Reservation, p CommitParams) (uuid.UUID, int, error) {
	id := uuid.New()
	if p.Mode == "" {
		p.Mode = domain.ModeGeneral
	}
	err := s.repo.CreateJob(ctx, domain.Job{
		ID: id, UserID: res.UserID, ChatID: p.ChatID, Mode: p.Mode, PromptRaw: res.Prompt,
		InputKeys: p.InputKeys, ChargedFrom: domain.ChargeFree, StatusMessageID: p.StatusMessageID,
	})
	if err != nil {
		return uuid.Nil, 0, err
	}
	s.rdb.Set(ctx, redisx.KeyActive(res.UserID), id.String(), redis.KeepTTL)
	if err := redisx.Enqueue(ctx, s.rdb, id.String()); err != nil {
		return uuid.Nil, 0, fmt.Errorf("enqueue: %w", err)
	}
	pos, err := s.repo.CountQueuedBefore(ctx, id)
	if err != nil {
		pos = 0 // позиция — только для текста, не повод падать
	}
	return id, pos, nil
}

// Release откатывает резерв: освобождает слот и возвращает квоту.
func (s *Service) Release(ctx context.Context, res *Reservation) {
	if res == nil {
		return
	}
	s.rdb.Decr(ctx, redisx.KeyQuota(res.UserID, res.day))
	s.releaseLock(ctx, res.UserID)
}

func (s *Service) releaseLock(ctx context.Context, userID int64) {
	s.rdb.Del(ctx, redisx.KeyActive(userID))
}

// Finish вызывается notifier после доставки результата: снимает блокировку активной
// задачи и при refund=true возвращает квоту за сутки, когда задача была создана.
func (s *Service) Finish(ctx context.Context, j *domain.Job, refund bool) error {
	if refund && j.ChargedFrom == domain.ChargeFree {
		if err := s.rdb.Decr(ctx, redisx.KeyQuota(j.UserID, s.Day(j.CreatedAt))).Err(); err != nil {
			return fmt.Errorf("refund quota: %w", err)
		}
	}
	// Снимаем блокировку, только если она принадлежит этой задаче.
	const script = `if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("DEL", KEYS[1]) end return 0`
	return s.rdb.Eval(ctx, script, []string{redisx.KeyActive(j.UserID)}, j.ID.String()).Err()
}

// QuotaLeft — сколько бесплатных фото осталось сегодня.
func (s *Service) QuotaLeft(ctx context.Context, userID int64) int {
	used, err := s.rdb.Get(ctx, redisx.KeyQuota(userID, s.Day(s.now()))).Int()
	if err != nil {
		used = 0
	}
	if left := s.cfg.FreeDailyQuota - used; left > 0 {
		return left
	}
	return 0
}
