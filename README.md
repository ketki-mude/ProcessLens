# ProcessLens

Discovers how a business process actually runs from its event log, writes a reviewable process spec, and answers questions about it with an AI agent that can only use data it looked up.

![ProcessLens process map](docs/screenshots/process-map.png)

## The problem

Companies run on processes such as approving invoices, onboarding customers or handling refunds. The way these processes actually run differs from what is documented: people skip steps, send work back, wait days at certain stages and invent workarounds. Managers can't see where work gets stuck, compliance gaps stay hidden, and AI agents can't be trusted with the work because the real process exists only in people's heads and in scattered system logs.

Every system already records what happened as event logs: which case, which step, when and by whom. ProcessLens reads those logs, discovers the real process (common paths, rework, delays, skipped steps), turns it into a written spec that a person can review and correct, and provides an agent that answers questions from the live data instead of guessing.

## How it works

```mermaid
flowchart LR
    UI["React UI<br/>pipeline · map · findings · spec · ask"]

    subgraph API["Go API server"]
        HTTP["HTTP API + SSE<br/>internal/httpapi"]
        ING["Ingest + validation<br/>internal/ingest"]
        RUN["Discovery runner<br/>internal/runner"]
        DISC["Discovery engine<br/>internal/discovery (pure Go)"]
        AG["Agent: tool loop + rules<br/>internal/agent"]
    end

    PG[("PostgreSQL + pgvector<br/>events · results · specs · embeddings<br/>append-only audit_log")]
    RS[("Redis stream<br/>spec jobs")]
    WK["Python spec worker<br/>worker/"]
    GM[["Gemini<br/>chat + embeddings"]]

    UI -- "REST + Server-Sent Events" --> HTTP
    HTTP --> ING --> PG
    HTTP --> RUN --> DISC
    RUN -- "results (one transaction)" --> PG
    RUN -- "write_spec job" --> RS
    RS --> WK
    WK -- "read results, save spec v1 + chunks" --> PG
    WK -- "write spec, embed passages" --> GM
    HTTP --> AG
    AG -- "function calling" --> GM
    AG -- "6 tools: SQL + vector search,<br/>every call audited" --> PG
```

One full run, from **Run demo** to an agent answer:

```mermaid
sequenceDiagram
    actor U as Viewer
    participant W as React UI
    participant A as Go API
    participant D as Discovery runner
    participant P as PostgreSQL
    participant R as Redis
    participant K as Python worker
    participant G as Gemini

    U->>W: Click "Run demo"
    W->>A: POST /api/demo
    A->>A: Generate 3,000 invoices with rules R1–R6 built in
    A->>P: Bulk insert 13,699 events (COPY)
    A->>D: Start discovery in the background
    A-->>W: 202 Accepted {log_id, run_id}
    W->>A: GET /api/logs/{id}/pipeline/stream (SSE)
    D->>P: Load events
    D->>D: Directly-follows graph, variants, step stats, findings
    D->>P: Save all results in one transaction
    D->>R: XADD write_spec job
    A-->>W: stage 2 "Process discovered": done
    K->>R: XREADGROUP (consumer group)
    K->>P: Read the run's results
    K->>G: Write the spec in Markdown, from the data only
    K->>G: Embed each passage (768 dimensions)
    K->>P: Save spec v1 (draft) + chunks + audit entry, then XACK
    A-->>W: stage 3 "Spec written", stage 4 "Agent ready"
    U->>W: Ask "Where is the biggest delay?"
    W->>A: POST /api/ask
    loop at most 6 tool calls within 30 seconds
        A->>G: Conversation + tool definitions
        G-->>A: Call get_step_stats for Manager review
        A->>A: Validate the call and its arguments
        A->>P: Run the query, write the call to audit_log
        A->>G: Tool result
    end
    G-->>A: Answer based on the results
    A-->>W: Answer + every tool call (arguments and result) + sources
```

The pipeline has four stages, shown live at the top of the UI:

1. **Events ingested.** A CSV upload or JSON batches (or the demo generator) go into PostgreSQL with validation, all or nothing.
2. **Process discovered.** A pure-Go engine computes the directly-follows graph, variants, per-step waits and rework, conformance findings, and attribute patterns such as Finance approval by invoice amount.
3. **Spec written.** The Python worker turns the results into a Markdown spec with Gemini, splits it into passages and embeds them for search. People approve the draft and decide on proposed changes; every decision creates a new version and an audit entry.
4. **Agent ready.** The agent answers questions by calling six tools that query PostgreSQL. It can propose spec changes, but only a person can approve them.

## Screenshots

**Process map.** Line thickness shows how often a path is taken, color shows the average wait, and clicking a step shows its statistics.
![Process map](docs/screenshots/process-map.png)

**Findings.** Compliance findings with sample cases, Finance approval by amount (the $10,000 threshold is visible), and variants.
![Findings](docs/screenshots/findings.png)

**Spec.** The generated spec, the version history, and a pending agent proposal with Approve and Reject.
![Spec](docs/screenshots/spec.png)

**Ask.** The answer, plus "How the agent got this answer": each tool call with its arguments and result.
![Ask](docs/screenshots/ask.png)

## Quick start

You need Docker (with Compose), `make`, `curl` and a [Gemini API key](https://aistudio.google.com).

```sh
git clone https://github.com/ketki-mude/ProcessLens.git && cd ProcessLens
echo "GEMINI_API_KEY=your-key" > .env
make demo
```

Open http://localhost:3000. `make demo` builds and starts PostgreSQL, Redis, the migrations, the API, the worker and the web app, then loads a demo log of 3,000 invoices. The spec takes about a minute; the pipeline bar shows progress. Click **Run demo** in the UI to watch the whole pipeline again from the start. `make down` stops everything and keeps the data.

Every other setting has a default (see [.env.example](.env.example)). The defaults are `GEMINI_MODEL=gemini-3.8-flash` and `GEMINI_EMBED_MODEL=gemini-embedding-2`.

## Results: discovery finds every built-in rule

The generator builds six known rules into the data and writes a `ground_truth.json` with the configured values and the exact realized counts. The discovery engine is tested against it for three seeds ([groundtruth_test.go](internal/discovery/groundtruth_test.go)). Counts must match exactly; rates must fall within a tolerance.

| Rule built into the data | Seed 42 | Seed 1 | Seed 2026 | How it is checked |
|---|---|---|---|---|
| **R1** Normal path *Received → Manager review → Approved → Paid* is the most common | top variant, 58.9% | 58.0% | 57.8% | top variant equals the path; case count exact |
| **R2** 20% of reviewed invoices are sent back once | 20.0% (575 of 2,873) | 19.5% | 20.0% | rework rate exact vs ground truth, and within 17–23% |
| **R3** Invoices over $10,000 need Finance approval | 0% at or under $10K, 96.0% above | 0%, 97.6% | 0%, 95.7% | 0% in every bucket up to $10K, at least 90% in every bucket above |
| **R4** Manager review is the bottleneck; Friday arrivals wait about 2× longer | 53.1 h average; Friday 1.90× | 1.87× | 1.94× | slowest step; ratio within 1.7–2.3; weekday means exact vs ground truth |
| **R5** 5% of invoices skip Manager review | 127 cases (4.2%) | 133 (4.4%) | 132 (4.4%) | count and sample case IDs exact |
| **R6** 3% of invoices over $10K skip Finance approval | 28 of 704 | 18 of 744 | 33 of 760 | count and sample case IDs exact |

Run them with `go test -v -run TestDiscoveryFindsGroundTruth ./internal/discovery`.

A "wait" is the time since the previous event in the case, over every occurrence, so Manager review's average includes the re-reviews after correction. Each result carries this definition, and the agent and the UI quote it. The ground truth records the wait both ways: first review only (97.3 h on Fridays for seed 42) and every review (84.8 h, which is what discovery reports).

## Agent safety

The model never touches the database. It can only call six tools, and the rules below are enforced in Go code, not only in the prompt:

| Rule | How it is enforced | Test that proves it |
|---|---|---|
| Answers come from tool results | An answer without any tool call gets one reminder, then a fixed "couldn't find that" answer. The prompt also forbids inventing steps, numbers or rules | `TestAskRequiresToolUse` |
| A missing step is reported as not found | `get_step_stats("Legal review")` returns `found: false` and lists the real steps | `TestProcessTools/get_step_stats_reports_a_step_that_does_not_exist_(S6)` |
| Unknown tools are rejected | Not run, the error is sent back to the model, and the call is audited | `TestAskRejectsUnknownTools` |
| Arguments are validated | Strict JSON decoding (unknown fields and wrong types rejected) plus per-tool checks; the error goes back to the model so it can correct itself | `TestAskRejectsInvalidArguments`, `TestProcessTools/argument_validation` |
| The model can't choose which data it reads | The server sets the log and the spec; `{"log_id": …}` is rejected as an unknown argument | `TestProcessTools/argument_validation` |
| At most 6 tool calls per question | Further calls are not run; the model must answer with no tools offered | `TestAskEnforcesToolCallLimit` |
| 30-second limit | One `context.WithTimeout` covers the whole question; HTTP returns 504 | `TestAskTimeout`, `TestAskHandler` |
| Every tool call is audited | Written to `audit_log` before the model sees the result; if the write fails, the agent stops | `TestAskRunsToolsAndAnswers`, `TestAskFailures/audit_failure_stops_the_agent`, `TestAskEndToEnd` |
| The audit log is append-only | Database triggers reject `UPDATE`, `DELETE` and `TRUNCATE` | `TestAuditLogIsAppendOnly` |
| The agent can't change the spec | `propose_spec_change` only inserts a pending proposal. A person approves it, and approving creates a new version (nothing is overwritten) | `TestProposeSpecChangeNeverModifiesSpecs` (the specs table is byte-for-byte unchanged), `TestDemoPipelineAndSpecDecisions` |

The UI shows the decision trail for every answer: each tool call, its arguments, a summary, and the full result the model received.

## Tech stack

- **Go 1.27**: API (`net/http` routing, `log/slog`, graceful shutdown), discovery engine, agent. Libraries: `pgx/v5`, `golang-migrate`, `go-redis/v9`, `google.golang.org/genai`.
- **Python 3.12**: spec worker (`asyncio`, `asyncpg`, `redis`, `google-genai`, `pytest`).
- **PostgreSQL 16 + pgvector**, **Redis 7.4** (streams with a consumer group).
- **React 19 + TypeScript + Vite**, React Flow, plain CSS.
- **Gemini** for function calling and embeddings. Model names come from environment variables.
- **Docker Compose**, **GitHub Actions**.

## Project structure

```
cmd/api/              API server (config, wiring, graceful shutdown)
cmd/generate/         synthetic invoice log generator (CSV or -post to the API)
internal/eventlog/    Event type and CSV format
internal/generator/   generator with rules R1–R6 and ground_truth.json
internal/ingest/      event validation
internal/store/       PostgreSQL access (COPY, transactions, pgvector search)
internal/discovery/   discovery engine (pure Go) and its definitions
internal/runner/      background discovery runs and the progress broker
internal/jobs/        Redis stream producer for spec jobs
internal/agent/       agent loop, the six tools, LLM interface; agenttest/ fake model
internal/gemini/      Gemini adapter (chat with function calling, embeddings)
internal/httpapi/     HTTP handlers, SSE streams
internal/dbtest/      test helper: a fresh migrated schema per test
migrations/           SQL migrations (golang-migrate)
worker/               Python spec worker and its test
web/                  React app (Dockerfile builds it and serves it with nginx)
scripts/              screenshots.mjs (README screenshots with headless Chrome)
```

## Running the tests

Integration tests use real PostgreSQL and Redis. Each test gets its own temporary database schema.

```sh
cp .env.example .env               # test database URLs; add GEMINI_API_KEY to run the app locally
make up && make migrate && make test-db
make test                          # Go tests (race detector) and the Python worker test
make lint                          # golangci-lint
cd web && npm ci && npm run build  # TypeScript check and production build
```

Without `TEST_DATABASE_URL` and `TEST_REDIS_URL`, the database tests are skipped. One test calls the real Gemini API and runs only when asked:

```sh
GEMINI_LIVE=1 GEMINI_API_KEY=… GEMINI_MODEL=gemini-3.8-flash GEMINI_EMBED_MODEL=gemini-embedding-2 \
  go test -v -run TestLive ./internal/gemini
```

CI runs `go vet`, golangci-lint, the Go tests against PostgreSQL and Redis service containers, pytest, and the frontend build on every push.

## Local development

```sh
cp .env.example .env         # then add GEMINI_API_KEY
make up && make migrate      # postgres + redis only, schema up to date
make run                     # API on :8080 (each make target reads .env)
make worker                  # spec worker
make web                     # UI on http://localhost:3000, proxies /api to :8080
make seed                    # generate, ingest and discover a log through the running API
```

Stop the Docker stack first (`make down`): its API also uses port 8080.

## Limitations

- **No login.** The `X-Actor` header only labels audit entries.
- **One API instance.** Discovery progress is published in-process, so with several API instances a progress stream must reach the instance running the job.
- **No conversation memory.** Each question to the agent stands alone.
- **Synthetic data.** The demo uses generated invoice data, so the results can be checked against known rules. Real logs can be uploaded as CSV (`case_id, activity, timestamp, resource`, plus any attribute columns) with `POST /api/logs/{id}/upload`.
- **Answers can vary.** The model's wording changes between runs. The facts it may use are fixed by the tools, and every answer lists the calls it was based on.
