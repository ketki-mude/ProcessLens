# Load .env (if present) and export its variables to every recipe,
# so `make run` sees DATABASE_URL, API_ADDR, etc. without extra tools.
-include .env
export

.DEFAULT_GOAL := help
.PHONY: help up down logs run generate build test vet lint fmt tidy

# Generator settings; override like `make generate CASES=500 SEED=7`.
CASES ?= 3000
SEED ?= 42

help: ## List targets
	@grep -E '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*## "}; {printf "  %-8s %s\n", $$1, $$2}'

up: ## Start postgres and redis, wait until healthy
	docker compose up -d --wait

down: ## Stop containers (data volumes are kept)
	docker compose down

logs: ## Follow container logs
	docker compose logs -f

run: ## Run the API server on this machine
	go run ./cmd/api

generate: ## Write data/events.csv and data/ground_truth.json (CASES, SEED)
	go run ./cmd/generate -cases $(CASES) -seed $(SEED) -out data/events.csv

build: ## Build all binaries into ./bin
	go build -o bin/ ./cmd/...

test: ## Run Go tests with the race detector
	go test -race -count=1 ./...

vet: ## Run go vet
	go vet ./...

lint: ## Run golangci-lint
	golangci-lint run

fmt: ## Format Go code (gofmt + goimports)
	golangci-lint fmt

tidy: ## Sync go.mod/go.sum with imports
	go mod tidy
