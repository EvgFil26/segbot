//go:build integration

// Сквозные сценарии бота из раздела «Сценарии бота» SPEC: фейковый Telegram,
// настоящие Postgres и Redis, настоящий dispatcher, фейковый воркер на bufconn.
//
//	TEST_POSTGRES_DSN=... TEST_REDIS_ADDR=... go test -tags=integration ./internal/telegram/
package telegram_test

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	segv1 "github.com/EvgFil26/segbot/gen/go/segmentation/v1"
	"github.com/EvgFil26/segbot/internal/dialog"
	"github.com/EvgFil26/segbot/internal/dispatcher"
	"github.com/EvgFil26/segbot/internal/domain"
	"github.com/EvgFil26/segbot/internal/inference"
	"github.com/EvgFil26/segbot/internal/jobs"
	"github.com/EvgFil26/segbot/internal/notifier"
	"github.com/EvgFil26/segbot/internal/prompt"
	"github.com/EvgFil26/segbot/internal/storage/postgres"
	"github.com/EvgFil26/segbot/internal/storage/redisx"
	"github.com/EvgFil26/segbot/internal/storage/s3"
	"github.com/EvgFil26/segbot/internal/telegram"
	"github.com/EvgFil26/segbot/internal/telegram/api"
	"github.com/EvgFil26/segbot/internal/telegram/tgtest"
	"github.com/EvgFil26/segbot/migrations"
)

const wait = 10 * time.Second

// memStore — S3 в памяти.
type memStore struct {
	mu sync.Mutex
	m  map[string][]byte
}

func (s *memStore) Put(_ context.Context, k string, d []byte, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[k] = d
	return nil
}

func (s *memStore) Get(_ context.Context, k string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.m[k]
	if !ok {
		return nil, s3.ErrNotFound
	}
	return d, nil
}

// worker — фейковый воркер: концепт "nothing" → 0 объектов, "broken" → INVALID_ARGUMENT.
type worker struct {
	segv1.UnimplementedSegmentationServiceServer
	store *memStore
	mu    sync.Mutex
	reqs  []*segv1.SegmentRequest
}

func (w *worker) Segment(ctx context.Context, req *segv1.SegmentRequest) (*segv1.SegmentResponse, error) {
	w.mu.Lock()
	w.reqs = append(w.reqs, req)
	w.mu.Unlock()
	img := &segv1.ImageResult{InputKey: req.GetInputKeys()[0], Width: 10, Height: 10}
	total := 0
	for _, c := range req.GetConcepts() {
		if c.GetTextEn() == "broken" {
			return nil, status.Error(codes.InvalidArgument, "cannot decode image")
		}
		n := int32(2)
		if c.GetTextEn() == "nothing" {
			n = 0
		}
		total += int(n)
		img.Concepts = append(img.Concepts, &segv1.ConceptResult{TextEn: c.GetTextEn(), LabelRu: c.GetLabelRu(), Count: n})
	}
	prefix := "outputs/" + req.GetJobId() + "/0/"
	img.OverlayKey = prefix + "overlay.jpg"
	_ = w.store.Put(ctx, img.OverlayKey, []byte("overlay-jpeg"), "image/jpeg")
	if total > 0 {
		img.CutoutKey = prefix + "cutout.png"
		_ = w.store.Put(ctx, img.CutoutKey, []byte("cutout-png"), "image/png")
	}
	return &segv1.SegmentResponse{Images: []*segv1.ImageResult{img}, ModelId: "fake"}, nil
}

type env struct {
	tg     *tgtest.Server
	rdb    *redis.Client
	repo   *postgres.Repo
	store  *memStore
	worker *worker
	jobs   *jobs.Service
}

func setup(t *testing.T, quota int) *env {
	t.Helper()
	dsn, addr := os.Getenv("TEST_POSTGRES_DSN"), os.Getenv("TEST_REDIS_ADDR")
	if dsn == "" || addr == "" {
		t.Skip("TEST_POSTGRES_DSN and TEST_REDIS_ADDR are not set")
	}
	ctx := context.Background()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))

	db, err := sql.Open("pgx", dsn)
	require.NoError(t, err)
	goose.SetBaseFS(migrations.FS)
	goose.SetLogger(goose.NopLogger())
	require.NoError(t, goose.SetDialect("postgres"))
	require.NoError(t, goose.UpContext(ctx, db, "."))
	_, err = db.ExecContext(ctx, "TRUNCATE jobs, users")
	require.NoError(t, err)
	require.NoError(t, db.Close())

	pool, err := postgres.Connect(ctx, dsn)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	rdb, err := redisx.Connect(ctx, addr)
	require.NoError(t, err)
	require.NoError(t, rdb.FlushDB(ctx).Err())
	t.Cleanup(func() { _ = rdb.Close() })

	e := &env{tg: tgtest.New(), rdb: rdb, repo: postgres.NewRepo(pool), store: &memStore{m: map[string][]byte{}}}
	t.Cleanup(e.tg.Close)
	e.worker = &worker{store: e.store}

	lis := bufconn.Listen(1 << 20)
	gs := grpc.NewServer()
	segv1.RegisterSegmentationServiceServer(gs, e.worker)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	wc, err := inference.Dial("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }))
	require.NoError(t, err)
	t.Cleanup(func() { _ = wc.Close() })

	e.jobs, err = jobs.New(e.repo, rdb, jobs.Config{FreeDailyQuota: quota, PromptMaxLen: 200, ActiveLockTTL: time.Minute})
	require.NoError(t, err)
	tg := api.New("TOKEN", e.tg.URL)

	bot := telegram.NewBot(tg, e.jobs, dialog.NewStore(rdb, time.Minute), e.repo, e.store,
		telegram.Config{FreeDailyQuota: quota, PromptMaxLen: 200, MaxConcepts: 5, PollTimeout: time.Second}, quiet, nil)
	notif := notifier.New(rdb, tg, e.repo, e.store, e.jobs, telegram.Renderer{},
		notifier.Config{Consumer: "test", Block: 200 * time.Millisecond}, quiet)
	proc := &dispatcher.Processor{
		Store: e.repo, Parser: prompt.StaticParser{MaxConcepts: 5}, Worker: wc,
		Events:   dispatcher.RedisPublisher{C: rdb},
		Settings: dispatcher.Settings{JobTimeout: 5 * time.Second, MaxAttempts: 3, ScoreThreshold: 0.5, MaskThreshold: 0.5},
		Log:      quiet, Backoff: func(int) time.Duration { return 10 * time.Millisecond },
	}
	runner := dispatcher.NewRunner(rdb, proc, dispatcher.RunnerConfig{Consumer: "test", Block: 200 * time.Millisecond}, quiet)

	runCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	for _, run := range []func(context.Context) error{bot.Run, notif.Run, runner.Run} {
		wg.Add(1)
		go func(f func(context.Context) error) { defer wg.Done(); _ = f(runCtx) }(run)
	}
	t.Cleanup(func() { cancel(); wg.Wait() })
	return e
}

var nextMsgID int64 = 1

func user(id int64) *api.User {
	return &api.User{ID: id, FirstName: "Test", Username: fmt.Sprintf("u%d", id)}
}

func (e *env) photo(uid int64, caption string) {
	fileID := fmt.Sprintf("photo-%d-%d", uid, nextMsgID)
	e.tg.AddFile(fileID, []byte("jpeg-bytes"))
	nextMsgID++
	e.tg.Push(api.Update{Message: &api.Message{
		MessageID: nextMsgID, From: user(uid), Chat: api.Chat{ID: uid, Type: "private"}, Caption: caption,
		Photo: []api.PhotoSize{{FileID: "thumb", Width: 90, Height: 90}, {FileID: fileID, Width: 1280, Height: 960}},
	}})
}

func (e *env) text(uid int64, text string) {
	nextMsgID++
	e.tg.Push(api.Update{Message: &api.Message{
		MessageID: nextMsgID, From: user(uid), Chat: api.Chat{ID: uid, Type: "private"}, Text: text,
	}})
}

func (e *env) press(uid int64, data string) {
	e.tg.Push(api.Update{CallbackQuery: &api.CallbackQuery{
		ID: uuid.NewString(), From: *user(uid), Data: data,
		Message: &api.Message{MessageID: 1, Chat: api.Chat{ID: uid, Type: "private"}},
	}})
}

// waitText ждёт текст (sendMessage/editMessageText), содержащий substr.
func (e *env) waitText(t *testing.T, substr string) {
	t.Helper()
	require.Eventually(t, func() bool {
		for _, s := range e.tg.Texts() {
			if strings.Contains(s, substr) {
				return true
			}
		}
		return false
	}, wait, 20*time.Millisecond, "no text containing %q; got %q", substr, e.tg.Texts())
}

func (e *env) jobsOf(t *testing.T, uid int64) []*domain.Job {
	t.Helper()
	var out []*domain.Job
	for _, c := range e.tg.CallsOf("sendPhoto") {
		kb := c.Params["reply_markup"]
		i := strings.Index(kb, "cut:")
		if i < 0 {
			continue
		}
		id := uuid.MustParse(kb[i+4 : i+40])
		j, err := e.repo.GetJob(context.Background(), id)
		require.NoError(t, err)
		if j.UserID == uid {
			out = append(out, j)
		}
	}
	return out
}

func (e *env) quotaUsed(t *testing.T, uid int64) int {
	t.Helper()
	v, err := e.rdb.Get(context.Background(), redisx.KeyQuota(uid, e.jobs.Day(time.Now()))).Int()
	if err == redis.Nil {
		return 0
	}
	require.NoError(t, err)
	return v
}

func (e *env) activeLock(uid int64) bool {
	n, _ := e.rdb.Exists(context.Background(), redisx.KeyActive(uid)).Result()
	return n == 1
}

// --- сценарии ----------------------------------------------------------------

func TestStartAndHelp(t *testing.T) {
	e := setup(t, 10)
	e.text(1, "/start")
	e.waitText(t, "Бесплатно — 10 фото сегодня")
	e.text(1, "/help")
	e.waitText(t, "до 5 объектов за раз")
	require.Len(t, e.tg.WaitFor("setMyCommands", 1, wait), 1)
}

func TestPhotoWithCaption(t *testing.T) {
	e := setup(t, 10)
	e.photo(1, "машины, люди")

	photos := e.tg.WaitFor("sendPhoto", 1, wait)
	require.Len(t, photos, 1)
	p := photos[0]
	assert.Equal(t, []byte("overlay-jpeg"), p.File)
	assert.Equal(t, "Нашёл 4 объекта:\n• машины — 2\n• люди — 2", p.Params["caption"])
	assert.Contains(t, p.Params["reply_markup"], "Вырезать в PNG")
	assert.Contains(t, p.Params["reply_markup"], "Другой запрос")

	texts := e.tg.Texts()
	assert.Equal(t, "В очереди…", texts[0])
	require.Eventually(t, func() bool { return len(e.tg.CallsOf("deleteMessage")) == 1 }, wait, 20*time.Millisecond)

	jobs := e.jobsOf(t, 1)
	require.Len(t, jobs, 1)
	require.Eventually(t, func() bool {
		j, _ := e.repo.GetJob(context.Background(), jobs[0].ID)
		return j.NotifiedAt != nil
	}, wait, 20*time.Millisecond)
	assert.NotZero(t, jobs[0].StatusMessageID)
	assert.Equal(t, 1, e.quotaUsed(t, 1))
	require.Eventually(t, func() bool { return !e.activeLock(1) }, wait, 20*time.Millisecond)
	// Взяли самый большой размер фото, а не миниатюру.
	assert.Equal(t, "photo", strings.Split(e.tg.CallsOf("getFile")[0].Params["file_id"], "-")[0])
}

func TestPhotoThenText(t *testing.T) {
	e := setup(t, 10)
	e.photo(1, "")
	e.waitText(t, "Что выделить на фото?")
	assert.Equal(t, 0, e.quotaUsed(t, 1), "квота списывается только при создании задачи")
	e.text(1, "собаки")
	photos := e.tg.WaitFor("sendPhoto", 1, wait)
	require.Len(t, photos, 1)
	assert.Contains(t, photos[0].Params["caption"], "собаки — 2")

	// После задачи диалог сброшен: следующий текст без фото.
	e.text(1, "кошки")
	e.waitText(t, "Сначала пришли фото")
}

func TestTextWithoutPhoto(t *testing.T) {
	e := setup(t, 10)
	e.text(1, "машины")
	e.waitText(t, "Сначала пришли фото")
}

func TestCancel(t *testing.T) {
	e := setup(t, 10)
	e.photo(1, "")
	e.waitText(t, "Что выделить")
	e.text(1, "/cancel")
	e.waitText(t, "Отменено.")
	e.text(1, "машины")
	e.waitText(t, "Сначала пришли фото")
}

func TestBusy(t *testing.T) {
	e := setup(t, 10)
	require.NoError(t, e.rdb.Set(context.Background(), redisx.KeyActive(1), "other-job", time.Minute).Err())
	e.photo(1, "машины")
	e.waitText(t, "Подожди, ещё обрабатываю прошлое фото.")
	assert.Equal(t, 0, e.quotaUsed(t, 1))
}

func TestQuotaExhausted(t *testing.T) {
	e := setup(t, 1)
	e.photo(1, "машины")
	e.tg.WaitFor("sendPhoto", 1, wait)
	require.Eventually(t, func() bool { return !e.activeLock(1) }, wait, 20*time.Millisecond)
	e.photo(1, "люди")
	e.waitText(t, "Бесплатные 1 фото на сегодня закончились")
	assert.Equal(t, 1, e.quotaUsed(t, 1))
}

func TestNothingFoundRefundsQuota(t *testing.T) {
	e := setup(t, 10)
	e.photo(1, "nothing")
	e.waitText(t, "Ничего не нашёл по запросу «nothing» (понял как: nothing)")
	require.Eventually(t, func() bool { return e.quotaUsed(t, 1) == 0 }, wait, 20*time.Millisecond)
	assert.Empty(t, e.tg.CallsOf("sendPhoto"))
}

func TestFailedJobRefundsQuota(t *testing.T) {
	e := setup(t, 10)
	e.photo(1, "broken")
	e.waitText(t, "Не получилось обработать фото. Квота не списана")
	require.Eventually(t, func() bool { return e.quotaUsed(t, 1) == 0 && !e.activeLock(1) }, wait, 20*time.Millisecond)
}

func TestCutoutAndRetryButtons(t *testing.T) {
	e := setup(t, 10)
	e.photo(1, "машины")
	e.tg.WaitFor("sendPhoto", 1, wait)
	job := e.jobsOf(t, 1)[0]

	e.press(1, "cut:"+job.ID.String())
	docs := e.tg.WaitFor("sendDocument", 1, wait)
	require.Len(t, docs, 1)
	assert.Equal(t, "cutout.png", docs[0].FileName)
	assert.Equal(t, []byte("cutout-png"), docs[0].File)

	require.Eventually(t, func() bool { return !e.activeLock(1) }, wait, 20*time.Millisecond)
	e.press(1, "retry:"+job.ID.String())
	e.waitText(t, "Что выделить на фото?")
	e.text(1, "люди")
	photos := e.tg.WaitFor("sendPhoto", 2, wait)
	require.Len(t, photos, 2)
	assert.Contains(t, photos[1].Params["caption"], "люди — 2")

	e.worker.mu.Lock()
	defer e.worker.mu.Unlock()
	require.Len(t, e.worker.reqs, 2)
	assert.Equal(t, e.worker.reqs[0].GetInputKeys(), e.worker.reqs[1].GetInputKeys(), "то же фото без повторной загрузки")
	assert.Len(t, e.tg.CallsOf("getFile"), 1)
}

func TestCutoutNothingAndForeignJob(t *testing.T) {
	e := setup(t, 10)
	e.photo(1, "машины")
	e.tg.WaitFor("sendPhoto", 1, wait)
	job := e.jobsOf(t, 1)[0]

	e.press(2, "cut:"+job.ID.String())
	require.Eventually(t, func() bool {
		for _, c := range e.tg.CallsOf("answerCallbackQuery") {
			if c.Params["text"] == "Это не твой запрос" {
				return true
			}
		}
		return false
	}, wait, 20*time.Millisecond)
	assert.Empty(t, e.tg.CallsOf("sendDocument"))
}

func TestUnsupportedInputs(t *testing.T) {
	e := setup(t, 10)
	e.tg.Push(api.Update{Message: &api.Message{MessageID: 900, From: user(1), Chat: api.Chat{ID: 1, Type: "private"},
		Video: &api.FileRef{FileID: "v"}}})
	e.tg.Push(api.Update{Message: &api.Message{MessageID: 901, From: user(1), Chat: api.Chat{ID: 1, Type: "private"},
		Document: &api.Document{FileID: "d", MimeType: "application/pdf"}}})
	e.tg.Push(api.Update{Message: &api.Message{MessageID: 902, From: user(1), Chat: api.Chat{ID: 1, Type: "private"},
		Photo: []api.PhotoSize{{FileID: "huge", Width: 9000, Height: 9000, FileSize: 30 << 20}}, Caption: "машины"}})
	require.Eventually(t, func() bool {
		var only, big int
		for _, s := range e.tg.Texts() {
			if s == "Пока умею работать только с фото." {
				only++
			}
			if s == "Файл слишком большой, пришли до 20 МБ." {
				big++
			}
		}
		return only == 2 && big == 1
	}, wait, 20*time.Millisecond, "got %q", e.tg.Texts())
}

func TestGroupChatIgnored(t *testing.T) {
	e := setup(t, 10)
	e.tg.Push(api.Update{Message: &api.Message{MessageID: 1, From: user(1), Chat: api.Chat{ID: -100, Type: "group"}, Text: "/start"}})
	e.text(1, "/help") // маркер: после него точно обработан и групповой апдейт
	e.waitText(t, "Как пользоваться")
	assert.Len(t, e.tg.Texts(), 1)
}

func TestPromptTooLong(t *testing.T) {
	e := setup(t, 10)
	e.photo(1, strings.Repeat("а", 201))
	e.waitText(t, "Запрос должен быть от 1 до 200 символов")
	assert.Equal(t, 0, e.quotaUsed(t, 1))
	assert.False(t, e.activeLock(1))
}

func TestRateLimitOnResultIsRetried(t *testing.T) {
	e := setup(t, 10)
	e.tg.FailNext["sendPhoto"] = http.StatusTooManyRequests
	e.photo(1, "машины")
	photos := e.tg.WaitFor("sendPhoto", 1, wait)
	require.Len(t, photos, 1, "после 429 и паузы retry_after результат отправлен")
}
