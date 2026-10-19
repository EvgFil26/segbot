COMPOSE      := docker compose -f deploy/docker-compose.yml
COMPOSE_GPU  := $(COMPOSE) -f deploy/docker-compose.gpu.yml

.PHONY: help up up-gpu down logs migrate gen gen-go gen-py lint lint-go lint-py \
        test test-go test-integration test-py run-bot run-dispatcher run-worker segctl tidy

help: ## Список команд
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN{FS=":.*?## "}{printf "  %-18s %s\n",$$1,$$2}'

.env:
	cp .env.example .env

up: .env ## Поднять всю систему (воркер в fake-режиме)
	$(COMPOSE) up -d --build

up-gpu: .env ## Поднять систему с воркером на GPU
	$(COMPOSE_GPU) up -d --build

down: ## Остановить систему
	$(COMPOSE) down

logs: ## Логи всех сервисов
	$(COMPOSE) logs -f --tail=100

migrate: .env ## Применить миграции (в compose)
	$(COMPOSE) run --rm migrate up

tidy: ## go mod tidy
	go mod tidy

gen: gen-go gen-py ## Сгенерировать код из proto

gen-go: ## Go-код из proto (buf)
	buf generate

gen-py: ## Python-код из proto (grpcio-tools)
	./scripts/gen-python.sh

lint: lint-go lint-py ## Все линтеры

lint-go:
	golangci-lint run ./...
	buf lint

lint-py:
	cd worker && ruff check . && ruff format --check .

test: test-go test-py ## Все тесты без GPU

test-go:
	go test ./...

test-integration: ## Интеграционные тесты Go на Postgres и Redis из compose
	TEST_POSTGRES_DSN="postgres://segbot:segbot@localhost:5432/segbot?sslmode=disable" \
	TEST_REDIS_ADDR=localhost:6379 go test -tags=integration -race -p 1 ./...

test-py:
	cd worker && python -m pytest -q

run-bot: ## Запустить bot с хоста (env из .env)
	set -a && . ./.env && set +a && go run ./cmd/bot

run-dispatcher: ## Запустить dispatcher с хоста
	set -a && . ./.env && set +a && go run ./cmd/dispatcher

run-worker: ## Запустить воркер с хоста в fake-режиме
	cd worker && set -a && . ../.env && set +a && WORKER_FAKE=1 python -m segworker.main

segctl: ## Пример: make segctl IMG=photo.jpg CONCEPTS="car:машины"
	set -a && . ./.env && set +a && go run ./cmd/segctl -image $(IMG) -concepts "$(CONCEPTS)" -out ./out
