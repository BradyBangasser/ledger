# Loads .env (if present) into the environment for Go commands.
ENV := set -a; [ -f .env ] && . ./.env; set +a;
API := apps/api
COMPOSE ?= $(shell docker info >/dev/null 2>&1 && echo docker compose || echo podman compose)

.PHONY: dev build test vet db-up db-down neon-env

dev: ## Run the API (applies migrations on start)
	$(ENV) go -C $(API) run ./cmd/ledger

build:
	go -C $(API) build -o ../../bin/ledger ./cmd/ledger

test: ## Integration tests create throwaway databases on the dev Postgres (make db-up)
	$(ENV) TEST_DATABASE_URL=$${TEST_DATABASE_URL:-$$DATABASE_URL} go -C $(API) test ./...

vet:
	go -C $(API) vet ./...

db-up:
	$(COMPOSE) up -d db

db-down:
	$(COMPOSE) down

neon-env: ## Refresh .env.neon with the Neon production branch's connection strings (never touches .env)
	neon env pull --file .env.neon
