# SegBot

Telegram-бот: присылаешь фото и пишешь, что выделить («машины», «красная кружка»), —
SAM3 находит все такие объекты, считает их и возвращает картинку с масками и вырезку в PNG.

ТЗ — [docs/SPEC.md](docs/SPEC.md), правила для ИИ-агентов — [AGENTS.md](AGENTS.md).

## Статус

| Майлстоун | Состояние |
| --- | --- |
| M0 Каркас | готов |
| M1 Контракт и fake-воркер | готов |
| M2 Dispatcher | готов |
| M3 Бот | — |
| M4 Настоящий SAM3 | — |
| M5 Наблюдаемость | — |

## Архитектура

```
Telegram ─▶ bot (Go) ──segbot:jobs──▶ dispatcher (Go) ──gRPC──▶ worker (Python, SAM3)
              ▲ ◀──segbot:events──┘        │ LLM: RU → EN концепты        │
              └──── PostgreSQL (jobs) ─────┴──── MinIO (inputs/, outputs/) ┘
```

Go ведёт задачу целиком; Python-воркер — тонкий сервер инференса без бизнес-логики.

## Быстрый старт

```bash
cp .env.example .env          # впиши TELEGRAM_BOT_TOKEN тестового бота
make up                       # Postgres, Redis, S3 (SeaweedFS), миграции, fake-воркер, dispatcher, bot,
                              # Prometheus (:9090), Grafana (:3000)
```

Без GPU воркер работает в fake-режиме (`WORKER_FAKE=1`): рисует эллипсы вместо масок,
весь остальной пайплайн настоящий.

### Проверить пайплайн без Telegram (M2)

```bash
docker compose -f deploy/docker-compose.yml run --rm segctl \
  -queue -image /testdata/images/street.jpg -prompt "машины, люди" -out /out
```

Создаёт задачу в БД, кладёт её в очередь, ждёт событие от dispatcher и сохраняет
картинки в `./out`. С `PROMPT_PARSER=static` запрос делится по запятым без перевода.

### Проверить воркер напрямую

```bash
# с хоста: в .env замени s3:9000 → localhost:9000, worker:50051 → localhost:50051
make segctl IMG=photo.jpg CONCEPTS="car:машины,person:люди"
# ответ воркера в JSON, картинки — в ./out
```

Концепт `nothing` всегда даёт 0 объектов — так проверяется пустой результат.

## Разработка

| Команда | Что делает |
| --- | --- |
| `make test` | Go и Python тесты (без GPU, без Docker) |
| `make lint` | golangci-lint, buf lint, ruff |
| `make gen` | Код из `api/proto` для Go (buf) и Python |
| `make migrate` | Миграции в compose |
| `make run-worker` | Воркер с хоста в fake-режиме |

Сгенерированный код (`gen/go`, `worker/segworker/gen`) коммитится.

## Структура

```
api/proto/        контракт gRPC
cmd/              bot, dispatcher, migrate, segctl
internal/         config, domain, storage (postgres, redisx, s3), observability, app
migrations/       SQL-миграции goose (встроены в cmd/migrate)
worker/           Python-сервис инференса
deploy/           docker compose, Prometheus, Grafana
docs/             SPEC.md, ADR
```
