// Package api — минимальный клиент Telegram Bot API на стандартной библиотеке.
// Реализованы только методы, которые нужны SegBot.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// DefaultBaseURL — адрес Bot API. Для Local Bot API Server задаётся свой.
const DefaultBaseURL = "https://api.telegram.org"

// MaxDownloadBytes — лимит getFile в облачном Bot API.
const MaxDownloadBytes = 20 << 20

// Client — клиент Bot API.
type Client struct {
	token   string
	baseURL string
	http    *http.Client
	// OnError вызывается при каждой ошибке метода (для метрик).
	OnError func(method string, code int)
}

// New создаёт клиент. Таймаут HTTP должен быть больше таймаута long polling.
func New(token, baseURL string) *Client {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	return &Client{
		token:   token,
		baseURL: strings.TrimRight(baseURL, "/"),
		http:    &http.Client{Timeout: 70 * time.Second},
	}
}

// Error — ошибка, которую вернул Telegram.
type Error struct {
	Method      string
	Code        int
	Description string
	RetryAfter  time.Duration // для 429
}

func (e *Error) Error() string {
	return fmt.Sprintf("telegram %s: %d %s", e.Method, e.Code, e.Description)
}

// IsNotModified — Telegram ругается, если отредактировать сообщение тем же текстом.
func IsNotModified(err error) bool {
	var te *Error
	return errors.As(err, &te) && strings.Contains(te.Description, "message is not modified")
}

// RetryAfter возвращает задержку из ошибки 429 или 0.
func RetryAfter(err error) time.Duration {
	var te *Error
	if errors.As(err, &te) && te.Code == http.StatusTooManyRequests {
		return te.RetryAfter
	}
	return 0
}

type envelope struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	ErrorCode   int             `json:"error_code"`
	Description string          `json:"description"`
	Parameters  struct {
		RetryAfter int `json:"retry_after"`
	} `json:"parameters"`
}

func (c *Client) methodURL(method string) string {
	return c.baseURL + "/bot" + c.token + "/" + method
}

// call отправляет JSON-запрос и раскладывает result в out (если out != nil).
func (c *Client) call(ctx context.Context, method string, params any, out any) error {
	body, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("encode %s: %w", method, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.methodURL(method), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return c.do(req, method, out)
}

func (c *Client) do(req *http.Request, method string, out any) error {
	resp, err := c.http.Do(req)
	if err != nil {
		// Токен входит в URL: не отдаём его в логи.
		var ue interface{ Unwrap() error }
		if errors.As(err, &ue) {
			err = ue.Unwrap()
		}
		c.report(method, 0)
		return fmt.Errorf("telegram %s: %w", method, err)
	}
	defer resp.Body.Close()
	var env envelope
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&env); err != nil {
		c.report(method, resp.StatusCode)
		return fmt.Errorf("telegram %s: decode response (http %d): %w", method, resp.StatusCode, err)
	}
	if !env.OK {
		c.report(method, env.ErrorCode)
		return &Error{
			Method: method, Code: env.ErrorCode, Description: env.Description,
			RetryAfter: time.Duration(env.Parameters.RetryAfter) * time.Second,
		}
	}
	if out != nil {
		if err := json.Unmarshal(env.Result, out); err != nil {
			return fmt.Errorf("telegram %s: decode result: %w", method, err)
		}
	}
	return nil
}

func (c *Client) report(method string, code int) {
	if c.OnError != nil {
		c.OnError(method, code)
	}
}

// --- методы -----------------------------------------------------------------

// GetMe проверяет токен.
func (c *Client) GetMe(ctx context.Context) (*User, error) {
	var u User
	return &u, c.call(ctx, "getMe", struct{}{}, &u)
}

// GetUpdates — long polling.
func (c *Client) GetUpdates(ctx context.Context, offset int64, timeoutSec int) ([]Update, error) {
	var ups []Update
	err := c.call(ctx, "getUpdates", map[string]any{
		"offset":          offset,
		"timeout":         timeoutSec,
		"allowed_updates": []string{"message", "callback_query"},
	}, &ups)
	return ups, err
}

// SetMyCommands задаёт меню команд.
func (c *Client) SetMyCommands(ctx context.Context, cmds []BotCommand) error {
	return c.call(ctx, "setMyCommands", map[string]any{"commands": cmds}, nil)
}

// SendMessage отправляет текст.
func (c *Client) SendMessage(ctx context.Context, chatID int64, text string, kb *InlineKeyboardMarkup) (*Message, error) {
	p := map[string]any{"chat_id": chatID, "text": text}
	if kb != nil {
		p["reply_markup"] = kb
	}
	var m Message
	return &m, c.call(ctx, "sendMessage", p, &m)
}

// EditMessageText меняет текст сообщения. «Не изменено» не считается ошибкой.
func (c *Client) EditMessageText(ctx context.Context, chatID, messageID int64, text string) error {
	err := c.call(ctx, "editMessageText", map[string]any{
		"chat_id": chatID, "message_id": messageID, "text": text,
	}, nil)
	if IsNotModified(err) {
		return nil
	}
	return err
}

// DeleteMessage удаляет сообщение.
func (c *Client) DeleteMessage(ctx context.Context, chatID, messageID int64) error {
	return c.call(ctx, "deleteMessage", map[string]any{"chat_id": chatID, "message_id": messageID}, nil)
}

// AnswerCallbackQuery закрывает «часики» на кнопке; text — всплывающая подсказка.
func (c *Client) AnswerCallbackQuery(ctx context.Context, id, text string) error {
	p := map[string]any{"callback_query_id": id}
	if text != "" {
		p["text"] = text
	}
	return c.call(ctx, "answerCallbackQuery", p, nil)
}

// SendPhoto отправляет картинку файлом (multipart).
func (c *Client) SendPhoto(ctx context.Context, chatID int64, filename string, data []byte, caption string, kb *InlineKeyboardMarkup) (*Message, error) {
	return c.sendFile(ctx, "sendPhoto", "photo", chatID, filename, data, caption, kb)
}

// SendDocument отправляет файл без сжатия (сохраняет прозрачность PNG).
func (c *Client) SendDocument(ctx context.Context, chatID int64, filename string, data []byte, caption string) (*Message, error) {
	return c.sendFile(ctx, "sendDocument", "document", chatID, filename, data, caption, nil)
}

func (c *Client) sendFile(ctx context.Context, method, field string, chatID int64, filename string,
	data []byte, caption string, kb *InlineKeyboardMarkup) (*Message, error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	_ = w.WriteField("chat_id", strconv.FormatInt(chatID, 10))
	if caption != "" {
		_ = w.WriteField("caption", caption)
	}
	if kb != nil {
		b, err := json.Marshal(kb)
		if err != nil {
			return nil, err
		}
		_ = w.WriteField("reply_markup", string(b))
	}
	fw, err := w.CreateFormFile(field, filename)
	if err != nil {
		return nil, err
	}
	if _, err := fw.Write(data); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.methodURL(method), &buf)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	var m Message
	return &m, c.do(req, method, &m)
}

// GetFile возвращает путь к файлу на серверах Telegram.
func (c *Client) GetFile(ctx context.Context, fileID string) (*File, error) {
	var f File
	return &f, c.call(ctx, "getFile", map[string]any{"file_id": fileID}, &f)
}

// DownloadFile скачивает файл по file_path из GetFile.
func (c *Client) DownloadFile(ctx context.Context, filePath string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/file/bot"+c.token+"/"+filePath, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.report("downloadFile", 0)
		return nil, errors.New("telegram downloadFile: request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		c.report("downloadFile", resp.StatusCode)
		return nil, &Error{Method: "downloadFile", Code: resp.StatusCode, Description: resp.Status}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxDownloadBytes+1))
	if err != nil {
		return nil, fmt.Errorf("telegram downloadFile: %w", err)
	}
	if len(data) > MaxDownloadBytes {
		return nil, errors.New("telegram downloadFile: file too large")
	}
	return data, nil
}
