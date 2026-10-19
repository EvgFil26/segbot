package dispatcher

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	segv1 "github.com/EvgFil26/segbot/gen/go/segmentation/v1"
	"github.com/EvgFil26/segbot/internal/domain"
	"github.com/EvgFil26/segbot/internal/prompt"
)

// --- фейки ---------------------------------------------------------------

type memStore struct {
	mu   sync.Mutex
	jobs map[uuid.UUID]*domain.Job
}

func newMemStore(j domain.Job) *memStore {
	return &memStore{jobs: map[uuid.UUID]*domain.Job{j.ID: &j}}
}

func (s *memStore) get(id uuid.UUID) domain.Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	return *s.jobs[id]
}

func (s *memStore) GetJob(_ context.Context, id uuid.UUID) (*domain.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, ok := s.jobs[id]
	if !ok {
		return nil, domain.ErrNotFound
	}
	c := *j
	return &c, nil
}

func (s *memStore) move(id uuid.UUID, to domain.JobStatus, f func(j *domain.Job)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	j := s.jobs[id]
	if !j.Status.CanTransition(to) {
		return domain.ErrStatusConflict
	}
	j.Status = to
	if f != nil {
		f(j)
	}
	return nil
}

func (s *memStore) StartParsing(_ context.Context, id uuid.UUID) error {
	return s.move(id, domain.JobParsing, nil)
}

func (s *memStore) StartRunning(_ context.Context, id uuid.UUID, cs []domain.Concept) error {
	return s.move(id, domain.JobRunning, func(j *domain.Job) { j.Concepts = cs })
}

func (s *memStore) IncAttempts(_ context.Context, id uuid.UUID) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j := s.jobs[id]
	if j.Status != domain.JobRunning {
		return 0, domain.ErrStatusConflict
	}
	j.Attempts++
	return j.Attempts, nil
}

func (s *memStore) MarkDone(_ context.Context, id uuid.UUID, res []byte) error {
	return s.move(id, domain.JobDone, func(j *domain.Job) { j.Result = res })
}

func (s *memStore) MarkFailed(_ context.Context, id uuid.UUID, code domain.ErrorCode, msg string) error {
	return s.move(id, domain.JobFailed, func(j *domain.Job) { j.ErrorCode, j.ErrorMessage = code, msg })
}

type fakeWorker struct {
	errs  []error // ошибка на каждую попытку; после конца списка — успех
	calls int
	last  *segv1.SegmentRequest
}

func (w *fakeWorker) Segment(_ context.Context, req *segv1.SegmentRequest) (*segv1.SegmentResponse, error) {
	w.calls++
	w.last = req
	if w.calls <= len(w.errs) && w.errs[w.calls-1] != nil {
		return nil, w.errs[w.calls-1]
	}
	return &segv1.SegmentResponse{ModelId: "fake", Images: []*segv1.ImageResult{{InputKey: req.GetInputKeys()[0]}}}, nil
}

type recPublisher struct{ events []EventType }

func (p *recPublisher) Publish(_ context.Context, _ uuid.UUID, t EventType) error {
	p.events = append(p.events, t)
	return nil
}

type stubParser struct {
	errs  []error
	calls int
}

func (p *stubParser) Parse(context.Context, string) ([]domain.Concept, error) {
	p.calls++
	if p.calls <= len(p.errs) {
		return nil, p.errs[p.calls-1]
	}
	return []domain.Concept{{TextEN: "car", LabelRU: "машины"}}, nil
}

type harness struct {
	store  *memStore
	worker *fakeWorker
	events *recPublisher
	parser *stubParser
	proc   *Processor
	sleeps []time.Duration
	job    domain.Job
}

func newHarness(t *testing.T, status domain.JobStatus) *harness {
	t.Helper()
	job := domain.Job{
		ID: uuid.New(), UserID: 7, Status: status, Mode: domain.ModeGeneral,
		PromptRaw: "машины", InputKeys: []string{"inputs/a.jpg"}, CreatedAt: time.Now(),
	}
	h := &harness{store: newMemStore(job), worker: &fakeWorker{}, events: &recPublisher{}, parser: &stubParser{}, job: job}
	h.proc = &Processor{
		Store: h.store, Parser: h.parser, Worker: h.worker, Events: h.events,
		Settings: Settings{JobTimeout: time.Second, MaxAttempts: 3, ScoreThreshold: 0.5, MaskThreshold: 0.5},
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		Sleep:    func(_ context.Context, d time.Duration) error { h.sleeps = append(h.sleeps, d); return nil },
		Backoff:  func(a int) time.Duration { return time.Duration(a) * time.Second },
	}
	return h
}

func (h *harness) run(t *testing.T) domain.Job {
	t.Helper()
	require.NoError(t, h.proc.Handle(context.Background(), h.job.ID))
	return h.store.get(h.job.ID)
}

// --- тесты ---------------------------------------------------------------

func TestHappyPath(t *testing.T) {
	h := newHarness(t, domain.JobQueued)
	j := h.run(t)
	assert.Equal(t, domain.JobDone, j.Status)
	assert.Equal(t, 1, j.Attempts)
	assert.Contains(t, string(j.Result), `"modelId":"fake"`)
	assert.Equal(t, []EventType{EventRunning, EventDone}, h.events.events)
	assert.Equal(t, "car", h.worker.last.GetConcepts()[0].GetTextEn())
	assert.Equal(t, segv1.Mode_MODE_GENERAL, h.worker.last.GetMode())
	assert.Equal(t, j.ID.String(), h.worker.last.GetJobId())
}

func TestWorkerErrorCodes(t *testing.T) {
	cases := []struct {
		name     string
		errs     []error
		status   domain.JobStatus
		code     domain.ErrorCode
		calls    int
		attempts int
	}{
		{"bad input fails at once", []error{status.Error(codes.InvalidArgument, "x")}, domain.JobFailed, domain.ErrBadInput, 1, 1},
		{"missing file fails at once", []error{status.Error(codes.NotFound, "x")}, domain.JobFailed, domain.ErrFileMissing, 1, 1},
		{"unavailable then ok", []error{status.Error(codes.Unavailable, "x"), status.Error(codes.Unavailable, "x")}, domain.JobDone, "", 3, 3},
		{"oom always", []error{status.Error(codes.ResourceExhausted, "x"), status.Error(codes.ResourceExhausted, "x"), status.Error(codes.ResourceExhausted, "x")}, domain.JobFailed, domain.ErrGPUOOM, 3, 3},
		{"timeout then ok", []error{status.Error(codes.DeadlineExceeded, "x")}, domain.JobDone, "", 2, 2},
		{"internal always", []error{status.Error(codes.Internal, "x"), status.Error(codes.Internal, "x"), status.Error(codes.Internal, "x")}, domain.JobFailed, domain.ErrInternal, 3, 3},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, domain.JobQueued)
			h.worker.errs = c.errs
			j := h.run(t)
			assert.Equal(t, c.status, j.Status)
			assert.Equal(t, c.code, j.ErrorCode)
			assert.Equal(t, c.calls, h.worker.calls)
			assert.Equal(t, c.attempts, j.Attempts)
			last := EventDone
			if c.status == domain.JobFailed {
				last = EventFailed
			}
			assert.Equal(t, last, h.events.events[len(h.events.events)-1])
		})
	}
}

func TestBackoffBetweenRetries(t *testing.T) {
	h := newHarness(t, domain.JobQueued)
	h.worker.errs = []error{status.Error(codes.Unavailable, "x"), status.Error(codes.Unavailable, "x")}
	h.run(t)
	assert.Equal(t, []time.Duration{time.Second, 2 * time.Second}, h.sleeps)
}

func TestPromptUnparsed(t *testing.T) {
	h := newHarness(t, domain.JobQueued)
	h.parser.errs = []error{prompt.ErrUnparsed}
	j := h.run(t)
	assert.Equal(t, domain.JobFailed, j.Status)
	assert.Equal(t, domain.ErrPromptUnparsed, j.ErrorCode)
	assert.Equal(t, 1, h.parser.calls, "непонятый запрос не повторяем")
	assert.Equal(t, 0, h.worker.calls)
	assert.Equal(t, []EventType{EventFailed}, h.events.events)
}

func TestLLMUnavailableRetriesThenFails(t *testing.T) {
	h := newHarness(t, domain.JobQueued)
	h.parser.errs = []error{prompt.ErrUnavailable, prompt.ErrUnavailable, prompt.ErrUnavailable}
	j := h.run(t)
	assert.Equal(t, domain.JobFailed, j.Status)
	assert.Equal(t, llmUnavailable, j.ErrorCode)
	assert.Equal(t, 3, h.parser.calls)
}

func TestLLMUnavailableRecovers(t *testing.T) {
	h := newHarness(t, domain.JobQueued)
	h.parser.errs = []error{prompt.ErrUnavailable}
	j := h.run(t)
	assert.Equal(t, domain.JobDone, j.Status)
	assert.Equal(t, 2, h.parser.calls)
}

func TestRedeliveryOfFinishedJobRepublishes(t *testing.T) {
	h := newHarness(t, domain.JobDone)
	h.run(t)
	assert.Equal(t, 0, h.worker.calls)
	assert.Equal(t, []EventType{EventDone}, h.events.events)
}

func TestResumeRunningJob(t *testing.T) {
	h := newHarness(t, domain.JobRunning)
	h.store.jobs[h.job.ID].Concepts = []domain.Concept{{TextEN: "dog", LabelRU: "собака"}}
	h.store.jobs[h.job.ID].Attempts = 1
	j := h.run(t)
	assert.Equal(t, domain.JobDone, j.Status)
	assert.Equal(t, 0, h.parser.calls, "концепты уже есть, LLM не вызываем")
	assert.Equal(t, "dog", h.worker.last.GetConcepts()[0].GetTextEn())
	assert.Equal(t, 2, j.Attempts)
}

func TestResumeRunningJobWithAttemptsExhausted(t *testing.T) {
	h := newHarness(t, domain.JobRunning)
	h.store.jobs[h.job.ID].Attempts = 3
	j := h.run(t)
	assert.Equal(t, domain.JobFailed, j.Status)
	assert.Equal(t, 0, h.worker.calls)
}

func TestMissingJobIsDropped(t *testing.T) {
	h := newHarness(t, domain.JobQueued)
	require.NoError(t, h.proc.Handle(context.Background(), uuid.New()))
}

type brokenStore struct{ *memStore }

func (b brokenStore) GetJob(context.Context, uuid.UUID) (*domain.Job, error) {
	return nil, errors.New("db down")
}

func TestInfraErrorIsReturned(t *testing.T) {
	h := newHarness(t, domain.JobQueued)
	h.proc.Store = brokenStore{h.store}
	assert.Error(t, h.proc.Handle(context.Background(), h.job.ID))
}

func TestProductMode(t *testing.T) {
	h := newHarness(t, domain.JobQueued)
	h.store.jobs[h.job.ID].Mode = domain.ModeProduct
	h.run(t)
	assert.Equal(t, segv1.Mode_MODE_PRODUCT, h.worker.last.GetMode())
}

func TestBackoffSchedule(t *testing.T) {
	for i := 0; i < 50; i++ {
		b1, b2 := Backoff(1), Backoff(2)
		assert.InDelta(t, 2.0, b1.Seconds(), 0.4+1e-9)
		assert.InDelta(t, 8.0, b2.Seconds(), 1.6+1e-9)
	}
}
