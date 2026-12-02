.DEFAULT_GOAL := help
.PHONY: help env up down build fmt-check vet lint vuln test test-integration check run-api run-worker migrate-up migrate-down migrate-version docker-build

help: ## Show available commands
	@grep -E '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "%-18s %s\n", $$1, $$2}'

env: ## Create .env from the example if it does not exist
	@test -f .env || cp .env.example .env

up: env ## Start Postgres and Redis and wait until healthy
	docker compose up -d --wait

down: ## Stop Postgres and Redis (data is kept)
	docker compose down

build: ## Build all binaries into bin/
	go build -o bin/ ./cmd/...

fmt-check: ## Fail if any file is not formatted
	@files=$$(gofmt -l .); test -z "$$files" || { echo "not formatted:"; echo "$$files"; exit 1; }

vet: ## Run go vet
	go vet ./...
	go vet -tags integration ./...

lint: ## Run golangci-lint (must be installed)
	golangci-lint run --build-tags integration

vuln: ## Check dependencies for known vulnerabilities
	go run golang.org/x/vuln/cmd/govulncheck@latest ./...

test: ## Run tests with the race detector
	go test -race ./...

test-integration: ## Run all tests, with Postgres and Redis in containers (needs Docker, about 3 minutes)
	go test -race -tags integration -timeout 10m ./...

check: fmt-check vet test ## Run the checks to pass before pushing

run-api: ## Run the API
	go run ./cmd/api

run-worker: ## Run the worker
	go run ./cmd/worker

migrate-up: ## Apply all migrations
	go run ./cmd/migrate up

migrate-down: ## Roll back one migration
	go run ./cmd/migrate down 1

migrate-version: ## Show the migration version
	go run ./cmd/migrate version

docker-build: ## Build the container image
	docker build -t mergemind:dev .
