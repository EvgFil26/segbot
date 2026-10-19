package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setCommon(t *testing.T) {
	t.Helper()
	t.Setenv("POSTGRES_DSN", "postgres://x")
	t.Setenv("REDIS_ADDR", "localhost:6379")
	t.Setenv("S3_ENDPOINT", "localhost:9000")
	t.Setenv("S3_ACCESS_KEY", "a")
	t.Setenv("S3_SECRET_KEY", "b")
}

func TestLoadBotDefaults(t *testing.T) {
	setCommon(t)
	t.Setenv("TELEGRAM_BOT_TOKEN", "tok")
	t.Setenv("TELEGRAM_ADMIN_IDS", "1,2")

	c, err := LoadBot()
	require.NoError(t, err)
	assert.Equal(t, 10, c.FreeDailyQuota)
	assert.Equal(t, "segbot", c.S3Bucket)
	assert.Equal(t, []int64{1, 2}, c.TelegramAdminIDs)
}

func TestLoadBotMissingToken(t *testing.T) {
	setCommon(t)
	t.Setenv("TELEGRAM_BOT_TOKEN", "")

	_, err := LoadBot()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "TELEGRAM_BOT_TOKEN")
}

func TestLoadDispatcherLLMRequiresURL(t *testing.T) {
	setCommon(t)
	t.Setenv("WORKER_GRPC_ADDR", "worker:50051")
	t.Setenv("PROMPT_PARSER", "llm")

	_, err := LoadDispatcher()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "LLM_BASE_URL")
}

func TestLoadDispatcherStatic(t *testing.T) {
	setCommon(t)
	t.Setenv("WORKER_GRPC_ADDR", "worker:50051")
	t.Setenv("PROMPT_PARSER", "static")

	c, err := LoadDispatcher()
	require.NoError(t, err)
	assert.Equal(t, 1, c.WorkerMaxInflight)
	assert.InDelta(t, 0.5, c.ScoreThreshold, 1e-6)
}

func TestValidateRejectsBadValues(t *testing.T) {
	setCommon(t)
	t.Setenv("WORKER_GRPC_ADDR", "worker:50051")
	t.Setenv("PROMPT_PARSER", "static")
	t.Setenv("LOG_LEVEL", "loud")
	t.Setenv("MAX_CONCEPTS", "9")

	_, err := LoadDispatcher()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "LOG_LEVEL")
	assert.Contains(t, err.Error(), "MAX_CONCEPTS")
}
