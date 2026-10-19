package prompt

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/EvgFil26/segbot/internal/domain"
)

func TestShortcut(t *testing.T) {
	cs, ok := Shortcut("Red  car, dog and cat")
	require.True(t, ok)
	assert.Equal(t, []domain.Concept{
		{TextEN: "red car", LabelRU: "red car"},
		{TextEN: "dog", LabelRU: "dog"},
		{TextEN: "cat", LabelRU: "cat"},
	}, cs)

	_, ok = Shortcut("красные машины")
	assert.False(t, ok)
	_, ok = Shortcut("car!")
	assert.False(t, ok)
}

func TestValidate(t *testing.T) {
	cs, err := Validate([]domain.Concept{
		{TextEN: "Red Car", LabelRU: "машины"},
		{TextEN: "red car", LabelRU: "дубль"},
		{TextEN: "person"},
	}, 5)
	require.NoError(t, err)
	assert.Equal(t, []domain.Concept{
		{TextEN: "red car", LabelRU: "машины"},
		{TextEN: "person", LabelRU: "person"},
	}, cs)

	_, err = Validate(nil, 5)
	assert.ErrorIs(t, err, ErrUnparsed)
	_, err = Validate([]domain.Concept{{TextEN: "машина"}}, 5)
	assert.ErrorIs(t, err, ErrUnparsed)
	_, err = Validate([]domain.Concept{{TextEN: "a"}, {TextEN: "b"}, {TextEN: "c"}}, 2)
	assert.ErrorIs(t, err, ErrUnparsed)
}

func TestStaticParser(t *testing.T) {
	p := StaticParser{MaxConcepts: 5}
	cs, err := p.Parse(context.Background(), "машины, Люди ")
	require.NoError(t, err)
	assert.Equal(t, []domain.Concept{
		{TextEN: "машины", LabelRU: "машины"},
		{TextEN: "люди", LabelRU: "Люди"},
	}, cs)
	_, err = p.Parse(context.Background(), " , ")
	assert.ErrorIs(t, err, ErrUnparsed)
}

func llmServer(t *testing.T, answers ...string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/chat/completions", r.URL.Path)
		assert.Equal(t, "Bearer key", r.Header.Get("Authorization"))
		body, _ := io.ReadAll(r.Body)
		var req chatRequest
		require.NoError(t, json.Unmarshal(body, &req))
		assert.Equal(t, "m", req.Model)
		assert.Equal(t, SystemPrompt, req.Messages[0].Content)

		i := int(calls.Add(1)) - 1
		if i >= len(answers) {
			i = len(answers) - 1
		}
		if answers[i] == "500" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]string{"role": "assistant", "content": answers[i]}}},
		})
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestLLMParserOK(t *testing.T) {
	srv, calls := llmServer(t, "```json\n{\"concepts\":[{\"text_en\":\"red car\",\"label_ru\":\"красные машины\"}]}\n```")
	p := NewLLMParser(srv.URL+"/", "key", "m", time.Second, 5)
	cs, err := p.Parse(context.Background(), "красные машины")
	require.NoError(t, err)
	assert.Equal(t, []domain.Concept{{TextEN: "red car", LabelRU: "красные машины"}}, cs)
	assert.Equal(t, int32(1), calls.Load())
}

func TestLLMParserRetriesInvalidOnce(t *testing.T) {
	srv, calls := llmServer(t, "не json", `{"concepts":[{"text_en":"dog","label_ru":"собака"}]}`)
	p := NewLLMParser(srv.URL, "key", "m", time.Second, 5)
	cs, err := p.Parse(context.Background(), "собака")
	require.NoError(t, err)
	assert.Equal(t, "dog", cs[0].TextEN)
	assert.Equal(t, int32(2), calls.Load())
}

func TestLLMParserGivesUp(t *testing.T) {
	srv, calls := llmServer(t, `{"concepts":[]}`)
	p := NewLLMParser(srv.URL, "key", "m", time.Second, 5)
	_, err := p.Parse(context.Background(), "просто текст")
	assert.ErrorIs(t, err, ErrUnparsed)
	assert.Equal(t, int32(2), calls.Load())
}

func TestLLMParserUnavailable(t *testing.T) {
	srv, calls := llmServer(t, "500")
	p := NewLLMParser(srv.URL, "key", "m", time.Second, 5)
	_, err := p.Parse(context.Background(), "собака")
	assert.ErrorIs(t, err, ErrUnavailable)
	assert.Equal(t, int32(1), calls.Load())
}

func TestLLMParserShortcutSkipsLLM(t *testing.T) {
	srv, calls := llmServer(t, `{"concepts":[]}`)
	p := NewLLMParser(srv.URL, "key", "m", time.Second, 5)
	cs, err := p.Parse(context.Background(), "car")
	require.NoError(t, err)
	assert.Equal(t, "car", cs[0].TextEN)
	assert.Equal(t, int32(0), calls.Load())
}

type mapCache map[string]string

func (m mapCache) Get(_ context.Context, k string) (string, bool, error) {
	v, ok := m[k]
	return v, ok, nil
}

func (m mapCache) Set(_ context.Context, k, v string, _ time.Duration) error {
	m[k] = v
	return nil
}

type countingParser struct {
	n   int
	err error
}

func (c *countingParser) Parse(context.Context, string) ([]domain.Concept, error) {
	c.n++
	if c.err != nil {
		return nil, c.err
	}
	return []domain.Concept{{TextEN: "dog", LabelRU: "собака"}}, nil
}

func TestCachedParser(t *testing.T) {
	next := &countingParser{}
	var results []string
	p := &CachedParser{
		Next: next, Cache: mapCache{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Observe: func(r string) { results = append(results, r) },
	}
	ctx := context.Background()
	for range 2 {
		cs, err := p.Parse(ctx, "  Собака ")
		require.NoError(t, err)
		assert.Equal(t, "dog", cs[0].TextEN)
	}
	_, err := p.Parse(ctx, "собака")
	require.NoError(t, err)
	assert.Equal(t, 1, next.n, "второй и третий раз — из кэша")
	assert.Equal(t, []string{"ok", "cache", "cache"}, results)

	_, err = p.Parse(ctx, "dog")
	require.NoError(t, err)
	assert.Equal(t, "shortcut", results[len(results)-1])

	failing := &CachedParser{Next: &countingParser{err: ErrUnparsed}, Cache: mapCache{},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	_, err = failing.Parse(ctx, "кот")
	assert.True(t, errors.Is(err, ErrUnparsed))
}
