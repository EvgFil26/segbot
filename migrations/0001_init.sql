-- +goose Up
CREATE TABLE users (
    id             BIGINT PRIMARY KEY,              -- Telegram user id
    username       TEXT,
    first_name     TEXT,
    language_code  TEXT,
    mode           TEXT NOT NULL DEFAULT 'general' CHECK (mode IN ('general', 'product')),
    credits        INT  NOT NULL DEFAULT 0 CHECK (credits >= 0),
    is_blocked     BOOLEAN NOT NULL DEFAULT false,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE jobs (
    id                 UUID PRIMARY KEY,
    user_id            BIGINT NOT NULL REFERENCES users(id),
    chat_id            BIGINT NOT NULL,
    status             TEXT NOT NULL CHECK (status IN ('queued', 'parsing', 'running', 'done', 'failed')),
    mode               TEXT NOT NULL CHECK (mode IN ('general', 'product')),
    prompt_raw         TEXT NOT NULL,
    concepts           JSONB,          -- [{"text_en": "...", "label_ru": "..."}]
    input_keys         TEXT[] NOT NULL,
    result             JSONB,          -- SegmentResponse через protojson
    charged_from       TEXT CHECK (charged_from IN ('free', 'credits')),
    error_code         TEXT,
    error_message      TEXT,
    attempts           INT NOT NULL DEFAULT 0,
    status_message_id  BIGINT,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    started_at         TIMESTAMPTZ,
    finished_at        TIMESTAMPTZ,
    notified_at        TIMESTAMPTZ     -- когда результат доставлен пользователю
);

CREATE INDEX jobs_user_created_idx ON jobs (user_id, created_at DESC);
CREATE INDEX jobs_status_created_idx ON jobs (status, created_at);

-- +goose Down
DROP TABLE jobs;
DROP TABLE users;
