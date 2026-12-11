# Roundhouse — Build Plan

> Name: **Roundhouse** (module `github.com/drk1rd/roundhouse`, image `ghcr.io/drk1rd/roundhouse`, CLI `roundhouse` / `rh`, env prefix `ROUNDHOUSE_`). A rail roundhouse is the hub where every engine comes home; its turntable sends engines out on any track.
> Goal: a self-hostable orchestrator that any organization or person can run. Put in any number of provider keys, route any model name to any provider with fallbacks, give each application its own key, and track usage, cost and fallbacks per application.
> Status: M0-M5 done; M6 partly done (response cache, alerts, OpenTelemetry tracing, Redis for multiple instances). Still open from M6: ClickHouse sink, MCP gateway, guardrail hooks, semantic cache.
> M5 notes: adapters return replies in the client's format, so failover works across formats (an Anthropic-format request can fall back from Anthropic to an OpenAI-format provider). Bedrock maps Converse to/from the Anthropic format and reuses the Anthropic<->OpenAI translators. Vertex AI is still to come.
> M4 notes: Svelte 5 + Vite, no other runtime dependencies (charts are hand-drawn SVG). Sign-in is the admin token kept in sessionStorage; dashboard users with passwords and OIDC are still to come.
> M3 notes: rate limits are per node (in memory, behind a Limiter interface for Redis later). Budgets are counted in memory and reconciled from the hourly rollups every minute (taking the larger value). Per-request override headers (X-Gateway-Route / X-Gateway-No-Fallback) are not built yet.
> M2 notes: schema migrations use a small embedded migrator instead of goose, and queries are hand-written with pgx instead of sqlc. Both cut dependencies; either can be adopted later. Rollups are updated in the same transaction as each batch insert, not by a background job.

## 1. Goals

1. **Our permanent home for LLM traffic.** Every service at the company calls one OpenAI-compatible endpoint. The gateway handles keys, failover, usage history and cost.
2. **Fast.** Target **< 1 ms p99 added overhead** at 1k RPS on a small VPS, measured against a fake upstream. Ships as one static binary.
3. **Doesn't break.** If a key, model or provider fails, the request still succeeds whenever *any* configured route can serve it, including streams up to the first byte.
4. **Remembers everything.** Each request is stored with service, key, model, provider, tokens, real cost, TTFT, latency and error. You can query and filter all of it.
5. **Open source later** (Apache-2.0). No features held back behind a paid tier. SSO and budgets are free.

**Non-goals for v1:** multi-tenant SaaS billing, fine-tuning APIs, image/audio generation, a prompt-management UI.

## 2. Providers

**OpenRouter is the main provider.** Everything else plugs into the same interface.

| Adapter | Covers | Notes |
|---|---|---|
| `openai_compat` | **OpenRouter**, OpenAI, Gemini (via its `/v1beta/openai/` endpoint), Groq, Together, DeepSeek, Fireworks, Mistral, xAI, vLLM, Ollama, LM Studio, any OpenAI-SDK-shaped API | `base_url` + headers per provider. Requests are passed through as raw bytes: we only read `model`/`stream`, so unknown fields survive. |
| `azure_openai` | Azure OpenAI | Deployment-based URLs, `api-key` header, `api-version`. A thin wrapper on `openai_compat`. |
| `anthropic` | Anthropic API direct | Native `/v1/messages`, plus OpenAI ⇄ Anthropic translation. |
| `bedrock` | AWS Bedrock | **Converse / ConverseStream API** via `aws-sdk-go-v2`, using SigV4. Auth comes from IAM role, env or profile, or static keys. Translates OpenAI ⇄ Converse. Works for Claude, Llama, Mistral, Nova and others on Bedrock. |
| `vertex` *(later)* | Google Vertex AI | Service-account auth. |

**OpenRouter-specific extras:**
- Sync the model catalogue and **pricing** from `GET /api/v1/models` on a timer.
- Read the real `usage.cost` from responses.
- Send `HTTP-Referer` / `X-Title` headers so the app shows up in OpenRouter rankings (optional).
- Pass through OpenRouter's `provider` routing preferences untouched.

### Internal provider interface (sketch)

```go
type Provider interface {
    Name() string
    // Chat handles both streaming and non-streaming. It returns a Response whose
    // body is either a full JSON or an SSE event stream in OpenAI format.
    Chat(ctx context.Context, req *ChatRequest, cred Credential) (*Response, error)
    Embeddings(ctx context.Context, req *EmbeddingsRequest, cred Credential) (*Response, error)
    // Native passthrough when the inbound and upstream formats match (zero translation).
    Passthrough(ctx context.Context, r *RawRequest, cred Credential) (*Response, error)
    Capabilities() Caps // streaming, tools, vision, json_schema, embeddings, responses_api…
}
```

Errors are normalised into one classified type. The router decides what to do based purely on the class:

| Class | Examples | Action |
|---|---|---|
| `rate_limited` | 429, quota exceeded | Cool down **that key** (use `Retry-After` if present, else exponential backoff), try the next key |
| `auth` | 401, 403 | Mark the key **dead** and alert. Try the next key. |
| `upstream_5xx` / `overloaded` | 500, 502, 503, 529 | Retry the same target once with jitter, then fall back to the next target |
| `timeout` / `network` | connect refused, TTFT timeout | Fall back to the next target and count it against the circuit breaker |
| `context_length` | 400 "maximum context length" | Fall back to the next target **with a larger context window** |
| `content_filter` | provider refusal or block | Optional fallback (per-route flag) |
| `bad_request` | other 4xx | Return to the client as-is, in OpenAI error format. Don't retry. |

## 3. Inbound API (what services call)

| Endpoint | v1 | Notes |
|---|---|---|
| `POST /v1/chat/completions` | ✅ | Stream and non-stream, tools, vision, `response_format` |
| `GET /v1/models` | ✅ | Aliases + routes visible to this virtual key |
| `POST /v1/embeddings` | ✅ | |
| `POST /v1/messages` (Anthropic format) | ✅ M5 | Lets Claude Code and Anthropic SDKs use the gateway |
| `POST /v1/responses` | ✅ M5 | Passed through to providers that support it |
| `/healthz`, `/readyz` | ✅ | `readyz` also checks the DB and that at least one provider is healthy |
| `/metrics` | ✅ | Prometheus, protected by a separate token |
| `/admin/api/...` | ✅ | Keys, routes, usage queries, provider health |
| `/` dashboard | ✅ M4 | Embedded SPA |

**Errors are always in OpenAI format:** `{"error":{"message","type","code","param"}}`.

**Request headers clients may send:**
- `X-Gateway-Tags: team=search,feature=summarize`. Free-form tags stored with usage.
- `X-Gateway-Trace-Id` / `X-Request-Id`. Our own ID is always generated as well.
- `X-Gateway-Route` / `X-Gateway-No-Fallback`. Per-request overrides (only if the key allows it).
- `X-Gateway-Cache: no-store`

**Response headers:** `X-Request-Id`, `X-Gateway-Provider`, `X-Gateway-Upstream-Model`, `X-Gateway-Attempts`, `X-Gateway-Cost-USD` (non-stream), `X-Gateway-Cache: hit|miss`.

## 4. Routing & reliability (the core)

### Config model

```yaml
providers:
  openrouter:
    type: openai_compat
    base_url: https://openrouter.ai/api/v1
    keys: [ "${OPENROUTER_KEY_1}", "${OPENROUTER_KEY_2}" ]
    headers: { HTTP-Referer: "https://example.com", X-Title: "gateway" }
  bedrock-us:
    type: bedrock
    region: us-east-1
    auth: { mode: iam_role }        # or env | profile | static
  groq:
    type: openai_compat
    base_url: https://api.groq.com/openai/v1
    keys: [ "${GROQ_KEY}" ]

models:                              # what clients ask for (aliases)
  smart:
    strategy: fallback               # fallback | weighted | lowest_latency | lowest_cost
    targets:
      - { provider: openrouter, model: anthropic/claude-sonnet-4.5 }
      - { provider: bedrock-us, model: anthropic.claude-sonnet-4-5-v1:0 }
      - { provider: openrouter, model: openai/gpt-5 }
    retry: { max_attempts: 4, per_target: 1 }
    timeouts: { connect: 5s, ttft: 30s, idle: 60s, total: 10m }
  fast:
    strategy: lowest_latency
    targets:
      - { provider: groq, model: llama-3.3-70b-versatile }
      - { provider: openrouter, model: deepseek/deepseek-v4-flash }
  "openrouter/*":                    # wildcard: any OpenRouter model passes straight through
    targets: [ { provider: openrouter, model: "$1" } ]
```

### Mechanics
- **Key pools.** Each provider has a pool of keys, and each key tracks:
  - state (`healthy` / `cooling` / `dead`)
  - `cooldown_until`
  - in-flight count
  - EWMA latency
  - error counters

  Keys are picked with least-in-flight among the healthy ones. All of this is lock-free on the hot path (atomics, plus a small mutex for state changes).
- **Circuit breaker per (provider, upstream model).** It trips at an X% error rate over a rolling window, half-opens after a cooldown, and the route skips open circuits.
- **Attempt budget.** Each request has a total attempt budget and a total deadline, so failover can't loop forever.
- **Streaming failover (fixes today's bug).** The upstream status and **the first SSE event** are read *before* anything is sent to the client. Until that "commit point", any failure goes to the next target without the client noticing. After the commit, a mid-stream drop ends the stream with a proper SSE `error` event, and the request is recorded as `partial`.
- **Stream usage.** For OpenAI-compatible upstreams, `stream_options.include_usage=true` is injected automatically. The final usage chunk is removed if the client didn't ask for it. Parsing is a real line-buffered SSE reader, not split per chunk.
- **Context-window aware.** Prompt tokens are estimated cheaply (chars/4, or tiktoken-go for OpenAI models), and targets whose `context_window` is too small are skipped.
- **Hedged requests** *(later)*: for the `fast` strategy, start a second target if TTFT goes past p95.

## 5. Auth & virtual keys
- **Virtual keys** look like `rh-live_<random>`. Only the **SHA-256 hash** is stored; the dashboard shows the prefix. Lookups are cached in memory with a short TTL.
- Each virtual key has:
  - owner / service name and default tags
  - allowed model aliases (glob)
  - RPM / TPM limits
  - **budgets** (daily / monthly USD, hard or soft) and expiry
  - permission flags for per-request overrides
- **Admin auth:** an admin token at bootstrap, then dashboard users with password + optional OIDC SSO (free).
- **Rate limits:** in-memory token bucket for a single node; **Redis** backend (optional) for multiple nodes.
- Budgets are checked against a running counter in memory that is reconciled to the DB every N seconds, so the hot path never waits on the DB.
- Comparisons are constant-time. Startup **refuses** to run with default or empty secrets.

## 6. Usage history (the "permanent house")

**Hot path never touches the DB.** Each finished request produces a `UsageRecord`, which goes into a bounded channel. A batch writer flushes it to Postgres with `COPY` every 500 ms or 1000 rows. If the channel is full, records spill to a local append-only file that gets replayed later, and a metric counts it. **No usage is ever silently lost.**

### `requests` table (Postgres, partitioned by month)

| column | notes |
|---|---|
| `id` (uuid v7), `created_at` | time-ordered |
| `virtual_key_id`, `service`, `tags jsonb` | who |
| `requested_model`, `provider`, `upstream_model`, `provider_key_id` (key *label*, never the secret) | what served it |
| `attempts`, `fallback_chain jsonb` | every attempt: target, error class, latency |
| `status` (`ok`/`error`/`partial`/`cancelled`), `http_status`, `error_class`, `error_message` | outcome |
| `stream bool`, `ttft_ms`, `latency_ms`, `upstream_latency_ms`, `gateway_overhead_us` | speed |
| `prompt_tokens`, `completion_tokens`, `cached_tokens`, `reasoning_tokens` | tokens |
| `cost_usd numeric`, `cost_source` (`provider`/`catalog`/`estimate`) | money |
| `cache_hit bool`, `client_ip`, `user_agent` | misc |

- **Rollups:** a background job writes `usage_hourly` aggregates (by key, service, model, provider, tag). The dashboard reads those, so charts stay instant over years of data.
- **Prompt/response capture** is **off by default**. It can be turned on per key, stored in a separate table, with its own retention period (e.g. 14 days) and redaction hooks.
- **Retention:** raw rows N days (configurable), rollups forever. Old partitions are dropped in one step.
- **Export / sinks** *(later)*: ClickHouse, S3/Parquet, OTLP logs, webhooks.

### Cost
1. If the provider returns a cost (OpenRouter `usage.cost`), use it → `cost_source=provider`.
2. Otherwise use the pricing catalogue. It is synced from OpenRouter's `/models` and from a YAML price file we maintain; importing LiteLLM's price map is an option *after* checking its license.
3. Cached and reasoning tokens are priced separately when the provider reports them.

## 7. Dashboard (embedded, `go:embed`)
- **Overview:** spend today / 7d / 30d, requests, error rate, p50/p95 latency and TTFT, top models, top services
- **Usage explorer:** filter and group by key, service, tag, model, provider, time; export to CSV
- **Request log:** searchable; a detail view shows the attempt chain and timings
- **Providers:** health of each key (cooling / dead), circuit state, recent errors
- **Keys:** create / rotate / revoke virtual keys, budgets, limits
- **Routes:** view aliases and targets; editing comes later
- **Alerts** *(later)*: budget threshold, a key going dead, error-rate spike → webhook / Slack / email

Stack: Svelte or React + Vite, built in CI and embedded in the binary. No separate deploy.

## 8. Observability
- `log/slog` JSON logs. **Secrets are redacted by type** (`Secret` type with a `LogValue()` that redacts). **Keys never go in URLs** (Gemini uses the `x-goog-api-key` header).
- Prometheus metrics: requests, tokens, cost, latency/TTFT histograms, attempts, key states, circuit states, usage queue depth, dropped/spilled records.
- OpenTelemetry tracing (optional): one span per request, child span per attempt.

## 9. Performance design
- Stdlib `net/http` server (HTTP/1.1 + h2c) with a tuned upstream `http.Transport` per provider:
  - keep-alive
  - `MaxIdleConnsPerHost`
  - HTTP/2 to upstreams that support it
- **Raw-body passthrough** for OpenAI-compatible → OpenAI-compatible. Only `model`, `stream` and `stream_options` are read; the alias is rewritten with a targeted JSON edit (`sjson`/`gjson`), not a full decode/encode.
- `sync.Pool` for buffers. Streaming uses `http.Flusher` with no extra copies.
- Benchmarks are part of CI: a fake upstream plus `vegeta`/`k6`. Results go in the README.
- Why net/http and not fasthttp: correct streaming and HTTP/2, plus ecosystem compatibility. Overhead is still microseconds. We can revisit if benchmarks say so.

## 10. Repo layout

```
cmd/roundhouse/         main: serve / check / keygen / healthcheck, wiring, graceful shutdown
internal/config/        YAML + env interpolation + validation + hot reload (SIGHUP / fsnotify)
internal/server/        HTTP server, middleware (request id, auth, limits, recovery)
internal/api/openai/    inbound OpenAI handlers + types
internal/api/anthropic/ inbound /v1/messages
internal/router/        aliases, strategies, attempt loop, commit-point streaming
internal/provider/      interface, error classes
  openaicompat/ azure/ anthropic/ bedrock/
internal/keys/          provider key pools, cooldowns, circuit breakers
internal/auth/          virtual keys, admin auth, OIDC
internal/ratelimit/     memory + redis token buckets, budgets
internal/usage/         record builder, async batch writer, spill file, rollups
internal/pricing/       catalogue, OpenRouter sync, cost calculator
internal/sse/           robust SSE reader/writer
internal/store/         Postgres (pgx + sqlc), migrations (goose)
internal/admin/         admin REST API (OpenAPI spec)
internal/metrics/       Prometheus, OTel
web/                    dashboard source → embedded build
migrations/             SQL
Dockerfile              distroless static image (repo root)
deploy/                 docker-compose (gateway + postgres + volume), Coolify notes, Helm (later)
docs/                   config reference, provider guides, architecture
test/                   fake upstream server, integration + chaos tests, load tests
```

Dependencies are kept small and pinned: `pgx`, `sqlc` (codegen), `goose`, `gjson`/`sjson`, `aws-sdk-go-v2` (bedrock only), `prometheus/client_golang`, `otel`, `go-redis` (optional), `yaml.v3`.

## 11. Quality & supply-chain security
- **Tests:**
  - unit tests for each translator, with golden files
  - a **fake upstream server** that can be scripted to return 429, 401, 500, slow TTFT, mid-stream drops and malformed SSE
  - integration tests for every failover path
  - `-race` always
  - fuzz tests for the SSE parser and the JSON rewriting
- **CI (GitHub Actions):**
  - every action **pinned by commit SHA**
  - `go vet`, `staticcheck`, `golangci-lint`, `govulncheck`
  - tests and benchmark smoke run on every PR
- **Releases:**
  - built with `goreleaser`; builds reproducible from the source
  - SBOM, **cosign-signed** binaries and images
  - publishing only from protected tags, with 2FA required for maintainers
- Dependabot/Renovate with a review gate. `SECURITY.md` with a disclosure process.

## 12. Milestones

| # | Milestone | Done when |
|---|---|---|
| **M0** | Skeleton | Repo, CI, config + validation, server, `/healthz`, virtual keys from config, OpenRouter passthrough working for stream + non-stream, OpenAI-format errors, Dockerfile |
| **M1** | Reliability | Key pools + cooldowns + dead keys, error classes, fallback chains, circuit breakers, commit-point stream failover, timeouts. Chaos tests green. |
| **M2** | Usage history | Postgres + migrations, async batch writer + spill file, cost (OpenRouter cost + catalogue sync), `usage_hourly` rollups, `/metrics`, admin usage API |
| **M3** | Keys & limits | Virtual keys in DB, admin API, RPM/TPM limits, budgets, model allow-lists |
| **M4** | Dashboard | Overview, explorer, request log, providers, keys |
| **M5** | More providers & APIs | Anthropic native, **Bedrock (Converse)**, Azure, Gemini-compat preset, `/v1/messages` inbound, embeddings, Responses passthrough |
| **M6** | Extras | Exact-match cache (→ semantic later), OTel, Redis multi-node, ClickHouse sink, alerts, MCP gateway, guardrail hooks |
| **M7** | Open-source launch | Name, docs site, examples, benchmarks published, CONTRIBUTING, SECURITY, Apache-2.0, signed v1.0.0 |

M0–M3 is the point where it can **replace the current Python gateway** for our services.

## 13. Migrating our services
- Same OpenAI-compatible API, so services only change `base_url` and the key.
- Each service gets its own virtual key, so usage is split by service from day one.
- Old model names (`gemini-2.5-flash`, `deepseek/deepseek-v4-flash`, …) are kept as aliases.
- Run in **shadow mode** first: point one low-risk service at it, compare against the old gateway, then switch the rest.

## 14. Decisions (settled 2026-12-11)
1. **Name:** Roundhouse. Module `github.com/drk1rd/roundhouse`, image `ghcr.io/drk1rd/roundhouse`, CLI `roundhouse` (alias `rh`), env prefix `ROUNDHOUSE_`.
2. **Single node first**, with in-memory limits and Redis behind an interface for later.
3. **Prompt/response bodies are not stored by default.** Storage can be turned on per key.
4. **Bedrock auth:** IAM role first, with env, profile and static keys as fallbacks.
5. **Dashboard:** Svelte, because it is smaller to embed in the binary.
6. **Postgres** runs as a Coolify service with a persistent volume.
