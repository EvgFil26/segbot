// Package domain содержит типы предметной области, общие для всех сервисов.
package domain

import (
	"errors"
	"time"

	"github.com/google/uuid"
)

// JobStatus — статус задачи. Меняется только вперёд:
// queued → parsing → running → done; в failed — из любого.
type JobStatus string

// Статусы задачи.
const (
	JobQueued  JobStatus = "queued"
	JobParsing JobStatus = "parsing"
	JobRunning JobStatus = "running"
	JobDone    JobStatus = "done"
	JobFailed  JobStatus = "failed"
)

// IsFinal сообщает, что статус конечный.
func (s JobStatus) IsFinal() bool { return s == JobDone || s == JobFailed }

// CanTransition проверяет допустимость перехода статуса.
func (s JobStatus) CanTransition(to JobStatus) bool {
	if s.IsFinal() {
		return false
	}
	if to == JobFailed {
		return true
	}
	switch s {
	case JobQueued:
		return to == JobParsing
	case JobParsing:
		return to == JobRunning
	case JobRunning:
		return to == JobDone
	}
	return false
}

// Mode — режим обработки.
type Mode string

// Режимы обработки: обычный и «Товар».
const (
	ModeGeneral Mode = "general"
	ModeProduct Mode = "product"
)

// ChargeSource — откуда списана единица квоты.
type ChargeSource string

// Источники списания: бесплатная квота и купленные кредиты.
const (
	ChargeFree    ChargeSource = "free"
	ChargeCredits ChargeSource = "credits"
)

// Concept — один объект для поиска SAM3.
type Concept struct {
	TextEN  string `json:"text_en"`
	LabelRU string `json:"label_ru"`
}

// ErrorCode — машинный код ошибки задачи (колонка jobs.error_code).
type ErrorCode string

// Коды ошибок задачи.
const (
	ErrBadInput          ErrorCode = "bad_input"
	ErrFileMissing       ErrorCode = "file_missing"
	ErrGPUOOM            ErrorCode = "gpu_oom"
	ErrWorkerUnavailable ErrorCode = "worker_unavailable"
	ErrTimeout           ErrorCode = "timeout"
	ErrInternal          ErrorCode = "internal"
	ErrPromptUnparsed    ErrorCode = "prompt_unparsed"
)

// User — пользователь бота.
type User struct {
	ID           int64
	Username     string
	FirstName    string
	LanguageCode string
	Mode         Mode
	Credits      int
	IsBlocked    bool
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// Job — задача на сегментацию.
type Job struct {
	ID              uuid.UUID
	UserID          int64
	ChatID          int64
	Status          JobStatus
	Mode            Mode
	PromptRaw       string
	Concepts        []Concept
	InputKeys       []string
	Result          []byte // SegmentResponse в protojson
	ChargedFrom     ChargeSource
	ErrorCode       ErrorCode
	ErrorMessage    string
	Attempts        int
	StatusMessageID int64
	CreatedAt       time.Time
	StartedAt       *time.Time
	FinishedAt      *time.Time
	NotifiedAt      *time.Time
}

// Общие ошибки репозиториев.
var (
	ErrNotFound          = errors.New("not found")
	ErrStatusConflict    = errors.New("job status changed concurrently")
	ErrInvalidTransition = errors.New("invalid status transition")
)
