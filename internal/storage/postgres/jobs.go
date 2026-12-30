package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/EvgFil26/segbot/internal/domain"
)

// Repo — репозиторий пользователей и задач.
type Repo struct {
	db *pgxpool.Pool
}

// NewRepo создаёт репозиторий поверх пула.
func NewRepo(db *pgxpool.Pool) *Repo { return &Repo{db: db} }

// UpsertUser создаёт пользователя или обновляет его профиль из Telegram.
func (r *Repo) UpsertUser(ctx context.Context, u domain.User) error {
	_, err := r.db.Exec(ctx, `
		INSERT INTO users (id, username, first_name, language_code)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (id) DO UPDATE SET
			username = EXCLUDED.username,
			first_name = EXCLUDED.first_name,
			language_code = EXCLUDED.language_code,
			updated_at = now()`,
		u.ID, nullable(u.Username), nullable(u.FirstName), nullable(u.LanguageCode))
	if err != nil {
		return fmt.Errorf("upsert user %d: %w", u.ID, err)
	}
	return nil
}

// GetUser загружает пользователя.
func (r *Repo) GetUser(ctx context.Context, id int64) (*domain.User, error) {
	var (
		u                     domain.User
		username, first, lang *string
		mode                  string
	)
	err := r.db.QueryRow(ctx, `
		SELECT id, username, first_name, language_code, mode, credits, is_blocked, created_at, updated_at
		FROM users WHERE id = $1`, id).Scan(
		&u.ID, &username, &first, &lang, &mode, &u.Credits, &u.IsBlocked, &u.CreatedAt, &u.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get user %d: %w", id, err)
	}
	u.Mode = domain.Mode(mode)
	if username != nil {
		u.Username = *username
	}
	if first != nil {
		u.FirstName = *first
	}
	if lang != nil {
		u.LanguageCode = *lang
	}
	return &u, nil
}

// CreateJob вставляет задачу в статусе queued.
func (r *Repo) CreateJob(ctx context.Context, j domain.Job) error {
	_, err := r.db.Exec(ctx, `
		INSERT INTO jobs (id, user_id, chat_id, status, mode, prompt_raw, input_keys, charged_from, status_message_id)
		VALUES ($1, $2, $3, 'queued', $4, $5, $6, $7, $8)`,
		j.ID, j.UserID, j.ChatID, string(j.Mode), j.PromptRaw, j.InputKeys,
		nullable(string(j.ChargedFrom)), nullableInt(j.StatusMessageID))
	if err != nil {
		return fmt.Errorf("create job %s: %w", j.ID, err)
	}
	return nil
}

// GetJob загружает задачу по id.
func (r *Repo) GetJob(ctx context.Context, id uuid.UUID) (*domain.Job, error) {
	var (
		j                        domain.Job
		status, mode             string
		concepts, result         []byte
		charged, errCode, errMsg *string
		statusMsgID              *int64
	)
	err := r.db.QueryRow(ctx, `
		SELECT id, user_id, chat_id, status, mode, prompt_raw, concepts, input_keys, result,
		       charged_from, error_code, error_message, attempts, status_message_id,
		       created_at, started_at, finished_at, notified_at
		FROM jobs WHERE id = $1`, id).Scan(
		&j.ID, &j.UserID, &j.ChatID, &status, &mode, &j.PromptRaw, &concepts, &j.InputKeys, &result,
		&charged, &errCode, &errMsg, &j.Attempts, &statusMsgID,
		&j.CreatedAt, &j.StartedAt, &j.FinishedAt, &j.NotifiedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get job %s: %w", id, err)
	}
	j.Status, j.Mode, j.Result = domain.JobStatus(status), domain.Mode(mode), result
	if len(concepts) > 0 {
		if err := json.Unmarshal(concepts, &j.Concepts); err != nil {
			return nil, fmt.Errorf("decode concepts of job %s: %w", id, err)
		}
	}
	if charged != nil {
		j.ChargedFrom = domain.ChargeSource(*charged)
	}
	if errCode != nil {
		j.ErrorCode = domain.ErrorCode(*errCode)
	}
	if errMsg != nil {
		j.ErrorMessage = *errMsg
	}
	if statusMsgID != nil {
		j.StatusMessageID = *statusMsgID
	}
	return &j, nil
}

// StartParsing переводит задачу queued → parsing.
func (r *Repo) StartParsing(ctx context.Context, id uuid.UUID) error {
	return r.exec1(ctx, "start parsing", `
		UPDATE jobs SET status = 'parsing' WHERE id = $1 AND status = 'queued'`, id)
}

// StartRunning переводит задачу parsing → running, сохраняет концепты и started_at.
func (r *Repo) StartRunning(ctx context.Context, id uuid.UUID, concepts []domain.Concept) error {
	raw, err := json.Marshal(concepts)
	if err != nil {
		return fmt.Errorf("encode concepts: %w", err)
	}
	return r.exec1(ctx, "start running", `
		UPDATE jobs SET status = 'running', concepts = $2, started_at = now()
		WHERE id = $1 AND status = 'parsing'`, id, raw)
}

// IncAttempts увеличивает счётчик попыток задачи в статусе running и возвращает новое значение.
func (r *Repo) IncAttempts(ctx context.Context, id uuid.UUID) (int, error) {
	var n int
	err := r.db.QueryRow(ctx, `
		UPDATE jobs SET attempts = attempts + 1 WHERE id = $1 AND status = 'running'
		RETURNING attempts`, id).Scan(&n)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, domain.ErrStatusConflict
	}
	if err != nil {
		return 0, fmt.Errorf("inc attempts %s: %w", id, err)
	}
	return n, nil
}

// MarkDone переводит задачу running → done с результатом (SegmentResponse в protojson).
func (r *Repo) MarkDone(ctx context.Context, id uuid.UUID, result []byte) error {
	return r.exec1(ctx, "mark done", `
		UPDATE jobs SET status = 'done', result = $2, finished_at = now()
		WHERE id = $1 AND status = 'running'`, id, result)
}

// MarkFailed переводит незавершённую задачу в failed.
func (r *Repo) MarkFailed(ctx context.Context, id uuid.UUID, code domain.ErrorCode, msg string) error {
	return r.exec1(ctx, "mark failed", `
		UPDATE jobs SET status = 'failed', error_code = $2, error_message = $3, finished_at = now()
		WHERE id = $1 AND status IN ('queued', 'parsing', 'running')`, id, string(code), msg)
}

// MarkNotified отмечает, что результат доставлен. false — уже был отмечен раньше.
func (r *Repo) MarkNotified(ctx context.Context, id uuid.UUID) (bool, error) {
	tag, err := r.db.Exec(ctx, `
		UPDATE jobs SET notified_at = now() WHERE id = $1 AND notified_at IS NULL`, id)
	if err != nil {
		return false, fmt.Errorf("mark notified %s: %w", id, err)
	}
	return tag.RowsAffected() == 1, nil
}

// CountQueuedBefore — сколько задач в очереди создано раньше этой (для «перед тобой N»).
func (r *Repo) CountQueuedBefore(ctx context.Context, id uuid.UUID) (int, error) {
	var n int
	err := r.db.QueryRow(ctx, `
		SELECT count(*) FROM jobs
		WHERE status = 'queued' AND created_at < (SELECT created_at FROM jobs WHERE id = $1)`, id).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count queued before %s: %w", id, err)
	}
	return n, nil
}

func (r *Repo) exec1(ctx context.Context, op, sql string, args ...any) error {
	tag, err := r.db.Exec(ctx, sql, args...)
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: %w", op, domain.ErrStatusConflict)
	}
	return nil
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func nullableInt(v int64) *int64 {
	if v == 0 {
		return nil
	}
	return &v
}
