// Package prompt превращает русский текст пользователя в английские концепты для SAM3.
package prompt

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/EvgFil26/segbot/internal/domain"
)

// Parser разбирает запрос пользователя.
type Parser interface {
	Parse(ctx context.Context, raw string) ([]domain.Concept, error)
}

// ErrUnparsed — запрос не удалось превратить в концепты. Повтор не поможет.
var ErrUnparsed = errors.New("prompt cannot be parsed into concepts")

// ErrUnavailable — LLM недоступна (сеть, 5xx, таймаут). Повтор может помочь.
var ErrUnavailable = errors.New("prompt parser unavailable")

var (
	textENRe   = regexp.MustCompile(`^[a-z0-9 -]{1,40}$`)
	latinOnly  = regexp.MustCompile(`^[A-Za-z0-9 ,\-]+$`)
	andSplitRe = regexp.MustCompile(`\s+and\s+`)
	spacesRe   = regexp.MustCompile(`\s+`)
)

// Shortcut разбирает запрос из латиницы без LLM: "red car, dog and cat".
// Возвращает ok=false, если запрос не латинский.
func Shortcut(raw string) ([]domain.Concept, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || !latinOnly.MatchString(raw) {
		return nil, false
	}
	var out []domain.Concept
	for _, part := range strings.Split(raw, ",") {
		for _, p := range andSplitRe.Split(part, -1) {
			p = normalize(p)
			if p != "" {
				out = append(out, domain.Concept{TextEN: p, LabelRU: p})
			}
		}
	}
	return out, true
}

// Validate проверяет и нормализует концепты от LLM: 1..maxConcepts, text_en по
// правилам SAM3, без дубликатов. Ошибка оборачивает ErrUnparsed.
func Validate(cs []domain.Concept, maxConcepts int) ([]domain.Concept, error) {
	return validate(cs, maxConcepts, true)
}

func validate(cs []domain.Concept, maxConcepts int, strictEN bool) ([]domain.Concept, error) {
	seen := make(map[string]bool, len(cs))
	out := make([]domain.Concept, 0, len(cs))
	for _, c := range cs {
		en := normalize(c.TextEN)
		if en == "" {
			continue
		}
		if strictEN && !textENRe.MatchString(en) {
			return nil, errors.Join(ErrUnparsed, errors.New("invalid text_en: "+c.TextEN))
		}
		if seen[en] {
			continue
		}
		seen[en] = true
		label := strings.TrimSpace(c.LabelRU)
		if label == "" {
			label = en
		}
		out = append(out, domain.Concept{TextEN: en, LabelRU: label})
	}
	if len(out) == 0 {
		return nil, errors.Join(ErrUnparsed, errors.New("no concepts"))
	}
	if len(out) > maxConcepts {
		return nil, errors.Join(ErrUnparsed, errors.New("too many concepts"))
	}
	return out, nil
}

func normalize(s string) string {
	return spacesRe.ReplaceAllString(strings.ToLower(strings.TrimSpace(s)), " ")
}

// StaticParser — для тестов и локальной разработки без LLM: делит строку по запятым
// и не переводит. Fake-воркер принимает любой текст, настоящая SAM3 — нет.
type StaticParser struct {
	MaxConcepts int
}

// Parse реализует Parser.
func (p StaticParser) Parse(_ context.Context, raw string) ([]domain.Concept, error) {
	if cs, ok := Shortcut(raw); ok {
		return Validate(cs, p.MaxConcepts)
	}
	var cs []domain.Concept
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		cs = append(cs, domain.Concept{TextEN: part, LabelRU: part})
	}
	return validate(cs, p.MaxConcepts, false)
}
