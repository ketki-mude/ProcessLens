# Load .env (if present) and export its variables to every recipe,
# so `make run` sees DATABASE_URL, API_ADDR, etc. without extra tools.
-include .env
export

.DEFAULT_GOAL := help
.PHONY: help up down logs migrate test-db run generate seed build test test-go test-worker vet lint fmt tidy

# Generator settings; override like `make generate CASES=500 SEED=7`.
CASES ?= 3000
SEED ?= 42
# Where `make seed` finds the running API.
API_URL ?= http://localhost:8080

help: ## List targets
	@grep -E '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*## "}; {printf "  %-8s %s\n", $$1, $$2}'

up: ## Start postgres and redis, wait until healthy
	docker compose up -d --wait

down: ## Stop containers (data volumes are kept)
	docker compose down

logs: ## Follow container logs
	docker compose logs -f

migrate: ## Apply database migrations to the dev database
	docker compose run --rm migrate up

test-db: ## Create the integration-test database if it doesn't exist
	@docker compose exec -T postgres psql -U $(POSTGRES_USER) -d $(POSTGRES_DB) -tAc \
		"SELECT 1 FROM pg_database WHERE datname = 'processlens_test'" | grep -q 1 \
		|| docker compose exec -T postgres createdb -U $(POSTGRES_USER) processlens_test
	@echo "test database processlens_test is ready"

run: ## Run the API server on this machine
	go run ./cmd/api

generate: ## Write data/events.csv and data/ground_truth.json (CASES, SEED)
	go run ./cmd/generate -cases $(CASES) -seed $(SEED) -out data/events.csv

seed: ## Generate a log, ingest it and run discovery via the API (start `make run` first)
	go run ./cmd/generate -cases $(CASES) -seed $(SEED) -post $(API_URL) -discover -out data/events.csv

build: ## Build all binaries into ./bin
	go build -o bin/ ./cmd/...

test: test-go test-worker ## Run all tests (Go and Python)

test-go: ## Run Go tests with the race detector
	go test -race -count=1 ./...

test-worker: ## Run the Python worker's tests (creates worker/.venv on first use)
	cd worker && (test -d .venv || python3 -m venv .venv) && .venv/bin/pip install -q -r requirements-dev.txt && .venv/bin/python -m pytest -q

vet: ## Run go vet
	go vet ./...

lint: ## Run golangci-lint
	golangci-lint run

fmt: ## Format Go code (gofmt + goimports)
	golangci-lint fmt

tidy: ## Sync go.mod/go.sum with imports
	go mod tidy
