# ProcessLens

ProcessLens reads business-process event logs (case, activity, timestamp, resource), discovers how the process really runs (paths, rework, delays, skipped steps), writes an editable process spec, and provides an agent that answers questions only from data it looked up through tools.

The owner is learning Go with this project and will explain it in interviews. **Readable, idiomatic Go beats clever Go.** After each phase, write a short "Go concepts in this phase" note (3–5 plain-language bullets).

## Stack

- **Go 1.27** (min 1.22): API, generator, discovery engine, agent. `net/http` router only, no web framework.
- **Python 3.12**: spec worker (`asyncio`, `asyncpg`, `redis` async, Google Gen AI SDK, `pytest`).
- **PostgreSQL 16 + pgvector** (`pgvector/pgvector:pg16`), **Redis 7.4** (streams).
- **React 19 + TypeScript + Vite**, React Flow.
- **Gemini** via `google.golang.org/genai` (Go) and the Google Gen AI Python SDK. Model names only from `GEMINI_MODEL` / `GEMINI_EMBED_MODEL`.
- Docker Compose, GitHub Actions (`.github/workflows/ci.yml`: Go vet + golangci-lint + tests with Postgres/Redis services; worker pytest; web typecheck + build). (Terraform/GCP: only if asked.)

Approved Go libraries: `pgx/v5`, `golang-migrate`, `go-redis/v9`, `google.golang.org/genai`. **Ask before adding any other dependency.**

## Commands

```sh
make demo              # whole stack in Docker (postgres, redis, migrate, api, worker, web) + demo data → http://localhost:3000
                       # works from a fresh clone with only GEMINI_API_KEY in .env (every setting has a compose default)
cp .env.example .env   # for local development; never commit .env
make up                # start only postgres (localhost:5433) + redis (localhost:6380), for running the API/tests locally
make down              # stop containers, keep data
make run               # run the API on :8080 (reads .env)
make worker            # run the Python spec worker locally (reads .env)
make web               # run the UI dev server on http://localhost:3000
make test              # go test -race ./...
make vet               # go vet
make lint              # golangci-lint (config: .golangci.yml, v2 format)
make fmt               # gofmt + goimports
make build             # binaries into ./bin
make generate          # data/events.csv + data/ground_truth.json (CASES=3000 SEED=42 by default)
make migrate           # apply migrations to the dev DB (official migrate/migrate image)
make test-db           # create the processlens_test database once (integration tests need it)
go run ./cmd/generate -post http://localhost:8080   # send a generated log to a running API
make seed              # generate + ingest + discover through the running API (needs `make run`)
```

Roll back one migration: `docker compose run --rm migrate down 1`.

Integration tests use `TEST_DATABASE_URL` (exported from `.env` by `make test`; set in CI) and are skipped when it is unset. `dbtest.New(t)` gives every test its own temporary schema (created, migrated, dropped), so tests are isolated even across parallel packages and nothing accumulates in the test database.

**Never `source .env` in a shell or print it.** Pass only the needed non-secret variables, e.g. `DATABASE_URL="$(grep '^DATABASE_URL=' .env | cut -d= -f2-)" ./bin/api`. (Sourcing once leaked an API key.)

Host ports 5433/6380 are deliberate: this machine already runs Postgres and Redis on 5432/6379.

## Layout

```
cmd/api/            HTTP server (main.go, config.go)
cmd/generate/       generator CLI (flags, file writing)
internal/eventlog/  Event type + CSV format shared by generator, ingest, discovery
internal/generator/ synthetic invoice log + ground truth (pure Go, no I/O)
internal/httpapi/   routes, handlers, JSON helpers (respond.go), SSE later
internal/ingest/    event validation + Store interface; *store.Store satisfies it
internal/store/     PostgreSQL access (pgx/v5, COPY for bulk inserts)
internal/dbtest/    test helper: a fresh migrated schema per test (TEST_DATABASE_URL); SeedInvoiceLog
internal/runner/    background discovery runs (semaphore-limited) + in-process progress Broker
internal/discovery/ discovery engine, pure Go: Discover(events, Config) → Result
internal/jobs/      Redis stream producer              (Phase 5)
internal/agent/     agent loop (rules enforced in Go), LLM interface, the six process tools
internal/agent/agenttest/ ScriptedLLM fake for tests (like httptest)
migrations/         SQL migrations (golang-migrate); each phase adds its own tables
worker/             Python spec worker                 (Phase 5)
web/                React app                          (Phase 6)
```

## Working rules

1. **Current mode (ship-ready push):** work through the remaining steps (see "Plan") without stopping, except (a) to confirm the Gemini model values or (b) when something is blocked or would need much more code than expected; then stop and suggest a simpler option. At the end, give a short report: what works, how to run it, test results, what's incomplete.
2. Keep changes focused; prefer the simplest thing that fully works.
3. A step is done only when its tests pass. Run them.
4. Never invent results. If something fails, say exactly what failed.
5. No secrets in code. Config from environment variables; keep `.env.example` current; never commit `.env`.
6. Keep this file updated as commands, layout or decisions change.
7. Commit after each numbered step of the plan, with a clear commit message. Don't push unless asked.
8. Commit messages and PR descriptions contain only a description of the change: **no attribution lines** (no `Co-Authored-By: Claude`, no "Generated with Claude Code", no `Claude-Session:` link). A local `.git/hooks/commit-msg` strips them as a backup.

## Go conventions

- `cmd/` for executables, `internal/` for packages. **No global variables.** Dependencies live in structs (e.g. `httpapi.Server`).
- `main` calls `run(ctx, getenv, ...) error`; config comes from an injected `getenv` so it's testable.
- `context.Context` is the first parameter of every request, DB and LLM call.
- Handle every error; wrap with `fmt.Errorf("doing X: %w", err)`.
- Small interfaces, defined where they are used (e.g. `LLM` in `internal/agent`).
- `log/slog` JSON logging. Graceful shutdown on SIGINT/SIGTERM (10s timeout).
- Table-driven tests. Integration tests use a real Postgres (Compose locally, a service container in CI).
- `go vet` and `golangci-lint` must be clean.

## Agreed design decisions

Agreed after reviewing the brief. They fill gaps in it.

- **Rework rate** = share of cases *containing* the activity where it occurs more than once. R2's 20% applies to cases that get Manager review.
- **Extra rule R6**: ~3% of invoices over $10K skip Finance approval, so the "over $10K without Finance approval" finding has something to detect.
- **Generator (Phase 1)**, all parameters in `generator.Config` and echoed in `ground_truth.json`:
  - Arrivals Mon–Fri 08:00–18:00 UTC, 25 per business day from `-start` (default 2026-01-05). All times UTC.
  - Amounts log-uniform $100–$50,000 (~25% over $10K). "Over $10K" means strictly `> 10000.00`.
  - R2: 20% of *reviewed* invoices are sent back once; the same manager reviews again ~1 day later.
  - R3: Finance approval comes after the last Manager review (or right after receipt if the review was skipped).
  - R4: measured from Invoice received to the *first* Manager review, by arrival weekday: mean 48h Mon–Thu, 96h Friday.
  - R5 and R6 are independent coin flips: a skipped-review invoice over $10K still gets Finance approval unless R6 also hits.
  - Noise: every wait is mean × uniform(0.5, 1.5) plus 0–60 min, whole seconds.
  - `ground_truth.json` holds configured values *and* realized counts plus R5/R6 case IDs, so Phase 3 tests can assert exact counts. Tests always regenerate data and truth together (no golden files).
  - `-post <url>` creates a log via the API and sends events in batches of 1,000; the ground truth is still written.
- **Ingest API (Phase 2)**:
  - Endpoints: `POST /api/logs` `{"name"}`, `GET /api/logs`, `GET /api/logs/{id}` (with event/case counts), `POST /api/logs/{id}/events` `{"events":[...]}` (JSON, ≤16 MiB), `POST /api/logs/{id}/upload` (raw body, `Content-Type: text/csv`, ≤32 MiB).
  - Errors are `{"error": "..."}` from handlers. Handlers return `error`; `*apiError` carries the status, anything else is logged and returned as a generic 500. (Unknown routes and wrong methods still get the mux's plain-text 404/405.)
  - Validation lives in `internal/ingest` (required fields, length limits, UTF-8, no NUL, ≤100,000 events per request). A batch is all-or-nothing: COPY is a single statement.
  - Attribute values are strings in JSON and CSV, stored as a jsonb object of strings.
  - Unknown log → 404 via the foreign-key violation from COPY (no separate existence check). Re-posting a batch duplicates events (no idempotency yet).
  - `case_id` uses `COLLATE "C"`, so `ORDER BY case_id` is byte order and matches the index.
- **Discovery engine (Phase 3a)**, definitions used everywhere (agent and UI must use the same words):
  - *Wait before a step* = time since the previous event in the same case, for **every** occurrence (so Manager review's average includes re-reviews after correction). The first event of a case has no wait. Each `StepStat` reports `repeat_occurrences` (occurrences − cases), and every `Result` carries `definitions` (`discovery.StatDefinitions()`), plain-language text the UI and agent must use to say what a number measures.
  - `ground_truth.json` → `r4_review_wait` has two clearly labeled measures: `first_review` (the rule as configured; includes `configured_mean_hours`) and `every_review` (same definition as discovery's step stats). Discovery is tested to match `every_review` exactly. Phase 8 compares agent answers about step waits against `every_review`.
  - *Wait by weekday* groups those waits by the weekday (UTC) of the case's first event.
  - *Rework rate* = cases where the activity occurs more than once ÷ cases containing it.
  - Median: average of the two middle values for even counts. p90: nearest-rank.
  - Findings come from `Config.Rules` (data, not code): `share` = affected ÷ *applicable* cases (all cases, or only those matching the rule's condition). Zero-count findings are still reported. Samples: first 5 affected case IDs in sorted order.
  - Attribute patterns bucket a numeric attribute with inclusive upper bounds `(lo, hi]`, matching "over $10,000" = `> 10000`. Cases without a numeric value are left out.
  - Case attributes: first value seen for each key wins. Events with equal timestamps keep input order.
  - The invoice rules live in `discovery.InvoiceApprovalConfig()`; a test checks their activity names against the generator's.
  - Sort orders are deterministic: edges and variants by count (ties by name), steps by occurrences (ties by name).
- **Discovery runs (Phase 3b)**:
  - Endpoints: `POST /api/logs/{id}/discover` → 202 + `Location: /api/runs/{id}` (409 if the log has no events); `GET /api/runs/{id}`; `GET /api/runs/{id}/stream` (SSE); `GET /api/runs/{id}/{edges|variants|steps|findings|patterns}` → `{"run_id", "<key>": [...], "definitions": {...}}`, 409 unless the run succeeded.
  - Run status: `queued → running → succeeded | failed`. Results are saved in one transaction together with `succeeded`, so readers never see partial results. Every results table has `position` (engine order). `attribute_patterns` is an addition to the brief's schema.
  - `internal/runner`: at most 2 runs at once (buffered-channel semaphore); panics fail the run instead of crashing the server; failures are recorded with a fresh context even during shutdown. Startup calls `FailStaleRuns` for runs a previous process left unfinished.
  - SSE: subscribe *before* reading the current state (no missed final event); first event = current state; stream ends on succeeded/failed; 15s keep-alive comments; the per-stream write deadline is lifted; `CloseStreams` (via `RegisterOnShutdown`) ends streams on shutdown. If the final update was dropped, the handler re-reads it from the DB.
  - The progress broker is in-process: with several API instances, a stream must hit the instance running the job (Redis pub/sub would lift this; not needed now).
  - The discovery config is fixed to `InvoiceApprovalConfig()` (the only process so far).
- **Agent core (Phase 4a)**:
  - Migration 000003: `audit_log` (append-only: triggers reject UPDATE, DELETE and TRUNCATE), `specs` (versioned, `UNIQUE (run_id, version)`), `spec_chunks` (`vector(768)`, HNSW cosine index; 768 must equal `EMBED_DIM`), `spec_change_proposals` (with `section`, `reason`). pgvector is created in schema `public`; test schemas use `search_path=<schema>,public`.
  - `agent.LLM` is provider-neutral (messages, tool calls, tool results). The Gemini adapter comes in 4b. Tests use `agenttest.ScriptedLLM`.
  - Rules enforced in Go: unknown tools rejected; arguments decoded strictly (unknown fields and wrong types → `ArgError`, sent back to the model); at most 6 tool calls (extra calls get a `limit_reached` result, then the model must answer with no tools offered); 30s timeout → `ErrTimeout` (HTTP 504); model failures → `ErrModel` (502); every tool call and the final answer are written to `audit_log` *before* the model sees the result (an audit failure stops the agent); an answer with no tool call gets one reminder, then a fixed "couldn't find" answer.
  - The server binds `log_id` (from the request) and the spec (the log's current spec) for tools. Tool arguments can't name them: `{"log_id": …}` is rejected as an unknown field.
  - Tools: `get_process_summary`, `get_step_stats(activity)` (case-insensitive; unknown → `found:false` + `known_activities`; includes incoming edges and definitions), `get_findings`, `find_cases(amount_over, amount_up_to, has_activity, skipped_activity, limit≤20)`, `search_spec(query)` (latest *approved* spec; needs an `Embedder`), `propose_spec_change(section, change_md, reason)` (section must be an existing `## ` heading; only inserts a pending proposal).
  - `POST /api/ask` `{log_id, question, session_id}` → `{answer, tool_calls:[{name, args, status, result_summary}], sources}`. `X-Actor` header (default "anonymous") labels audit entries; it is not authentication. The handler extends its write deadline to 45s. Without an agent configured it returns 503.
- **Gemini (step 1)**: `internal/gemini` implements `agent.LLM` and `agent.Embedder` with `google.golang.org/genai` (v1.79.1).
  - Models (verified 2026-11-29 against the docs and the key's model list): `GEMINI_MODEL=gemini-3.8-flash` (stable; cheaper alternative `gemini-3.5-flash-lite`), `GEMINI_EMBED_MODEL=gemini-embedding-2` (768 dims, already normalized).
  - gemini-embedding-2 takes no task type: queries are prefixed `task: search result | query: ` (Go, `gemini.QueryPrefix`), spec passages `title: <section> | text: ` (Python worker). Both sides must keep these in sync.
  - Thought signatures: Gemini returns `thoughtSignature` on function-call parts; it is kept in `agent.ToolCall.Signature` and sent back unchanged (required for multi-step tool use).
  - Temperature stays at the model default (Google advises against lowering it for Gemini 3+). SDK retries: 3 attempts on 408/429/5xx.
  - Config values are trimmed (a stray space in `.env` once broke the key). `EMBED_DIM` must equal 768 (the column size). No Redis session history: each question stands alone.
  - `GEMINI_LIVE=1 go test -run TestLive ./internal/gemini` calls the real API; it is skipped otherwise.
- **Spec worker (step 2)**:
  - Flow: discovery succeeds → `runner` after-success hook → `jobs.Queue.RequestSpec` writes a `spec_jobs` row (`queued`) and `XADD processlens:spec-jobs {type: write_spec, run_id, attempt}`. `POST /api/runs/{id}/spec` re-queues manually. `RequestEmbedding(spec_id)` queues `embed_spec` (for new spec versions).
  - Migration 000004: `spec_jobs(run_id PK, status queued|running|succeeded|failed, error, spec_id, attempts)`. The UI reads it for pipeline stage 3.
  - `worker/` (Python 3.12, asyncio): `spec.py` is pure logic behind `SpecStore`/`SpecModel` protocols (the test uses fakes); `store.py` (asyncpg), `gemini.py` (google-genai), `consumer.py` (Redis consumer group `spec-writers`).
  - Consumer rules: ack only after success, or after re-queueing with `attempt+1` (max 3, backoff) or dead-lettering to `processlens:spec-jobs:dead`; unacked messages idle > 60s are reclaimed (`XAUTOCLAIM`). Redis errors don't kill the loop.
  - The spec is saved as v1 `draft` (`created_by = spec-worker`) with chunks, a `spec.written` audit row and job status, in one transaction. A redelivered job finds the spec and does nothing (idempotent).
  - Gemini gotchas: embed **one text per request** (gemini-embedding-2 merges a list into one embedding); the Redis client's `socket_timeout` (30s) must exceed the 5s blocking read.
  - `make test-worker` (creates `worker/.venv`); `make test` runs Go and Python tests. Local run: env vars + `cd worker && .venv/bin/python -m processlens_worker`.
- **UI (step 3)**: `web/`, React 19 + TypeScript 7 + Vite 8 + React Flow (`@xyflow/react` 13), plain CSS. No other libraries (Markdown is rendered by `src/markdown.tsx`, routing is hash-based in `src/hooks.ts`).
  - New API for the UI: `POST /api/demo` (generate 3,000 cases, ingest, start discovery; spec queued after); `GET /api/logs/{id}/pipeline` and `/pipeline/stream` (SSE, re-reads state every 1s and sends on change; stages ingest/discovery/spec/agent with waiting|running|done|failed + detail); `GET /api/logs/{id}/spec` (latest version, versions, proposals, job); `POST /api/specs/{id}/approve` (draft → approved, audited); `POST /api/specs/{id}/proposals/{pid}/approve|reject` (approve = section replaced in the run's latest version → **new version** keeping its status, proposal marked, audited, embedding queued).
  - `agent.ToolCallRecord` now includes `result` (exactly what the model saw), shown in "How the agent got this answer".
  - Agent latency: `GEMINI_THINKING_LEVEL=low` (default) keeps questions at ~5–17s, inside the 30s limit; "none" sends no setting.
  - Dev: `make run` + worker + `cd web && npx vite` (proxy `/api` → :8080). Vite listens on `localhost` (IPv6 on macOS): use `http://localhost:3000`, not 127.0.0.1.
  - Process map layout (`ProcessMap.tsx`): columns from each activity's case-weighted average position in variants; loops back are routed above (top handles), edges that would cross a node are routed below (bottom handles). Arrowhead size is divided by stroke width (SVG markers scale with it).
  - Docker (step 4): `Dockerfile` (Go API, Alpine, non-root, wget health check), `worker/Dockerfile` (python:3.12-slim), `web/Dockerfile` (Vite build → nginx; `web/nginx.conf` proxies `/api` to `api:8080` with buffering off for SSE). `migrate` runs once before api/worker (`service_completed_successfully`). In containers `DATABASE_URL`/`REDIS_URL` point at the service names; host ports: web 3000, api 8080, postgres 5433, redis 6380 (all `127.0.0.1`). `.dockerignore` keeps `.env` out of images. The Docker api uses port 8080, so stop it (`make down`) before `make run`.
  - Screenshots: `node scripts/screenshots.mjs [base-url] [out-dir]` drives local Chrome over the DevTools protocol (SSE pages never "finish loading" for `--screenshot`). URL params for states: `#/map?step=Manager%20review`, `#/ask?q=…&auto=1&expand=1`.
- **Extra endpoints** beyond the brief: list logs, approve a spec version (draft → approved), list spec versions, list proposals, get the spec for a run.
- **Proposals** replace one named spec section; approving applies it deterministically as a new version. No LLM involved.
- **Re-embedding**: every new spec version is chunked and embedded (worker "embed version" job).
- **Embeddings** use a fixed size from `EMBED_DIM` (default 768; pgvector indexes cap at 2000). Go embeds `search_spec` queries with the same model and size.
- **Agent sessions**: conversation history in Redis, with an expiry.
- **No auth**: the actor comes from an `X-Actor` header (demo only).
- **Agent safety**: the server binds `log_id`/`spec_id` from the request (they are not model-supplied tool args); tools return explicit "not found" results; an answer with zero tool calls is rejected.
- **audit_log** is append-only, enforced by a DB trigger that blocks UPDATE/DELETE.
- **Worker idempotency**: unique `(run_id, version)` plus a job id, so a redelivered job can't create a duplicate spec.
- **Conformance rules are data** (required steps, "amount > X requires step Y"), not hard-coded logic.
- **SSE**: per-stream write-deadline reset via `http.ResponseController`; new subscribers get current status first; runs left `running` are marked failed on startup.
- Phases 3 and 6 are split into smaller reviewable parts. CI starts in Phase 0.

## Phase status

| Phase | Deliverable | Status |
|---|---|---|
| 0 | Skeleton, CLAUDE.md, Makefile, Compose (postgres + redis), `.env.example`, CI | done |
| 1 | Generator + `ground_truth.json` | done |
| 2 | Migrations + ingest API (JSON, CSV) | done |
| 3a | Discovery engine (pure Go) + ground-truth tests | done |
| 3b | Results tables, async runs, SSE progress, `make seed` | done |
| 4a | Agent core: tools, loop rules, audit log, `POST /api/ask`, fake-LLM tests | done |

## Plan (replaces the rest of the original brief, 2026-11-29)

Goal: a complete, shareable version with a UI and a strong README.

| Step | Deliverable | Status |
|---|---|---|
| 1 | Real model: Gemini behind `agent.LLM` (+ embedder), real agent wired into the API. No Redis session history; each question stands alone | done |
| 2 | Python spec worker (minimal): Redis stream consumer → reads discovery results → writes the spec with Gemini → chunks + embeds → saves spec v1 → audit log. One pytest test with a fake LLM | done |
| 3 | React 19 + TypeScript + Vite UI, plain CSS: live Pipeline bar (SSE), "Run demo" button, Process map (React Flow), Findings, Spec (+ approve/reject proposals), Ask (example chips + "How the agent got this answer"). Loading, empty and error states everywhere | done |
| 4 | One command: `docker compose up` starts postgres, redis, api, worker, web; `make demo` starts and seeds, prints the URL. Works from a fresh clone with only `GEMINI_API_KEY` in `.env` | done |
| 5 | README: screenshot, problem, Mermaid architecture + sequence diagrams, page screenshots (`docs/screenshots/`), 3-command quick start, R1–R6 results across 3 seeds, agent safety rules with their tests, stack, structure, tests | done |
| 6 | Final checks: Go tests, pytest, lint, frontend build pass; CI runs all; no secrets in repo or history | done |

Out of scope for now: Redis session history, Firedrill evaluation, Terraform/GCP.

## Firedrill (deferred)

Firedrill (https://firedrill.run, docs https://docs.firedrill.run) is configured in `.mcp.json` as the `firedrill` server (`https://mcp.firedrill.run/mcp`, Streamable HTTP, browser sign-in, no API key). It is skipped for now. When it comes back: read their docs first and check how the runner reaches a local API before suggesting a tunnel; start with one scenario run 3 times.
