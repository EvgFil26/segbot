//go:build integration

// Интеграционные тесты dispatcher: настоящие Postgres и Redis, воркер — фейковый
// gRPC-сервер в памяти (bufconn).
//
//	TEST_POSTGRES_DSN=postgres://segbot:segbot@localhost:5432/segbot?sslmode=disable \
//	TEST_REDIS_ADDR=localhost:6379 go test -tags=integration ./internal/dispatcher/
//
// Тесты очищают таблицы users/jobs и стримы segbot:*. Не запускай на боевой базе.
package dispatcher_test

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/encoding/protojson"

	segv1 "github.com/EvgFil26/segbot/gen/go/segmentation/v1"
	"github.com/EvgFil26/segbot/internal/dispatcher"
	"github.com/EvgFil26/segbot/internal/domain"
	"github.com/EvgFil26/segbot/internal/inference"
	"github.com/EvgFil26/segbot/internal/prompt"
	"github.com/EvgFil26/segbot/internal/storage/postgres"
	"github.com/EvgFil26/segbot/internal/storage/redisx"
	"github.com/EvgFil26/segbot/migrations"
)

// fakeWorker отвечает ошибками из errs по очереди, затем успехом.
type fakeWorker struct {
	segv1.UnimplementedSegmentationServiceServer
	errs  []codes.Code
	calls atomic.Int32
}

func (w *fakeWorker) Segment(_ context.Context, req *segv1.SegmentRequest) (*segv1.SegmentResponse, error) {
	n := int(w.calls.Add(1))
	if n <= len(w.errs) {
		return nil, status.Error(w.errs[n-1], "fake error")
	}
	img := &segv1.ImageResult{InputKey: req.GetInputKeys()[0], OverlayKey: "outputs/" + req.GetJobId() + "/0/overlay.jpg"}
	for _, c := range req.GetConcepts() {
		img.Concepts = append(img.Concepts, &segv1.ConceptResult{TextEn: c.GetTextEn(), LabelRu: c.GetLabelRu(), Count: 2})
	}
	return &segv1.SegmentResponse{Images: []*segv1.ImageResult{img}, ModelId: "fake"}, nil
}

type env struct {
	repo   *postgres.Repo
	rdb    *redis.Client
	worker *fakeWorker
	client *inference.GRPC
}

func setup(t *testing.T, errs ...codes.Code) *env {
	t.Helper()
	dsn, addr := os.Getenv("TEST_POSTGRES_DSN"), os.Getenv("TEST_REDIS_ADDR")
	if dsn == "" || addr == "" {
		t.Skip("TEST_POSTGRES_DSN and TEST_REDIS_ADDR are not set")
	}
	ctx := context.Background()

	sqlDB, err := sql.Open("pgx", dsn)
	require.NoError(t, err)
	goose.SetBaseFS(migrations.FS)
	require.NoError(t, goose.SetDialect("postgres"))
	goose.SetLogger(goose.NopLogger())
	require.NoError(t, goose.UpContext(ctx, sqlDB, "."))
	_, err = sqlDB.ExecContext(ctx, "TRUNCATE jobs, users")
	require.NoError(t, err)
	require.NoError(t, sqlDB.Close())

	pool, err := postgres.Connect(ctx, dsn)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	rdb, err := redisx.Connect(ctx, addr)
	require.NoError(t, err)
	require.NoError(t, rdb.Del(ctx, redisx.StreamJobs, redisx.StreamEvents).Err())
	t.Cleanup(func() { _ = rdb.Close() })

	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	w := &fakeWorker{errs: errs}
	segv1.RegisterSegmentationServiceServer(srv, w)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	client, err := inference.Dial("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }))
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })

	return &env{repo: postgres.NewRepo(pool), rdb: rdb, worker: w, client: client}
}

func (e *env) processor() *dispatcher.Processor {
	return &dispatcher.Processor{
		Store:    e.repo,
		Parser:   prompt.StaticParser{MaxConcepts: 5},
		Worker:   e.client,
		Events:   dispatcher.RedisPublisher{C: e.rdb},
		Settings: dispatcher.Settings{JobTimeout: 5 * time.Second, MaxAttempts: 3, ScoreThreshold: 0.5, MaskThreshold: 0.5},
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		Backoff:  func(int) time.Duration { return 10 * time.Millisecond },
	}
}

func (e *env) newJob(t *testing.T, prompt string) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, e.repo.UpsertUser(ctx, domain.User{ID: 42, Username: "test"}))
	id := uuid.New()
	require.NoError(t, e.repo.CreateJob(ctx, domain.Job{
		ID: id, UserID: 42, ChatID: 42, Mode: domain.ModeGeneral, PromptRaw: prompt,
		InputKeys: []string{"inputs/x.jpg"}, ChargedFrom: domain.ChargeFree,
	}))
	return id
}

// waitEvent ждёт финальное событие задачи в segbot:events.
func (e *env) waitEvent(t *testing.T, id uuid.UUID) []string {
	t.Helper()
	ctx := context.Background()
	var types []string
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		msgs, err := e.rdb.XRange(ctx, redisx.StreamEvents, "-", "+").Result()
		require.NoError(t, err)
		types = types[:0]
		for _, m := range msgs {
			if m.Values["job_id"] == id.String() {
				types = append(types, m.Values["type"].(string))
			}
		}
		if n := len(types); n > 0 && types[n-1] != string(dispatcher.EventRunning) {
			return types
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("no final event for job %s, got %v", id, types)
	return nil
}

func startRunner(t *testing.T, e *env, cfg dispatcher.RunnerConfig) *dispatcher.Runner {
	t.Helper()
	if cfg.Consumer == "" {
		cfg.Consumer = "test"
	}
	cfg.Block = 200 * time.Millisecond
	r := dispatcher.NewRunner(e.rdb, e.processor(), cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = r.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return r
}

func pending(t *testing.T, e *env) int64 {
	t.Helper()
	p, err := e.rdb.XPending(context.Background(), redisx.StreamJobs, redisx.GroupDispatcher).Result()
	require.NoError(t, err)
	return p.Count
}

func TestQueuedToDone(t *testing.T) {
	e := setup(t)
	startRunner(t, e, dispatcher.RunnerConfig{})
	id := e.newJob(t, "car, person")
	require.NoError(t, dispatcher.Enqueue(context.Background(), e.rdb, id))

	require.Equal(t, []string{"running", "done"}, e.waitEvent(t, id))
	j, err := e.repo.GetJob(context.Background(), id)
	require.NoError(t, err)
	require.Equal(t, domain.JobDone, j.Status)
	require.Equal(t, 1, j.Attempts)
	require.Len(t, j.Concepts, 2)
	require.NotNil(t, j.StartedAt)
	require.NotNil(t, j.FinishedAt)
	var resp segv1.SegmentResponse
	require.NoError(t, protojson.Unmarshal(j.Result, &resp))
	require.Equal(t, "fake", resp.GetModelId())
	require.Equal(t, int32(2), resp.GetImages()[0].GetConcepts()[1].GetCount())
	require.Eventually(t, func() bool { return pending(t, e) == 0 }, 2*time.Second, 50*time.Millisecond)
}

func TestRetriesThenDone(t *testing.T) {
	e := setup(t, codes.Unavailable, codes.ResourceExhausted)
	startRunner(t, e, dispatcher.RunnerConfig{})
	id := e.newJob(t, "dog")
	require.NoError(t, dispatcher.Enqueue(context.Background(), e.rdb, id))

	require.Equal(t, []string{"running", "done"}, e.waitEvent(t, id))
	j, err := e.repo.GetJob(context.Background(), id)
	require.NoError(t, err)
	require.Equal(t, 3, j.Attempts)
	require.Equal(t, int32(3), e.worker.calls.Load())
}

func TestBadInputFails(t *testing.T) {
	e := setup(t, codes.InvalidArgument)
	startRunner(t, e, dispatcher.RunnerConfig{})
	id := e.newJob(t, "dog")
	require.NoError(t, dispatcher.Enqueue(context.Background(), e.rdb, id))

	require.Equal(t, []string{"running", "failed"}, e.waitEvent(t, id))
	j, err := e.repo.GetJob(context.Background(), id)
	require.NoError(t, err)
	require.Equal(t, domain.JobFailed, j.Status)
	require.Equal(t, domain.ErrBadInput, j.ErrorCode)
	require.Equal(t, int32(1), e.worker.calls.Load())
}

func TestUnparsedPromptFails(t *testing.T) {
	e := setup(t)
	startRunner(t, e, dispatcher.RunnerConfig{})
	id := e.newJob(t, " , ")
	require.NoError(t, dispatcher.Enqueue(context.Background(), e.rdb, id))

	require.Equal(t, []string{"failed"}, e.waitEvent(t, id))
	j, err := e.repo.GetJob(context.Background(), id)
	require.NoError(t, err)
	require.Equal(t, domain.ErrPromptUnparsed, j.ErrorCode)
	require.Equal(t, int32(0), e.worker.calls.Load())
}

// Сообщение взял «упавший» потребитель и не подтвердил — его подбирает XAUTOCLAIM.
func TestReclaimStaleMessage(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	require.NoError(t, redisx.EnsureGroup(ctx, e.rdb, redisx.StreamJobs, redisx.GroupDispatcher))
	id := e.newJob(t, "cat")
	require.NoError(t, dispatcher.Enqueue(ctx, e.rdb, id))

	_, err := e.rdb.XReadGroup(ctx, &redis.XReadGroupArgs{
		Group: redisx.GroupDispatcher, Consumer: "dead", Streams: []string{redisx.StreamJobs, ">"}, Count: 1,
	}).Result()
	require.NoError(t, err)
	require.Equal(t, int64(1), pending(t, e))

	startRunner(t, e, dispatcher.RunnerConfig{
		Consumer: "alive", ClaimInterval: 100 * time.Millisecond, ClaimMinIdle: 200 * time.Millisecond,
	})
	require.Equal(t, []string{"running", "done"}, e.waitEvent(t, id))
	require.Eventually(t, func() bool { return pending(t, e) == 0 }, 2*time.Second, 50*time.Millisecond)
}

// Повторная доставка уже завершённой задачи не вызывает воркер второй раз.
func TestRedeliveryIsIdempotent(t *testing.T) {
	e := setup(t)
	startRunner(t, e, dispatcher.RunnerConfig{})
	id := e.newJob(t, "car")
	ctx := context.Background()
	require.NoError(t, dispatcher.Enqueue(ctx, e.rdb, id))
	e.waitEvent(t, id)

	require.NoError(t, dispatcher.Enqueue(ctx, e.rdb, id))
	require.Eventually(t, func() bool {
		msgs, _ := e.rdb.XRange(ctx, redisx.StreamEvents, "-", "+").Result()
		return len(msgs) == 3 // running, done, done (повтор)
	}, 5*time.Second, 50*time.Millisecond)
	require.Equal(t, int32(1), e.worker.calls.Load())
}

func TestTwoJobsInParallel(t *testing.T) {
	e := setup(t)
	startRunner(t, e, dispatcher.RunnerConfig{MaxInflight: 2})
	ctx := context.Background()
	a, b := e.newJob(t, "car"), e.newJob(t, "dog")
	require.NoError(t, dispatcher.Enqueue(ctx, e.rdb, a))
	require.NoError(t, dispatcher.Enqueue(ctx, e.rdb, b))
	require.Equal(t, "done", last(e.waitEvent(t, a)))
	require.Equal(t, "done", last(e.waitEvent(t, b)))
}

func last(s []string) string { return s[len(s)-1] }
