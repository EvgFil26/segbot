// Package config загружает конфигурацию сервисов из переменных окружения.
package config

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/caarlos0/env/v11"
)

// Common — параметры, общие для bot и dispatcher.
type Common struct {
	LogLevel    string `env:"LOG_LEVEL" envDefault:"info"`
	MetricsAddr string `env:"METRICS_ADDR" envDefault:":9100"`

	PostgresDSN string `env:"POSTGRES_DSN,required,notEmpty"`
	RedisAddr   string `env:"REDIS_ADDR,required,notEmpty"`

	S3Endpoint      string `env:"S3_ENDPOINT,required,notEmpty"`
	S3AccessKey     string `env:"S3_ACCESS_KEY,required,notEmpty"`
	S3SecretKey     string `env:"S3_SECRET_KEY,required,notEmpty"`
	S3Bucket        string `env:"S3_BUCKET" envDefault:"segbot"`
	S3UseSSL        bool   `env:"S3_USE_SSL" envDefault:"false"`
	S3RetentionDays int    `env:"S3_RETENTION_DAYS" envDefault:"7"`

	JobTimeout     time.Duration `env:"JOB_TIMEOUT" envDefault:"90s"`
	JobMaxAttempts int           `env:"JOB_MAX_ATTEMPTS" envDefault:"3"`
	MaxConcepts    int           `env:"MAX_CONCEPTS" envDefault:"5"`
}

// Bot — параметры Telegram-сервиса.
type Bot struct {
	Common

	TelegramToken      string        `env:"TELEGRAM_BOT_TOKEN,required,notEmpty"`
	TelegramAdminIDs   []int64       `env:"TELEGRAM_ADMIN_IDS" envSeparator:","`
	TelegramAPIURL     string        `env:"TELEGRAM_API_URL" envDefault:"https://api.telegram.org"`
	FreeDailyQuota     int           `env:"FREE_DAILY_QUOTA" envDefault:"10"`
	ChargeEmptyResults bool          `env:"CHARGE_EMPTY_RESULTS" envDefault:"false"`
	PromptMaxLen       int           `env:"PROMPT_MAX_LEN" envDefault:"200"`
	DialogTTL          time.Duration `env:"DIALOG_TTL" envDefault:"10m"`
}

// Dispatcher — параметры обработчика очереди.
type Dispatcher struct {
	Common

	WorkerGRPCAddr    string `env:"WORKER_GRPC_ADDR,required,notEmpty"`
	WorkerMaxInflight int    `env:"WORKER_MAX_INFLIGHT" envDefault:"1"`

	PromptParser string        `env:"PROMPT_PARSER" envDefault:"llm"`
	LLMBaseURL   string        `env:"LLM_BASE_URL"`
	LLMAPIKey    string        `env:"LLM_API_KEY"`
	LLMModel     string        `env:"LLM_MODEL"`
	LLMTimeout   time.Duration `env:"LLM_TIMEOUT" envDefault:"15s"`

	ScoreThreshold float32 `env:"SCORE_THRESHOLD" envDefault:"0.5"`
	MaskThreshold  float32 `env:"MASK_THRESHOLD" envDefault:"0.5"`
}

// LoadBot читает и проверяет конфигурацию bot.
func LoadBot() (Bot, error) {
	var c Bot
	if err := env.Parse(&c); err != nil {
		return c, fmt.Errorf("parse env: %w", err)
	}
	return c, c.Validate()
}

// LoadDispatcher читает и проверяет конфигурацию dispatcher.
func LoadDispatcher() (Dispatcher, error) {
	var c Dispatcher
	if err := env.Parse(&c); err != nil {
		return c, fmt.Errorf("parse env: %w", err)
	}
	return c, c.Validate()
}

// Validate проверяет значения, которые env-теги проверить не могут.
func (c Common) Validate() error {
	var errs []error
	switch strings.ToLower(c.LogLevel) {
	case "debug", "info", "warn", "error":
	default:
		errs = append(errs, fmt.Errorf("LOG_LEVEL: unknown level %q", c.LogLevel))
	}
	if c.S3RetentionDays < 1 {
		errs = append(errs, errors.New("S3_RETENTION_DAYS must be >= 1"))
	}
	if c.JobTimeout <= 0 {
		errs = append(errs, errors.New("JOB_TIMEOUT must be > 0"))
	}
	if c.JobMaxAttempts < 1 {
		errs = append(errs, errors.New("JOB_MAX_ATTEMPTS must be >= 1"))
	}
	if c.MaxConcepts < 1 || c.MaxConcepts > 5 {
		errs = append(errs, errors.New("MAX_CONCEPTS must be in 1..5"))
	}
	return errors.Join(errs...)
}

// Validate проверяет конфигурацию bot.
func (c Bot) Validate() error {
	errs := []error{c.Common.Validate()}
	if c.FreeDailyQuota < 0 {
		errs = append(errs, errors.New("FREE_DAILY_QUOTA must be >= 0"))
	}
	if c.PromptMaxLen < 1 {
		errs = append(errs, errors.New("PROMPT_MAX_LEN must be >= 1"))
	}
	if c.DialogTTL <= 0 {
		errs = append(errs, errors.New("DIALOG_TTL must be > 0"))
	}
	return errors.Join(errs...)
}

// Validate проверяет конфигурацию dispatcher.
func (c Dispatcher) Validate() error {
	errs := []error{c.Common.Validate()}
	if c.WorkerMaxInflight < 1 {
		errs = append(errs, errors.New("WORKER_MAX_INFLIGHT must be >= 1"))
	}
	switch c.PromptParser {
	case "static":
	case "llm":
		if c.LLMBaseURL == "" || c.LLMModel == "" {
			errs = append(errs, errors.New("PROMPT_PARSER=llm requires LLM_BASE_URL and LLM_MODEL"))
		}
	default:
		errs = append(errs, fmt.Errorf("PROMPT_PARSER: unknown parser %q (llm|static)", c.PromptParser))
	}
	for name, v := range map[string]float32{"SCORE_THRESHOLD": c.ScoreThreshold, "MASK_THRESHOLD": c.MaskThreshold} {
		if v <= 0 || v >= 1 {
			errs = append(errs, fmt.Errorf("%s must be in (0, 1)", name))
		}
	}
	return errors.Join(errs...)
}
