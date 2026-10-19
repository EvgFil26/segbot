# SegBot — ТЗ Telegram-бота сегментации на SAM3

Oct 19, 2026 · @Evg

## Цель и рамки

SegBot — Telegram-бот: пользователь присылает фото и пишет текстом, что выделить, а SAM3 находит все такие объекты и возвращает картинку с масками, подсчёт по классам и вырезку в PNG. У проекта две цели: портфолио (Go-бэкенд + CV в продакшен-архитектуре) и проверка платного спроса у селлеров маркетплейсов.

| Этап | Что входит | Чего нет |
| --- | --- | --- |
| 1. Ядро | Фото + текст → маски, подсчёт, PNG-вырезка; бесплатная дневная квота; метрики и дашборд | Оплата, альбомы, видео |
| 2. Деньги | Режим «Товар», альбомы до 10 фото, оплата Telegram Stars, баланс, возвраты, админ-статистика | Видео |
| 3. Бэклог | Видео, экспорт разметки YOLO/COCO, GeoTIFF → GeoPackage, webhook-режим | — |

Сквозные принципы:

- Весь пайплайн запускается без GPU: у воркера есть fake-режим, который рисует синтетические маски. Этапы 1–3 разрабатываются на ноутбуке.
- Go отвечает за всё, кроме инференса. Python-воркер — тонкий сервер инференса без бизнес-логики, очередей и Telegram.
- Рабочее название SegBot, монорепозиторий `github.com/EvgFil26/segbot`, один Go-модуль в корне.
- Тексты для пользователя — на русском, промпты для SAM3 — на английском (переводит LLM-слой).

## Архитектура

С Telegram разговаривает только bot, GPU трогает только worker; связывают их очередь в Redis, общие ключи в MinIO и таблица `jobs` в PostgreSQL.

```
            Telegram (пользователь)                         LLM API (RU → EN концепты)
                    │ Bot API                                        │
          ┌─────────▼─────────┐     segbot:jobs →     ┌──────────────▼───────┐
          │     bot · Go      │ ───────────────────▶  │   dispatcher · Go    │
          │ приём, диалог,    │       Redis           │ очередь, ретраи,     │
          │ квоты, notifier   │ ◀───────────────────  │ статусы              │
          └───┬──────────┬────┘   ← segbot:events     └──────┬────────┬──────┘
              │ SQL      │ файлы              SQL            │        │ gRPC Segment
              ▼          ▼                    ▼              │        ▼
         PostgreSQL     MinIO ◀───────────────────────────── │ ── worker · Python, GPU
         users, jobs    inputs/, outputs/   читает фото,     │    SAM3: маски, подсчёт,
                                            пишет результаты      оверлей, PNG, карточка
```

Задача проходит по кругу: bot ставит её в `segbot:jobs`, dispatcher доводит до результата, а событие из `segbot:events` возвращает её в bot.

1. Пользователь шлёт фото с подписью. bot проверяет квоту и активную задачу, кладёт фото в MinIO, создаёт строку в `jobs` и пишет `job_id` в `segbot:jobs`.
2. dispatcher забирает задачу, через LLM превращает подпись в английские концепты и публикует событие `running`.
3. dispatcher вызывает воркер по gRPC. Воркер читает фото из MinIO, запускает SAM3, рисует оверлей и вырезку, кладёт их в MinIO и возвращает ключи с подсчётами.
4. dispatcher сохраняет результат в `jobs` и публикует `done` или `failed` в `segbot:events`.
5. notifier внутри bot читает событие, скачивает картинки из MinIO и отправляет пользователю.

## Структура репозитория и стек

Монорепозиторий: один Go-модуль в корне (два бинарника), Python-воркер в отдельной папке, общий контракт в `api/proto`. Сгенерированный код коммитится, чтобы агенту не требовался `buf` для сборки.

```
segbot/
├── AGENTS.md                  # правила для ИИ-агентов (последний раздел ТЗ)
├── README.md
├── Makefile                   # up, down, migrate, gen, lint, test, run-bot, run-dispatcher
├── go.mod                     # module github.com/EvgFil26/segbot
├── .env.example
├── buf.yaml, buf.gen.yaml
├── api/proto/segmentation/v1/segmentation.proto
├── gen/go/segmentation/v1/    # код из buf generate (коммитится)
├── cmd/
│   ├── bot/main.go            # Telegram-сервис
│   └── dispatcher/main.go     # обработчик очереди задач
├── internal/
│   ├── config/                # загрузка env, валидация
│   ├── domain/                # Job, User, Concept, статусы, ошибки
│   ├── storage/
│   │   ├── postgres/          # репозитории на pgx, транзакции
│   │   ├── redisx/            # стримы, диалоги, квоты, локи
│   │   └── s3/                # MinIO: Put / Get / Exists
│   ├── telegram/
│   │   ├── handlers.go        # роутинг апдейтов
│   │   ├── keyboards.go
│   │   ├── texts.go           # ВСЕ тексты для пользователя
│   │   └── media.go           # скачивание и отправка файлов
│   ├── dialog/                # машина состояний диалога
│   ├── jobs/                  # создание задачи, квота, постановка в очередь
│   ├── notifier/              # segbot:results → отправка результата
│   ├── dispatcher/            # consumer group, ретраи, XAUTOCLAIM
│   ├── prompt/                # RU-текст → EN-концепты через LLM, кэш
│   ├── inference/             # gRPC-клиент к воркеру + интерфейс
│   ├── billing/               # этап 2: Stars, баланс, возвраты
│   └── observability/         # slog, Prometheus, /healthz
├── migrations/                # goose: 0001_init.sql, 0002_billing.sql
├── worker/                    # Python-сервис инференса
│   ├── pyproject.toml
│   ├── Dockerfile             # CUDA-образ
│   ├── Dockerfile.cpu         # для fake-режима и CPU
│   ├── segworker/
│   │   ├── main.py            # gRPC-сервер + /metrics
│   │   ├── config.py          # pydantic-settings
│   │   ├── server.py          # SegmentationService
│   │   ├── model.py           # загрузка SAM3 один раз, инференс
│   │   ├── fake.py            # синтетические маски без GPU
│   │   ├── render.py          # оверлей, вырезка, карточка товара
│   │   ├── storage.py         # MinIO
│   │   └── gen/               # Python-код из proto
│   └── tests/
├── deploy/
│   ├── docker-compose.yml     # вся система, worker в fake/CPU
│   ├── docker-compose.gpu.yml # override: worker на GPU
│   ├── prometheus/prometheus.yml
│   └── grafana/               # provisioning + dashboard JSON
├── testdata/images/           # 10–20 фото + expected.json с подсчётами
└── docs/
    ├── SPEC.md                # это ТЗ, выгруженное в Markdown
    └── adr/                   # короткие записи архитектурных решений
```

| Слой | Выбор | Комментарий |
| --- | --- | --- |
| Go | Последняя стабильная версия | Один модуль, `log/slog` для логов |
| Telegram | `github.com/mymmrac/telego` | Типы и методы один-к-одному с Bot API, есть Stars; long polling на этапах 1–2 |
| БД | PostgreSQL 16, `jackc/pgx/v5`, `pressly/goose` | Миграции SQL-файлами, без ORM |
| Очередь и состояние | Redis 7, `redis/go-redis/v9` | Streams с consumer groups, TTL-ключи |
| Файлы | MinIO, `minio/minio-go/v7` | Один бакет, lifecycle-удаление через 7 дней |
| RPC | `google.golang.org/grpc`, `buf`, `grpc.health.v1` | Контракт в `api/proto` |
| Конфиг | `caarlos0/env/v11` | Только переменные окружения |
| Метрики | `prometheus/client_golang` | `/metrics` на каждом сервисе |
| Тесты Go | `stretchr/testify`, `testcontainers-go` | Интеграционные тесты с Postgres и Redis |
| Линтеры | `golangci-lint`, `buf lint`, `ruff` | Обязательны в CI |
| Python | 3.12, `uv`, `grpcio`, `grpcio-health-checking` | Тонкий сервер, без бизнес-логики |
| ML | `torch` (CUDA 12.x), `transformers` 5.x (`Sam3Model`, `Sam3Processor`) | Модель `facebook/sam3` закрыта на HF: нужно принять условия и задать `HF_TOKEN` |
| Картинки | `pillow`, `numpy`, `opencv-python-headless` | OpenCV только для контуров |
| Python-прочее | `boto3`, `prometheus-client`, `pydantic-settings`, `pytest` | — |

## Сценарии бота

Основной сценарий: фото с подписью → одно статусное сообщение, которое редактируется → результат с кнопками. Всё, что бот пишет пользователю, лежит в `internal/telegram/texts.go`: на «ты», коротко.

### Команды

| Команда | Этап | Что делает |
| --- | --- | --- |
| `/start` | 1 | Приветствие, как пользоваться, сколько бесплатных фото осталось сегодня |
| `/help` | 1 | Примеры хороших запросов, лимиты |
| `/cancel` | 1 | Сбросить диалог (например, забытое фото без подписи) |
| `/mode` | 2 | Переключить режим: «Обычный» / «Товар» (инлайн-кнопки) |
| `/balance` | 2 | Бесплатный остаток на сегодня и купленные кредиты |
| `/buy` | 2 | Пакеты кредитов за Telegram Stars |
| `/paysupport` | 2 | Поддержка по оплатам и возвратам |
| `/terms` | 2 | Условия использования |
| `/stats` | 2 | Только для `TELEGRAM_ADMIN_IDS`: задачи, ошибки, выручка за сутки и неделю |

Текст `/start`: «Пришли фото и подпиши, что на нём выделить: «машины», «люди и собаки», «красная кружка». Я найду все такие объекты, посчитаю их и верну картинку с масками. Бесплатно — N фото в день.»

### Что принимается на вход

- Сжатое фото: берётся самый большой `PhotoSize`.
- Документ с MIME `image/jpeg`, `image/png`, `image/webp` — без сжатия.
- Видео, стикеры, голосовые, прочие файлы → «Пока умею работать только с фото».
- Файл больше 20 МБ (лимит `getFile` в Bot API) → «Файл слишком большой, пришли до 20 МБ».

### Машина состояний диалога

Состояние хранится в Redis-ключе `segbot:dialog:{user_id}` с TTL 10 минут. Состояний два: `idle` и `awaiting_prompt`.

| Состояние | Событие | Действие | Новое состояние |
| --- | --- | --- | --- |
| `idle` | Фото с подписью | Создать задачу, подпись = запрос | `idle` |
| `idle` | Фото без подписи | Загрузить фото в MinIO, сохранить ключ, спросить «Что выделить?» | `awaiting_prompt` |
| `idle` | Текст | «Сначала пришли фото» | `idle` |
| `awaiting_prompt` | Текст | Создать задачу по сохранённому фото | `idle` |
| `awaiting_prompt` | Фото без подписи | Заменить сохранённое фото, снова спросить | `awaiting_prompt` |
| `awaiting_prompt` | Фото с подписью | Создать задачу по новому фото | `idle` |
| `awaiting_prompt` | Истёк TTL | Ничего не отправлять | `idle` |
| Любое | `/cancel` | Удалить состояние, «Отменено» | `idle` |
| Любое | Кнопка «Другой запрос» | Взять `input_keys` из задачи, спросить «Что выделить?» | `awaiting_prompt` |

### Проверки перед созданием задачи (строго по порядку)

1. Пользователь не заблокирован (`users.is_blocked`).
2. Нет активной задачи: `SET segbot:active:{user_id} NX EX <JOB_TIMEOUT × JOB_MAX_ATTEMPTS + 60>`. Ключ уже есть → «Подожди, ещё обрабатываю прошлое фото».
3. Длина запроса 1–200 символов.
4. Квота: использовано сегодня < `FREE_DAILY_QUOTA`. На этапе 2 иначе списывается кредит; нет ни того ни другого → сообщение с кнопкой `/buy`.
5. Скачать файл, положить в MinIO, вставить задачу в БД, `XADD` в очередь, отправить статусное сообщение.

Если падает шаг 5, ключ `segbot:active` и списанная квота откатываются, пользователь получает «Что-то пошло не так, попробуй ещё раз».

### Статусное сообщение и результат

Одно сообщение проходит три вида: «В очереди, перед тобой N» → «Обрабатываю…» → удаляется, когда приходит результат (при ошибке редактируется в текст ошибки). N = число задач со статусом `queued`, созданных раньше этой.

Результат — фото-оверлей (JPEG) с подписью и двумя инлайн-кнопками:

```
Нашёл 6 объектов:
• машины (red car) — 4
• люди (person) — 2
```

| Кнопка | callback\_data | Действие |
| --- | --- | --- |
| Вырезать в PNG | `cut:{job_id}` | Отправить `cutout.png` документом (чтобы сохранилась прозрачность); пустой `cutout_key` → всплывашка «Нечего вырезать» |
| Другой запрос | `retry:{job_id}` | Перейти в `awaiting_prompt` с тем же фото, без повторной загрузки |

Обработчик колбэка обязан проверить, что задача принадлежит нажавшему пользователю.

- **Ничего не найдено:** «Ничего не нашёл по запросу «…» (понял как: red car). Попробуй проще: одно-два слова, например «кошка» или «белая машина».» Квота не списывается (`CHARGE_EMPTY_RESULTS=false`).
- **Ошибка обработки:** «Не получилось обработать фото. Квота не списана, попробуй ещё раз.» Код ошибки — только в логах.

### Лимиты

| Параметр | Значение по умолчанию | Переменная |
| --- | --- | --- |
| Размер файла | до 20 МБ | — (лимит Bot API) |
| Форматы | JPEG, PNG, WebP | — |
| Длина запроса | 200 символов | `PROMPT_MAX_LEN` |
| Концептов в запросе | 5 | `MAX_CONCEPTS` |
| Бесплатных фото в день | 10, сутки по Москве | `FREE_DAILY_QUOTA` |
| Активных задач на пользователя | 1 | — |
| Ожидание подписи к фото | 10 мин | `DIALOG_TTL` |
| Таймаут одной попытки | 90 с | `JOB_TIMEOUT` |
| Попыток на задачу | 3 | `JOB_MAX_ATTEMPTS` |

## Контракты

Эти контракты фиксируются на этапе 1 и дальше меняются только добавлением полей и новыми миграциями. Агент не переименовывает и не удаляет существующие поля, ключи и колонки.

### gRPC: `api/proto/segmentation/v1/segmentation.proto`

```proto
syntax = "proto3";

package segmentation.v1;

option go_package = "github.com/EvgFil26/segbot/gen/go/segmentation/v1;segmentationv1";

// Сервис инференса. Здоровье — стандартный grpc.health.v1.Health.
service SegmentationService {
  // Сегментирует 1..10 изображений одним набором концептов.
  rpc Segment(SegmentRequest) returns (SegmentResponse);
}

enum Mode {
  MODE_UNSPECIFIED = 0;
  MODE_GENERAL = 1;  // оверлей + вырезка
  MODE_PRODUCT = 2;  // + карточка товара (этап 2)
}

message Concept {
  string text_en = 1;   // фраза для SAM3: "red car"
  string label_ru = 2;  // для пользователя: "красные машины"
}

message ProductOptions {
  int32 canvas_width = 1;   // по умолчанию 900
  int32 canvas_height = 2;  // по умолчанию 1200
  float padding = 3;        // доля стороны холста, по умолчанию 0.08
}

message SegmentRequest {
  string job_id = 1;
  repeated string input_keys = 2;  // ключи в бакете S3_BUCKET
  repeated Concept concepts = 3;   // 1..5
  Mode mode = 4;
  float score_threshold = 5;       // 0 → дефолт воркера 0.5
  float mask_threshold = 6;        // 0 → дефолт воркера 0.5
  ProductOptions product = 7;      // только для MODE_PRODUCT
}

message ConceptResult {
  string text_en = 1;
  string label_ru = 2;
  int32 count = 3;
  repeated float scores = 4;
}

message ImageResult {
  string input_key = 1;
  repeated ConceptResult concepts = 2;  // в порядке запроса
  string overlay_key = 3;  // outputs/{job_id}/{i}/overlay.jpg, есть всегда
  string cutout_key = 4;   // outputs/{job_id}/{i}/cutout.png, пусто при 0 объектов
  string product_key = 5;  // outputs/{job_id}/{i}/product.jpg, только MODE_PRODUCT
  int32 width = 6;
  int32 height = 7;
}

message SegmentResponse {
  repeated ImageResult images = 1;  // в порядке input_keys
  int64 inference_ms = 2;
  string model_id = 3;              // "facebook/sam3" или "fake"
}
```

Коды ошибок воркера и реакция dispatcher:

| gRPC-код | Когда | Реакция dispatcher | `error_code` в БД |
| --- | --- | --- | --- |
| `INVALID_ARGUMENT` | Нет концептов, больше 5, битая картинка | Сразу `failed` | `bad_input` |
| `NOT_FOUND` | Нет файла в S3 | Сразу `failed` | `file_missing` |
| `RESOURCE_EXHAUSTED` | CUDA OOM после очистки кэша | Повтор | `gpu_oom` |
| `UNAVAILABLE`, `DEADLINE_EXCEEDED` | Воркер недоступен или не уложился | Повтор с backoff | `worker_unavailable`, `timeout` |
| `INTERNAL` | Всё остальное | Повтор | `internal` |

Ошибка разбора запроса LLM даёт `prompt_unparsed` и сразу `failed`.

### Redis

| Ключ | Тип | TTL / размер | Назначение |
| --- | --- | --- | --- |
| `segbot:jobs` | Stream, группа `dispatchers` | `MAXLEN ~ 10000` | Очередь задач, поле `job_id` |
| `segbot:events` | Stream, группа `notifiers` | `MAXLEN ~ 10000` | События: `job_id`, `type` = `running` / `done` / `failed` |
| `segbot:dialog:{user_id}` | Hash: `state`, `input_keys` (JSON), `created_at` | 10 мин | Диалог |
| `segbot:active:{user_id}` | String = `job_id` | См. проверки | Одна активная задача на пользователя |
| `segbot:quota:{user_id}:{YYYY-MM-DD}` | Int | 48 ч | Бесплатная квота, дата по Europe/Moscow |
| `segbot:prompt:{sha1}` | String, JSON концептов | 30 дней | Кэш LLM по `sha1(lower(trim(prompt)))` |
| `segbot:album:{media_group_id}` | List | 1 мин | Сбор альбома (этап 2) |

### MinIO

- Один приватный бакет `S3_BUCKET` (по умолчанию `segbot`), наружу не публикуется.
- Входные файлы: `inputs/{YYYY-MM-DD}/{uuid}.{jpg|png|webp}`. Ключ не привязан к задаче, потому что фото загружается ещё в `awaiting_prompt` и переиспользуется кнопкой «Другой запрос».
- Результаты: `outputs/{job_id}/{i}/overlay.jpg`, `cutout.png`, `product.jpg`, где `i` — индекс входного файла.
- Lifecycle-правило удаляет оба префикса через `S3_RETENTION_DAYS` (7 дней). Нажатие кнопки по удалённому файлу → «Фото уже удалено, пришли его заново».

### Схема БД: `migrations/0001_init.sql`

```sql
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
```

Статусы задачи меняются только вперёд: `queued → parsing → running → done`, в `failed` можно перейти из любого. Повторная попытка оставляет `running` и увеличивает `attempts`. Каждое обновление статуса — `UPDATE ... WHERE id = $1 AND status = <ожидаемый>`, чтобы два обработчика не перезаписали друг друга.

## Сервисы подробно

Доставка «как минимум один раз» с дедупликацией: dispatcher может обработать сообщение повторно после сбоя, а `jobs.notified_at` не даёт отправить результат пользователю дважды.

### Dispatcher (`cmd/dispatcher`, `internal/dispatcher`)

- Читает `XREADGROUP GROUP dispatchers <hostname> COUNT 1 BLOCK 5000 STREAMS segbot:jobs >`.
- Параллельно обрабатывает не больше `WORKER_MAX_INFLIGHT` задач (по умолчанию 1) — семафор на горутинах.
- Раз в 60 с делает `XAUTOCLAIM` сообщений, висящих больше 5 минут: так подбираются задачи упавшего экземпляра.
- При SIGTERM перестаёт читать и ждёт текущие задачи до 30 с.

Обработка одного сообщения:

1. Загрузить задачу. Если она уже `done` или `failed` — повторно опубликовать её финальное событие в `segbot:events` и сделать `XACK`.
2. `queued → parsing`. Вызвать `prompt.Parser`, сохранить `concepts`. Ошибка → `failed`, `prompt_unparsed`.
3. `parsing → running`, записать `started_at`, опубликовать событие `running`.
4. Вызвать `Segment` с таймаутом `JOB_TIMEOUT`. Ошибка с повтором (см. таблицу кодов) → `attempts++`, пауза 2 с, затем 8 с (с джиттером ±20%), максимум `JOB_MAX_ATTEMPTS` попыток, потом `failed`.
5. Успех → `result` (protojson), `done`, `finished_at`, событие `done`.
6. `XACK` только после записи в БД и публикации события.

### Разбор запроса (`internal/prompt`)

```go
type Parser interface {
    Parse(ctx context.Context, raw string) ([]domain.Concept, error)
}
```

- `LLMParser` — HTTP-клиент к любому OpenAI-совместимому API (`POST {LLM_BASE_URL}/chat/completions`, `LLM_MODEL`, `temperature: 0`, таймаут `LLM_TIMEOUT` = 15 с). Провайдер задаётся конфигом, в коде не зашит.
- `CachedParser` — декоратор с кэшем в Redis на 30 дней.
- `StaticParser` — для тестов и fake-режима: делит строку по запятым.
- Короткий путь без LLM: если запрос состоит только из латиницы, цифр, пробелов, запятых и дефисов, он делится по `,` и `and` и сразу становится концептами.

Системный промпт (константа в коде, менять только осознанно):

```
Ты переводишь запрос пользователя в список концептов для модели сегментации SAM3.
Правила:
- Верни только JSON: {"concepts":[{"text_en":"...","label_ru":"..."}]}
- text_en — короткая английская именная группа в единственном числе, 1–4 слова: "car", "red car", "person", "coffee mug".
- Сохраняй цвет, материал и другие признаки из запроса: "красные машины" → "red car".
- Не добавляй объекты, которых нет в запросе. Не пиши глаголы и предлоги.
- label_ru — как назвать группу пользователю: по-русски, коротко, как в запросе.
- Не больше 5 концептов. Если объектов в запросе нет — {"concepts":[]}.
```

Валидация ответа: JSON разбирается; концептов от 1 до `MAX_CONCEPTS`; `text_en` после приведения к нижнему регистру соответствует `^[a-z0-9 -]{1,40}$`; дубликаты по `text_en` удаляются. Невалидный ответ → одна повторная попытка, затем ошибка `prompt_unparsed`.

### Воркер (`worker/segworker`)

- При старте загружает модель один раз и прогревает её на картинке 64×64. Статус `grpc.health.v1` становится `SERVING` только после прогрева.
- `WORKER_FAKE=1`: `torch` не импортируется, маски — эллипсы, детерминированные по хэшу `job_id`, `model_id = "fake"`. Выходные файлы рисуются тем же `render.py`, что и в боевом режиме.
- gRPC-сервер на `ThreadPoolExecutor(max_workers=2)`, но инференс закрыт `threading.Lock`: на GPU всегда одна задача.
- Всё внутри `torch.inference_mode()`. При CUDA OOM: `torch.cuda.empty_cache()`, одна повторная попытка с картинкой, уменьшенной до 1024 px, затем `RESOURCE_EXHAUSTED`.

Алгоритм для одного изображения:

1. Скачать из S3, открыть PIL, применить `ImageOps.exif_transpose` (фото с телефона часто повёрнуты через EXIF), перевести в RGB. Ошибка → `INVALID_ARGUMENT`.
2. Если большая сторона больше `MAX_IMAGE_SIDE` (2048) — уменьшить (LANCZOS). Сама модель работает на 1008 px, это ограничение только для памяти и веса результата.
3. Посчитать признаки изображения один раз и прогнать по ним каждый концепт:

```python
img_inputs = processor(images=image, return_tensors="pt").to(model.device)
vision_embeds = model.get_vision_features(pixel_values=img_inputs.pixel_values)

for concept in concepts:
    text_inputs = processor(text=concept.text_en, return_tensors="pt").to(model.device)
    outputs = model(vision_embeds=vision_embeds, **text_inputs)
    res = processor.post_process_instance_segmentation(
        outputs,
        threshold=score_threshold,
        mask_threshold=mask_threshold,
        target_sizes=img_inputs.get("original_sizes").tolist(),
    )[0]
    # res["masks"]: бинарные маски HxW, res["boxes"]: xyxy в пикселях, res["scores"]
```

4. Отбросить маски площадью меньше `MIN_MASK_AREA` (доля кадра, по умолчанию 0.0005) — это шум.
5. Отрисовать результаты, загрузить в S3, вернуть ключи и подсчёты.

Модель: `Sam3Model.from_pretrained(SAM3_MODEL_ID, device_map="auto")` и `Sam3Processor.from_pretrained(SAM3_MODEL_ID)` из `transformers` 5.x. Переход на bf16 — только после сравнения подсчётов на `testdata/images`.

### Отрисовка (`worker/segworker/render.py`)

Чистые функции на numpy и PIL без обращения к модели и S3 — так их легко тестировать на синтетических масках.

| Функция | Выход | Правила |
| --- | --- | --- |
| `render_overlay(image, concept_masks)` | `overlay.jpg`, качество 90 | Свой цвет на концепт из палитры в 8 цветов; заливка с альфой 0.45; контур 2 px (`cv2.findContours`); номер объекта внутри концепта у левого верхнего угла бокса, белым текстом на плашке цвета концепта; шрифт DejaVu Sans лежит в репозитории, размер `max(14, H / 60)` |
| `render_cutout(image, all_masks)` | `cutout.png` или `None` | Объединение всех масок → альфа-канал RGBA; обрезка по рамке объединения + 2% поля; пустое объединение → `None` |
| `render_product(image, all_masks, opts)` | `product.jpg`, качество 95, или `None` | Этап 2: вырезка вписывается в холст `canvas_width × canvas_height` за вычетом `padding`, центруется на белом фоне |

### Notifier (`internal/notifier`, процесс бота)

Читает `segbot:events` группой `notifiers`. Для каждого события загружает задачу; если `notified_at` уже стоит — только `XACK`.

| Событие | Действие |
| --- | --- |
| `running` | Отредактировать статусное сообщение на «Обрабатываю…» |
| `done`, объектов больше 0 | Скачать оверлей из S3, `sendPhoto` с подписью и кнопками, удалить статусное сообщение |
| `done`, 0 объектов | Отредактировать статусное сообщение на текст «Ничего не нашёл…», вернуть квоту |
| `failed` | Отредактировать статусное сообщение на текст ошибки, вернуть квоту или кредит |

После `done` и `failed`: удалить `segbot:active:{user_id}`, записать `notified_at`, сделать `XACK`. Возврат бесплатной квоты — `DECR` счётчика. Ответ Telegram 429 → подождать `retry_after`; другая ошибка отправки → без `XACK`, сообщение подберёт `XAUTOCLAIM`.

## Этап 2: режим «Товар», альбомы, оплата

Этап 2 начинается только после проверки спроса на демо первого этапа. Архитектура не меняется: добавляются режим, сборка альбомов в боте, пакет `billing` и миграция `0002_billing.sql`.

### Режим «Товар»

- `/mode` показывает кнопки «Обычный» и «Товар», выбор пишется в `users.mode`.
- Подпись к фото обязательна и в этом режиме: она говорит, что вырезать («сумка», «только кроссовок»). Без подписи бот переходит в `awaiting_prompt` с подсказкой-примером.
- Воркер получает `MODE_PRODUCT` и `ProductOptions` из конфига: `PRODUCT_CANVAS=900x1200`, `PRODUCT_PADDING=0.08`.
- Пользователь получает два документа без сжатия: `product.jpg` (товар на белом фоне) и `cutout.png` (прозрачный фон). Если найдено несколько объектов (например, пара кроссовок), в карточку идёт их объединение, число объектов указано в подписи.
- Открытый вопрос: перед запуском сверить размер и пропорции холста с актуальными требованиями Wildberries и Ozon к фото товара.

### Альбомы

- Telegram присылает альбом отдельными сообщениями с общим `media_group_id`; подпись обычно есть только у одного из них.
- Бот складывает файлы в `segbot:album:{media_group_id}` (RPUSH) и запоминает подпись. Через 1.5 с после последнего файла альбом собирается в одну задачу с N `input_keys`. Таймер живёт в процессе бота: на этапе 2 бот запускается в одном экземпляре, это допустимо.
- Максимум 10 фото (лимит альбома в Telegram). Каждое фото стоит одну единицу квоты или кредит. Не хватает → «Нужно N, доступно M», задача не создаётся.
- Воркер обрабатывает фото по очереди. Текстовые признаки одного концепта можно посчитать один раз на всю задачу (`model.get_text_features`, затем `text_embeds` и `attention_mask` в `forward`) — оптимизация, а не требование.
- Результат уходит одним `sendMediaGroup`: оверлеи в обычном режиме, документы в режиме «Товар». Следом — текстовое сообщение с подсчётами по каждому фото.

### Оплата Telegram Stars

Цифровые товары в ботах продаются только за Stars (валюта `XTR`), поэтому платёжный провайдер не нужен.

- Пакеты задаются конфигом: `CREDIT_PACKS="10:50,50:200,200:650"` (кредиты:звёзды). Цифры — заглушки, финальные цены выбираются по итогам проверки спроса.
- `/buy` → кнопка на каждый пакет → `sendInvoice` с `currency: "XTR"`, одной позицией в `prices`, без `provider_token`, `payload = "pack:{credits}:{uuid}"`.
- `pre_checkout_query` → проверить `payload`, валюту и `total_amount` против пакета из конфига → `answerPreCheckoutQuery` в течение 10 с.
- `successful_payment` → одна транзакция: вставка в `payments` (уникальный `telegram_payment_charge_id` делает обработку идемпотентной), запись `purchase` в журнал, `users.credits += credits`. Ответ: «Начислено N кредитов».
- Порядок списания: сначала бесплатная квота, потом кредиты; источник пишется в `jobs.charged_from`. Пустой результат или `failed` → запись `refund_job` с +1.
- Возврат платежа: админская команда `/refund {charge_id}` → `refundStarPayment` → `payments.status = 'refunded'`, запись `refund_payment` с минусом. Если пользователь уже потратил часть кредитов, бот отвечает админу, что автоматический возврат невозможен, и решение принимается вручную.
- `/paysupport` и `/terms` объясняют, как связаться с админом по оплате и на каких условиях делается возврат.
- Оплату тестировать в тестовом окружении Telegram, а не на реальных звёздах.

### Миграция `migrations/0002_billing.sql`

```sql
-- +goose Up
CREATE TABLE payments (
    id                          BIGSERIAL PRIMARY KEY,
    user_id                     BIGINT NOT NULL REFERENCES users(id),
    telegram_payment_charge_id  TEXT NOT NULL UNIQUE,
    payload                     TEXT NOT NULL,
    amount_stars                INT  NOT NULL CHECK (amount_stars > 0),
    credits                     INT  NOT NULL CHECK (credits > 0),
    status                      TEXT NOT NULL CHECK (status IN ('paid', 'refunded')),
    created_at                  TIMESTAMPTZ NOT NULL DEFAULT now(),
    refunded_at                 TIMESTAMPTZ
);

CREATE TABLE credit_ledger (
    id          BIGSERIAL PRIMARY KEY,
    user_id     BIGINT NOT NULL REFERENCES users(id),
    delta       INT    NOT NULL,
    reason      TEXT   NOT NULL CHECK (reason IN ('purchase', 'job', 'refund_job', 'refund_payment', 'admin')),
    job_id      UUID   REFERENCES jobs(id),
    payment_id  BIGINT REFERENCES payments(id),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX credit_ledger_user_idx ON credit_ledger (user_id, created_at DESC);

-- +goose Down
DROP TABLE credit_ledger;
DROP TABLE payments;
```

Инвариант: `users.credits` всегда равен сумме `credit_ledger.delta` пользователя. Любое изменение баланса — одна транзакция из `UPDATE users SET credits = credits + $2 WHERE id = $1 AND credits + $2 >= 0` и вставки в журнал; ноль обновлённых строк означает «недостаточно кредитов». Отдельный тест проверяет инвариант после серии покупок, списаний и возвратов.

### Админ-статистика `/stats`

За сутки и за 7 дней: задачи по статусам, p50 и p95 времени от `created_at` до `finished_at`, уникальные пользователи, выручка в звёздах, топ-3 `error_code`. Считается SQL-запросами к БД, без отдельного хранилища.

## Конфигурация, наблюдаемость, тесты, деплой

Вся конфигурация — переменные окружения, вся система поднимается одной командой `make up` без GPU, а боевой воркер включается override-файлом compose.

### `.env.example`

```
# Telegram
TELEGRAM_BOT_TOKEN=
TELEGRAM_ADMIN_IDS=                 # id через запятую

# Хранилища
POSTGRES_DSN=postgres://segbot:segbot@postgres:5432/segbot?sslmode=disable
REDIS_ADDR=redis:6379
S3_ENDPOINT=minio:9000
S3_ACCESS_KEY=segbot
S3_SECRET_KEY=segbot-secret
S3_BUCKET=segbot
S3_USE_SSL=false
S3_RETENTION_DAYS=7

# Очередь и лимиты
WORKER_GRPC_ADDR=worker:50051
WORKER_MAX_INFLIGHT=1
JOB_TIMEOUT=90s
JOB_MAX_ATTEMPTS=3
FREE_DAILY_QUOTA=10
CHARGE_EMPTY_RESULTS=false
MAX_CONCEPTS=5
PROMPT_MAX_LEN=200
DIALOG_TTL=10m

# Разбор запроса
PROMPT_PARSER=llm                   # llm | static
LLM_BASE_URL=                       # любой OpenAI-совместимый endpoint
LLM_API_KEY=
LLM_MODEL=
LLM_TIMEOUT=15s

# Воркер
WORKER_FAKE=1                       # 0 — настоящая модель
HF_TOKEN=
SAM3_MODEL_ID=facebook/sam3
SCORE_THRESHOLD=0.5
MASK_THRESHOLD=0.5
MAX_IMAGE_SIDE=2048
MIN_MASK_AREA=0.0005

# Этап 2
PRODUCT_CANVAS=900x1200
PRODUCT_PADDING=0.08
CREDIT_PACKS=10:50,50:200,200:650

# Общее
LOG_LEVEL=info
METRICS_ADDR=:9100
```

Конфиг валидируется при старте: пустой обязательный параметр → процесс падает с понятной ошибкой, а не работает с нулями.

### Наблюдаемость

| Метрика | Тип | Сервис |
| --- | --- | --- |
| `segbot_jobs_created_total{mode}` | counter | bot |
| `segbot_jobs_finished_total{status, error_code}` | counter | dispatcher |
| `segbot_job_duration_seconds{stage}`, stage = `queue` / `parse` / `inference` / `total` | histogram | dispatcher |
| `segbot_queue_pending` (из `XPENDING` и длины стрима) | gauge | dispatcher |
| `segbot_llm_requests_total{result}`, result = `ok` / `cache` / `shortcut` / `error` | counter | dispatcher |
| `segbot_telegram_errors_total{method, code}` | counter | bot |
| `segbot_worker_inference_seconds` | histogram | worker |
| `segbot_worker_oom_total` | counter | worker |
| `segbot_worker_gpu_memory_bytes` | gauge | worker |
| `segbot_payments_total{status}`, `segbot_stars_total` | counter | bot, этап 2 |

- Дашборд Grafana лежит в репозитории JSON-файлом и подключается provisioning-ом. Панели: задачи в минуту по статусам, p50/p95 общего времени, очередь, ошибки по кодам, память GPU, доля попаданий в кэш LLM.
- Логи: `slog` в JSON, поля `service`, `job_id`, `user_id`, `stage`, `duration_ms`, `error`. Токены и содержимое файлов не логируются никогда, текст запроса — только на уровне `debug`.
- Go-сервисы отдают `/healthz` (процесс жив) и `/readyz` (доступны Postgres, Redis, S3, у dispatcher ещё и воркер через `grpc.health.v1`).

### Тесты

| Уровень | Что проверяется | Запуск |
| --- | --- | --- |
| Go unit | Таблица переходов диалога, валидация и короткий путь парсера, расчёт backoff, форматирование подписи, математика баланса | `go test ./...` |
| Go integration | Задача `queued → done` с фейковым gRPC-сервером на `bufconn`; подбор зависшего сообщения через `XAUTOCLAIM`; повторное событие не шлёт результат дважды; инвариант журнала кредитов | `go test -tags=integration ./...` (testcontainers) |
| Python unit | Функции `render.py` на синтетических масках, fake-режим, gRPC-сервер в fake-режиме | `pytest` |
| GPU | `testdata/images`: подсчёт совпадает с `expected.json` с допуском ±1 | `pytest -m gpu`, вручную на GPU-машине |
| Ручной E2E | Чек-лист сценариев в Telegram на отдельном тестовом боте | В конце каждого майлстоуна |

CI (GitHub Actions) на каждый PR: `golangci-lint`, `buf lint`, `ruff`, все тесты кроме GPU, сборка Docker-образов.

### Деплой

- **Разработка:** `make up` поднимает Postgres, Redis, MinIO (с созданием бакета), миграции, воркер в fake-режиме на CPU, dispatcher, бота, Prometheus и Grafana.
- **Вариант А, одна машина с GPU:** всё в compose + `docker-compose.gpu.yml` (NVIDIA Container Toolkit). Проще всего для старта.
- **Вариант Б, разнесённый:** бот, dispatcher и хранилища на дешёвом VPS, на GPU-машине только воркер. Связь по gRPC через WireGuard; порт воркера наружу не открывается.
- Кэш весов Hugging Face монтируется томом, чтобы модель не скачивалась при каждом перезапуске.
- Видеокарту выбрать по замеру: начать с 16–24 ГБ (оценка, не проверено) и посмотреть на `segbot_worker_gpu_memory_bytes` под нагрузкой.
- С этапа 2 (появляются платежи) — ежедневный `pg_dump` за пределы сервера.

## Майлстоуны и правила для агентов

Один майлстоун — одна сессия агента и один PR. Сложные по надёжности части (очередь, модель, платежи) лучше отдавать Opus, остальное справится Sonnet. После M5 — проверка спроса: демо показывается селлерам, и только при положительном ответе начинается этап 2.

| # | Майлстоун | Что сделать | Критерии приёмки | Модель |
| --- | --- | --- | --- | --- |
| M0 | Каркас | Структура каталогов, `go.mod`, Makefile, compose с Postgres, Redis, MinIO, миграция `0001`, конфиг, `slog`, `/healthz`, CI | `make up` и `make migrate` проходят; `go build ./...` и `make lint` зелёные; CI зелёный | Sonnet |
| M1 | Контракт и fake-воркер | `segmentation.proto`, генерация Go и Python, gRPC-сервер с `WORKER_FAKE=1`, `render.py`, health, `/metrics` | `grpcurl` вызывает `Segment` по файлу из MinIO и получает ключи; `overlay.jpg` и `cutout.png` лежат в бакете; `pytest` зелёный | Sonnet |
| M2 | Dispatcher | Consumer group, все реализации `prompt.Parser`, gRPC-клиент, ретраи, `XAUTOCLAIM`, события | Интеграционный тест `queued → done` с фейком на `bufconn`; тест подбора зависшего сообщения; тест реакции на каждый gRPC-код | Opus low |
| M3 | Бот | `/start`, `/help`, `/cancel`, приём фото и документов, диалог, проверки, статусное сообщение, notifier, кнопки, квота | Все сценарии из раздела «Сценарии бота» проходят вручную на тестовом боте с fake-воркером; unit-тесты таблицы переходов | Sonnet |
| M4 | Настоящий SAM3 | `model.py`, EXIF, ресайз, обработка OOM, CUDA-Dockerfile, `docker-compose.gpu.yml` | `pytest -m gpu` на `testdata/images` даёт подсчёты в пределах ±1; среднее время на фото записано в README | Opus low |
| M5 | Наблюдаемость | Метрики во всех сервисах, `/readyz`, дашборд Grafana | После 10 запросов все панели дашборда показывают данные | Sonnet |
| M6 | «Товар» и альбомы | Всё из раздела «Этап 2» про режим и альбомы | Альбом из 5 фото в режиме «Товар» возвращает 5 карточек и 5 PNG; нехватка квоты на альбом не создаёт задачу | Sonnet |
| M7 | Оплата Stars | Пакет `billing`, миграция `0002`, `/buy`, `/balance`, `/paysupport`, `/terms`, `/refund` | Оплата в тестовом окружении Telegram начисляет кредиты; повторный `successful_payment` не начисляет дважды; тест инварианта баланса | Opus low |
| M8 | Запуск | `/stats`, деплой (вариант А или Б), бэкапы, README со схемой и демо-GIF | Бот сутки работает на сервере без ручных вмешательств; README объясняет архитектуру за 2 минуты чтения | Sonnet |

Шаблон задания агенту:

```
Прочитай docs/SPEC.md и AGENTS.md. Выполни только майлстоун M2 «Dispatcher».
Не меняй контракты из раздела «Контракты». В конце запусти make lint и make test,
затем дай короткий отчёт: что сделано, как проверить руками, какие TODO остались и почему.
```

### `AGENTS.md` (положить в корень репозитория)

```markdown
# Правила для ИИ-агентов

## Порядок работы
1. Перед началом прочитай docs/SPEC.md целиком. Работай только в рамках названного майлстоуна.
2. Контракты (proto, Redis-ключи, пути в S3, схема БД) не переименовывай и не удаляй.
   Новое — только добавлением полей и новой миграцией.
3. Не добавляй зависимости вне списка из SPEC без обоснования в отчёте.
4. Не придумывай поведение, которого нет в SPEC. Неясно — оставь `// TODO(spec): <вопрос>`
   и вынеси вопрос в отчёт.
5. Заканчивай работу только с зелёными `make lint` и `make test`.

## Go
- Ошибки оборачивай с контекстом: `fmt.Errorf("create job: %w", err)`. Никаких panic в обработчиках.
- Каждый внешний вызов (БД, Redis, S3, gRPC, Telegram, LLM) — с context и таймаутом.
- Зависимости передаются через конструкторы и интерфейсы, без глобальных переменных.
- Логи только через slog, с полями job_id и user_id. Токены и содержимое файлов не логировать.
- Тексты для пользователя — только в internal/telegram/texts.go.
- SQL пишется руками в internal/storage/postgres, без ORM.

## Python
- Воркер не знает про Telegram, Redis и Postgres: только gRPC, S3 и модель.
- Аннотации типов везде, ruff без замечаний. Функции render.py чистые и покрыты тестами.
- Модель загружается один раз при старте. Тяжёлые импорты (torch, transformers) — только в model.py.

## Тесты
- Новая логика — новый тест. Интеграционные тесты помечены build-тегом integration.
- Без GPU проходит весь набор, кроме тестов с маркером gpu.

## Отчёт в конце сессии
- Что сделано, по пунктам майлстоуна.
- Как проверить руками: команды.
- Что осталось и почему; вопросы к SPEC.
```
