package prompt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/EvgFil26/segbot/internal/domain"
)

// SystemPrompt — системный промпт LLM. Менять только осознанно (см. SPEC).
const SystemPrompt = `Ты переводишь запрос пользователя в список концептов для модели сегментации SAM3.
Правила:
- Верни только JSON: {"concepts":[{"text_en":"...","label_ru":"..."}]}
- text_en — короткая английская именная группа в единственном числе, 1–4 слова: "car", "red car", "person", "coffee mug".
- Сохраняй цвет, материал и другие признаки из запроса: "красные машины" → "red car".
- Не добавляй объекты, которых нет в запросе. Не пиши глаголы и предлоги.
- label_ru — как назвать группу пользователю: по-русски, коротко, как в запросе.
- Не больше 5 концептов. Если объектов в запросе нет — {"concepts":[]}.`

// LLMParser вызывает любой OpenAI-совместимый /chat/completions.
type LLMParser struct {
	BaseURL     string
	APIKey      string
	Model       string
	MaxConcepts int
	HTTP        *http.Client
}

// NewLLMParser создаёт парсер с таймаутом запроса.
func NewLLMParser(baseURL, apiKey, model string, timeout time.Duration, maxConcepts int) *LLMParser {
	return &LLMParser{
		BaseURL:     strings.TrimRight(baseURL, "/"),
		APIKey:      apiKey,
		Model:       model,
		MaxConcepts: maxConcepts,
		HTTP:        &http.Client{Timeout: timeout},
	}
}

// Parse реализует Parser: короткий путь для латиницы, иначе LLM с одной повторной
// попыткой при невалидном ответе.
func (p *LLMParser) Parse(ctx context.Context, raw string) ([]domain.Concept, error) {
	if cs, ok := Shortcut(raw); ok {
		return Validate(cs, p.MaxConcepts)
	}
	var lastErr error
	for range 2 {
		cs, err := p.call(ctx, raw)
		if err != nil {
			if errors.Is(err, ErrUnavailable) {
				return nil, err
			}
			lastErr = err
			continue
		}
		valid, err := Validate(cs, p.MaxConcepts)
		if err == nil {
			return valid, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

type chatRequest struct {
	Model       string        `json:"model"`
	Temperature float64       `json:"temperature"`
	Messages    []chatMessage `json:"messages"`
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatResponse struct {
	Choices []struct {
		Message chatMessage `json:"message"`
	} `json:"choices"`
}

func (p *LLMParser) call(ctx context.Context, raw string) ([]domain.Concept, error) {
	body, err := json.Marshal(chatRequest{
		Model: p.Model,
		Messages: []chatMessage{
			{Role: "system", Content: SystemPrompt},
			{Role: "user", Content: raw},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("encode llm request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.BaseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build llm request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if p.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.APIKey)
	}
	resp, err := p.HTTP.Do(req)
	if err != nil {
		return nil, errors.Join(ErrUnavailable, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, errors.Join(ErrUnavailable, err)
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return nil, errors.Join(ErrUnavailable, fmt.Errorf("llm http %d", resp.StatusCode))
	}
	if resp.StatusCode != http.StatusOK {
		// 4xx (ключ, модель) — ошибка конфигурации, а не запроса пользователя:
		// считаем LLM недоступной, причина видна в error_message.
		return nil, errors.Join(ErrUnavailable, fmt.Errorf("llm http %d: %s", resp.StatusCode, truncate(data, 200)))
	}
	var cr chatResponse
	if err := json.Unmarshal(data, &cr); err != nil || len(cr.Choices) == 0 {
		return nil, errors.Join(ErrUnparsed, errors.New("bad llm response envelope"))
	}
	return decodeConcepts(cr.Choices[0].Message.Content)
}

// decodeConcepts достаёт JSON из ответа модели, даже если он обёрнут в ```json.
func decodeConcepts(content string) ([]domain.Concept, error) {
	start, end := strings.Index(content, "{"), strings.LastIndex(content, "}")
	if start < 0 || end <= start {
		return nil, errors.Join(ErrUnparsed, errors.New("no json in llm answer"))
	}
	var out struct {
		Concepts []domain.Concept `json:"concepts"`
	}
	if err := json.Unmarshal([]byte(content[start:end+1]), &out); err != nil {
		return nil, errors.Join(ErrUnparsed, fmt.Errorf("decode llm json: %w", err))
	}
	return out.Concepts, nil
}

func truncate(b []byte, n int) string {
	if len(b) > n {
		return string(b[:n]) + "…"
	}
	return string(b)
}
