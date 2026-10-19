package dispatcher

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/EvgFil26/segbot/internal/storage/redisx"
)

// RunnerConfig — параметры чтения очереди.
type RunnerConfig struct {
	Consumer      string        // имя потребителя в группе (hostname)
	MaxInflight   int           // WORKER_MAX_INFLIGHT
	Block         time.Duration // ожидание XREADGROUP, по умолчанию 5 с
	ClaimInterval time.Duration // как часто подбирать зависшие, по умолчанию 60 с
	ClaimMinIdle  time.Duration // сколько сообщение должно висеть, по умолчанию 5 мин
	StopTimeout   time.Duration // сколько ждать текущие задачи при остановке, по умолчанию 30 с
}

func (c *RunnerConfig) defaults() {
	if c.MaxInflight < 1 {
		c.MaxInflight = 1
	}
	if c.Block <= 0 {
		c.Block = 5 * time.Second
	}
	if c.ClaimInterval <= 0 {
		c.ClaimInterval = time.Minute
	}
	if c.ClaimMinIdle <= 0 {
		c.ClaimMinIdle = 5 * time.Minute
	}
	if c.StopTimeout <= 0 {
		c.StopTimeout = 30 * time.Second
	}
}

// Runner читает segbot:jobs группой dispatchers и отдаёт задачи Processor.
type Runner struct {
	rdb  *redis.Client
	proc *Processor
	cfg  RunnerConfig
	log  *slog.Logger
	sem  chan struct{}
	wg   sync.WaitGroup
}

// NewRunner создаёт Runner.
func NewRunner(rdb *redis.Client, proc *Processor, cfg RunnerConfig, log *slog.Logger) *Runner {
	cfg.defaults()
	return &Runner{rdb: rdb, proc: proc, cfg: cfg, log: log, sem: make(chan struct{}, cfg.MaxInflight)}
}

// Run работает до отмены ctx, затем ждёт текущие задачи не дольше StopTimeout.
func (r *Runner) Run(ctx context.Context) error {
	if err := redisx.EnsureGroup(ctx, r.rdb, redisx.StreamJobs, redisx.GroupDispatcher); err != nil {
		return err
	}
	// Задачи не прерываются вместе с ctx: при остановке они дорабатывают.
	jobCtx, cancelJobs := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelJobs()

	go r.claimLoop(ctx, jobCtx)
	r.readLoop(ctx, jobCtx)

	done := make(chan struct{})
	go func() { r.wg.Wait(); close(done) }()
	select {
	case <-done:
		r.log.Info("dispatcher stopped, all jobs finished")
	case <-time.After(r.cfg.StopTimeout):
		r.log.Warn("stop timeout, unfinished jobs will be reclaimed after restart")
		cancelJobs()
	}
	return nil
}

func (r *Runner) readLoop(ctx, jobCtx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case r.sem <- struct{}{}: // читаем, только когда есть свободный слот
		}
		streams, err := r.rdb.XReadGroup(ctx, &redis.XReadGroupArgs{
			Group:    redisx.GroupDispatcher,
			Consumer: r.cfg.Consumer,
			Streams:  []string{redisx.StreamJobs, ">"},
			Count:    1,
			Block:    r.cfg.Block,
		}).Result()
		if err != nil {
			<-r.sem
			if errors.Is(err, redis.Nil) || ctx.Err() != nil {
				continue
			}
			r.log.Error("xreadgroup failed", "error", err)
			sleepCtx(ctx, time.Second)
			continue
		}
		dispatched := false
		for _, s := range streams {
			for _, msg := range s.Messages {
				dispatched = true
				r.dispatch(jobCtx, msg)
			}
		}
		if !dispatched {
			<-r.sem
		}
	}
}

// dispatch запускает обработку; слот семафора уже занят вызывающим.
func (r *Runner) dispatch(ctx context.Context, msg redis.XMessage) {
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		defer func() { <-r.sem }()
		r.handle(ctx, msg)
	}()
}

func (r *Runner) handle(ctx context.Context, msg redis.XMessage) {
	raw, _ := msg.Values["job_id"].(string)
	id, err := uuid.Parse(raw)
	if err != nil {
		r.log.Error("bad message in queue, dropping", "msg_id", msg.ID, "values", msg.Values)
		r.ack(ctx, msg.ID)
		return
	}
	if err := r.proc.Handle(ctx, id); err != nil {
		r.log.Error("job handling failed, message stays pending", "job_id", id.String(), "error", err)
		return
	}
	r.ack(ctx, msg.ID)
}

func (r *Runner) ack(ctx context.Context, msgID string) {
	if err := r.rdb.XAck(ctx, redisx.StreamJobs, redisx.GroupDispatcher, msgID).Err(); err != nil {
		r.log.Error("xack failed", "msg_id", msgID, "error", err)
	}
}

// claimLoop подбирает сообщения, которые взял и не подтвердил упавший экземпляр.
func (r *Runner) claimLoop(ctx, jobCtx context.Context) {
	t := time.NewTicker(r.cfg.ClaimInterval)
	defer t.Stop()
	for {
		r.updatePending(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		r.ClaimOnce(ctx, jobCtx)
	}
}

// ClaimOnce выполняет один проход XAUTOCLAIM (экспортирован для тестов).
func (r *Runner) ClaimOnce(ctx, jobCtx context.Context) int {
	start := "0-0"
	claimed := 0
	for {
		msgs, next, err := r.rdb.XAutoClaim(ctx, &redis.XAutoClaimArgs{
			Stream:   redisx.StreamJobs,
			Group:    redisx.GroupDispatcher,
			Consumer: r.cfg.Consumer,
			MinIdle:  r.cfg.ClaimMinIdle,
			Start:    start,
			Count:    10,
		}).Result()
		if err != nil {
			if ctx.Err() == nil {
				r.log.Error("xautoclaim failed", "error", err)
			}
			return claimed
		}
		for _, msg := range msgs {
			select {
			case <-ctx.Done():
				return claimed
			case r.sem <- struct{}{}:
			}
			r.log.Info("reclaimed stale message", "msg_id", msg.ID)
			claimed++
			r.dispatch(jobCtx, msg)
		}
		if next == "0-0" || next == "" {
			return claimed
		}
		start = next
	}
}

func (r *Runner) updatePending(ctx context.Context) {
	if r.proc.Metrics == nil {
		return
	}
	p, err := r.rdb.XPending(ctx, redisx.StreamJobs, redisx.GroupDispatcher).Result()
	if err == nil {
		r.proc.Metrics.QueuePending.Set(float64(p.Count))
	}
}

// Wait ждёт завершения запущенных задач (для тестов).
func (r *Runner) Wait() { r.wg.Wait() }

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// RedisPublisher пишет события в segbot:events.
type RedisPublisher struct{ C *redis.Client }

// Publish реализует Publisher.
func (p RedisPublisher) Publish(ctx context.Context, jobID uuid.UUID, typ EventType) error {
	return p.C.XAdd(ctx, &redis.XAddArgs{
		Stream: redisx.StreamEvents,
		MaxLen: redisx.StreamMaxLen,
		Approx: true,
		Values: map[string]any{"job_id": jobID.String(), "type": string(typ)},
	}).Err()
}

// Enqueue кладёт задачу в segbot:jobs (используют bot и segctl).
func Enqueue(ctx context.Context, rdb *redis.Client, jobID uuid.UUID) error {
	return rdb.XAdd(ctx, &redis.XAddArgs{
		Stream: redisx.StreamJobs,
		MaxLen: redisx.StreamMaxLen,
		Approx: true,
		Values: map[string]any{"job_id": jobID.String()},
	}).Err()
}
