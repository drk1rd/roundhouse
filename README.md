# Roundhouse

**One gateway for every LLM call your organization makes.**

Roundhouse is a self-hosted, OpenAI-compatible LLM gateway written in Go. Put
all your provider keys into it, give each of your applications its own key,
and route any model name to any provider, with automatic failover.

> In a railway roundhouse, every engine comes home to one central building,
> and its turntable sends each one out on whichever track it needs.

> **Status: early development (milestone M5).** OpenAI, Anthropic, Azure
> and Bedrock upstreams; OpenAI chat, embeddings and Responses, plus the
> Anthropic Messages API for Claude Code; routing strategies and failover
> across keys, models, providers and formats; usage history, cost,
> metrics, per-application keys with limits and budgets, and a built-in
> dashboard. See [the plan](docs/PLAN.md).

## Why

- **Any model, any provider, one API.** Applications call `POST /v1/chat/completions`
  with a model name such as `smart`, `fast` or `openrouter/anthropic/claude-sonnet-4.5`.
  Roundhouse decides which provider and key serve it.
- **It doesn't go down when a provider does.**
  - A key that is rate limited or rejected moves the request to the next key.
  - A provider that errors or times out moves it to the next target.
  - A prompt too long for one model goes to a model with a larger window.
  - Streams fail over too, as long as the first token hasn't been sent yet.
- **You know who used what.** Every application gets its own virtual key. Each
  request is recorded with the key, model, provider, fallback chain, tokens,
  cost and latency.
- **Fast and small.** One static binary in a distroless image. Request bodies
  pass through as raw bytes.
- **Open.** Apache-2.0, with nothing held back for a paid tier.

## Quick start

```bash
go install github.com/drk1rd/roundhouse/cmd/roundhouse@latest
cp roundhouse.example.yaml roundhouse.yaml           # edit providers and models
roundhouse keygen -name my-app                       # prints a key and its hash
export OPENROUTER_API_KEY=sk-or-...                  # plus any others your config uses
roundhouse check && roundhouse
```

Then point any OpenAI SDK at it:

```python
from openai import OpenAI
client = OpenAI(base_url="http://localhost:8080/v1", api_key="rh-live_...")
client.chat.completions.create(model="smart", messages=[{"role": "user", "content": "Hi"}])
```

With Docker Compose (including Coolify):

```bash
cp roundhouse.example.yaml deploy/roundhouse.yaml
cp deploy/.env.example deploy/.env
docker compose -f deploy/docker-compose.yml up -d
```

## Configuration in one minute

```yaml
providers:                       # your upstream accounts, each with a key pool
  openrouter:
    type: openai_compat
    base_url: https://openrouter.ai/api/v1
    keys: [ "${OPENROUTER_API_KEY}", "${OPENROUTER_API_KEY_2}" ]
  groq:
    type: openai_compat
    base_url: https://api.groq.com/openai/v1
    keys: [ "${GROQ_API_KEY}" ]

models:                          # the names your apps ask for
  fast:
    targets:                     # tried in order
      - { provider: groq, model: llama-3.3-70b-versatile }
      - { provider: openrouter, model: meta-llama/llama-3.3-70b-instruct }
  "openrouter/*":                # any OpenRouter model, passed straight through
    targets: [ { provider: openrouter, model: "$1" } ]

virtual_keys:                    # one per application
  - name: billing-service
    key_sha256: "${BILLING_KEY_SHA256}"
    models: [ "fast" ]
    tags: { team: payments }
```

The fully commented version is [`roundhouse.example.yaml`](roundhouse.example.yaml).

| Provider `type` | Covers |
|---|---|
| `openai_compat` | Anything with an OpenAI-compatible API: OpenRouter, OpenAI, Gemini (`/v1beta/openai`), Groq, Together, DeepSeek, Mistral, xAI, vLLM, Ollama, LM Studio… |
| `anthropic` | The Anthropic API. OpenAI-format requests are translated; `/v1/messages` passes through untouched. |
| `azure_openai` | Azure OpenAI; target models are deployment names, the key goes in `api-key`. |
| `bedrock` | Amazon Bedrock through the Converse API (Claude, Llama, Mistral, Nova…), signed with SigV4. Credentials from the IAM role (default), environment, a profile or static keys. |

Any client format can be served by any provider, so one model name can fail
over from Anthropic to OpenRouter to Azure. The client never sees a different
format.

## How failover works

Each model name has a **strategy** that picks the order of its targets:

| Strategy | Order |
|---|---|
| `fallback` (default) | As written in the config |
| `weighted` | Random, in proportion to `weight` (`weight: 0` = only as a fallback) |
| `lowest_latency` | Fastest first, by measured time to first token (streams) or latency. New targets are tried first so they get measured, and now and then a random one goes first so a slow target gets re-measured. |

Failover then walks the rest of the list:

| Upstream result | What Roundhouse does |
|---|---|
| 429 rate limited | That key rests: `Retry-After` if sent, otherwise 1s, 2s, 4s… up to 2 min. Try another key. |
| 401/403 bad key, 402 out of credit | That key is **parked** for 10 min, then one request probes it. Try another key. |
| 5xx | Retry once after a short jittered wait (preferring another key), then go to the next target |
| Timeout or connection error | Go to the next target |
| Prompt too long for the model | Go to a target with a larger `context_window` |
| Any other 4xx | Return it to the client, in OpenAI error format |

Within a provider, each request goes to the usable key with the fewest
requests in flight.

**Circuit breakers.** Each (provider, model) has a breaker. By default it
opens when at least half of 5+ requests in the last minute failed with a
5xx, timeout or connection error. While it is open, the target is skipped
without being called. After 30s, one request probes it: success closes the
breaker, failure doubles the wait (up to 5 min).

Targets are also skipped when:
- all their keys are resting
- the prompt clearly exceeds their `context_window`

Skipped targets appear in the request's attempt chain with the reason. If
every target was skipped, one is still tried, because a guess about health
or size shouldn't fail a request that might have worked. If every key is
resting, the client gets a 429 with `Retry-After` set to when the first key
is back.

**Streams:** Roundhouse waits for the upstream's first event before sending
anything to the client. Until then a failure is invisible, and the next
target is tried. If a stream breaks after it has started, the client gets an
SSE error event and the request is recorded as `partial`. Token usage is
always collected from streams (`include_usage` is added for you). The usage
chunk is passed on only if the client asked for it.

**Timeouts** are set per model:
- `ttft`: time to the first token
- `idle`: longest gap between tokens
- `total`: the whole request, across all attempts

Each request also has an attempt budget (`retry.max_attempts`).

## Dashboard

Open the gateway's address in a browser and sign in with the admin token
(`server.admin_token`). It is built into the binary, so there is nothing
else to deploy.

| Page | What it shows |
|---|---|
| Overview | Spend, requests, error and fallback rates, latency, tokens; requests and spend over time; top applications and models |
| Usage | Totals grouped by any mix of key, model, provider, upstream model, hour or day; split by a tag; CSV export |
| Requests | The request log with filters; open one to see every attempt, including skipped targets and why |
| Providers | Each provider key's state (healthy / cooling / dead) and each model's circuit, refreshed every 10 seconds |
| Keys | Every key with today's and this month's spend against its budgets; create, edit, rotate and revoke |

The token is kept only in the browser tab (`sessionStorage`). Pages are
served with a strict Content-Security-Policy. Set `server.dashboard: false`
to turn the dashboard off.

## Response cache

Turn it on per model with `cache: { ttl: 1h }`. Identical non-streaming
requests (chat, embeddings, messages) within the TTL are answered from
memory: no provider call, no tokens, no cost. By default each virtual key
has its own cache, so applications never see each other's answers;
`scope: global` shares them. Responses say `X-Gateway-Cache: hit` or `miss`.
Clients can send `X-Gateway-Cache: no-store` to skip the cache, or
`refresh` to fetch a fresh answer and store it. Hits are recorded in usage
history (`cache_hit`). Size is bounded by `cache.max_bytes` (default 256 MiB).

## Alerts

Roundhouse posts to Slack incoming webhooks, or as JSON to any URL, when:

| Event | When |
|---|---|
| `key_parked` / `key_recovered` | A provider rejected a key (401/403/402) and traffic moved off it / it works again |
| `circuit_open` / `circuit_closed` | A model kept failing and traffic is skipping it / it recovered |
| `budget_threshold` | A virtual key crossed 80% or 100% of its daily or monthly budget (configurable) |
| `error_spike` | A model's error rate, after all fallbacks, crossed a threshold |
| `usage_spilling` / `usage_lost` | Postgres is unreachable and usage is going to disk / records could not be stored at all |

Each alert is sent at most once per cooldown (default 30 minutes), and
every alert is also logged. Webhook URLs are treated as secrets.

## Tracing

Set `tracing.endpoint` to an OTLP/HTTP collector (Jaeger, Tempo,
Honeycomb, Grafana Cloud…) and every model request becomes a span:
- It records the key, tags, model, the provider and model that served it,
  status, tokens, cost and time to first token.
- Each upstream attempt is a child span, and skipped targets appear as events.
- A client's `traceparent` header is continued.

Prompt and response text is never put on spans.

## Keys, limits and budgets

Each application gets its own **virtual key** (`rh-live_...`). A key can be
limited to certain models, carry tags (e.g. `team=payments`) that are
attached to all its usage, and have:

| Limit | What happens when it is reached |
|---|---|
| `rpm`, `tpm` (requests / tokens per minute) | `429 rate_limit_error` with `Retry-After`. Responses carry `x-ratelimit-*` headers. |
| `daily_budget_usd`, `monthly_budget_usd` (UTC) | `budget_mode: hard` (default): `429 insufficient_quota` until the period resets. `soft`: allowed, with an `X-Gateway-Budget-Warning` header. |

Refused requests are recorded too, so you can see which applications hit
their limits.

Keys live in the config file, or in the database where they are managed
through the admin API without a restart:

```bash
# Create (the secret is returned once)
curl -X POST -H "Authorization: Bearer $ADMIN" localhost:8080/admin/api/keys \
  -d '{"name":"billing-service","models":["smart"],"tags":{"team":"payments"},"rpm":600,"daily_budget_usd":50}'
# List every key with today's and this month's spend
curl -H "Authorization: Bearer $ADMIN" localhost:8080/admin/api/keys
# Change limits
curl -X PATCH -H "Authorization: Bearer $ADMIN" localhost:8080/admin/api/keys/billing-service -d '{"rpm":1200}'
# Rotate; the old secret keeps working for 24h
curl -X POST -H "Authorization: Bearer $ADMIN" localhost:8080/admin/api/keys/billing-service/rotate -d '{"grace_period":"24h"}'
# Revoke
curl -X DELETE -H "Authorization: Bearer $ADMIN" localhost:8080/admin/api/keys/billing-service
```

Limits and budgets are checked in memory, so they add no database round
trip. Budgets are seeded from usage history at startup and reconciled every
minute. With several instances, Redis keeps limits and budgets shared (see
below).

## Running more than one instance

One instance handles a lot of traffic. To run several (for redundancy or
behind a load balancer), point them all at the same Postgres and set
`redis.url`. Then:
- **Rate limits** are counted in Redis, atomically, using Redis's clock.
- **Budgets** are synced through Redis every second.
- **The response cache** lives in Redis.
- **Key changes** made on one instance reach the others immediately.

Provider key cooldowns and circuit breakers stay per instance, and each
instance learns about a bad key or model on its own. If Redis becomes
unreachable, requests keep flowing: limits let them through, the cache
misses, and each instance falls back to its own budget counts.

## Moving services onto Roundhouse

Services that already call an OpenAI-compatible API only change their base
URL and key:

1. Add the model names they use today as aliases under `models`, so nothing
   in the services has to change.
2. Give each service its own virtual key. Usage is then split by service
   from day one.
3. Move one low-risk service first and compare, then the rest.

## Usage history and cost

Set `database.url` and every request is stored in Postgres with:
- its key and tags
- the requested model, and the provider, model and key that served it
- the full attempt chain, including skipped targets and why
- status, tokens (prompt, completion, cached, reasoning) and cost
- latency and time to first token

Raw rows are partitioned by month and kept for `usage.retention`. Hourly
totals are kept forever, so reports over years stay fast.

- **Storage never slows down requests.** Records are written in batches in
  the background.
- **Usage is not lost when Postgres has problems.** If the database is slow
  or down (even at startup), records go to a spill file on disk and are
  written once it is back. Replays are idempotent, so nothing is counted
  twice.
- **Cost:**
  - The provider's own figure is used when it reports one (OpenRouter's `usage.cost`).
  - Otherwise the price catalogue is used. It is synced from OpenRouter's
    `/models` every 6 hours (prices and context windows), plus any `prices`
    you set per provider.
  - The catalogue also powers the `lowest_cost` strategy.

Ask the admin API who used what:

```bash
# Spend and tokens per application and provider, last 7 days
curl -H "Authorization: Bearer $ADMIN" "localhost:8080/admin/api/usage?group_by=key,provider"
# Daily cost per model for one app
curl -H "Authorization: Bearer $ADMIN" "localhost:8080/admin/api/usage?group_by=day,model&key=billing-service&from=2026-12-01"
# Spend per team (from tags)
curl -H "Authorization: Bearer $ADMIN" "localhost:8080/admin/api/usage/tags?tag=team"
# Recent requests that needed a fallback, with their attempt chains
curl -H "Authorization: Bearer $ADMIN" "localhost:8080/admin/api/requests?fallback=true&limit=20"
```

## API

| Endpoint | |
|---|---|
| `POST /v1/chat/completions` | Streaming and non-streaming; unknown fields pass through untouched |
| `POST /v1/messages` | Anthropic Messages format, streaming and non-streaming, for Claude Code and Anthropic SDKs (see below) |
| `POST /v1/messages/count_tokens` | A local estimate (no upstream call) |
| `POST /v1/embeddings` | Passed to providers that offer embeddings; others are skipped |
| `POST /v1/responses` | OpenAI Responses API, passed through to providers that offer it; others are skipped |
| `GET /v1/models` | The model names this key may use |
| `GET /healthz`, `GET /readyz` | Liveness and readiness (readiness turns off while draining) |
| `GET/POST /admin/api/keys`, `GET/PATCH/DELETE /admin/api/keys/{name}`, `POST /admin/api/keys/{name}/rotate` | Manage virtual keys (see above) |
| `GET /admin/api/providers` | Every key's state (healthy/cooling/dead), in-flight count and last error, plus every target's circuit state and latency |
| `GET /admin/api/usage` | Totals: requests, errors, fallbacks, tokens, cost, average latency and TTFT. `group_by` any of `key,model,provider,upstream_model,hour,day`; filter with `key`, `model`, `provider`, `from`, `to` |
| `GET /admin/api/usage/tags?tag=team` | Totals per tag value (add `group_by=key` to split by application) |
| `GET /admin/api/requests` | Request log, newest first. Filters: `key`, `model`, `provider`, `status`, `error_class`, `tag=k:v`, `fallback=true`, `since`, `before`; page with `next_before` |
| `GET /admin/api/requests/{id}` | One request with its full attempt chain (the id is the `X-Request-Id` response header) |
| `GET /metrics` | Prometheus metrics (needs `server.metrics_token`): requests, tokens, cost, latency and TTFT histograms, attempts by result, key and circuit state, usage queue and spill counters |

The admin endpoints need `server.admin_token`; the usage endpoints also need a database.

Request headers:
- `Authorization: Bearer rh-live_...` (or `x-api-key`)
- `X-Gateway-Tags: feature=summarize,env=prod` (tags set on the key always win)

Response headers:
- `X-Request-Id`
- `X-Gateway-Provider`
- `X-Gateway-Upstream-Model`
- `X-Gateway-Attempts`
- `X-Gateway-Cost-USD` (non-stream, when the provider reports cost)

Errors always use the OpenAI shape: `{"error":{"message","type","param","code"}}`.

## Claude Code and Anthropic SDKs

Point them at Roundhouse with a virtual key:

```bash
export ANTHROPIC_BASE_URL=http://localhost:8080
export ANTHROPIC_AUTH_TOKEN=rh-live_...
```

Model names resolve through `models` as usual, so `claude-sonnet-4-5` can be
an alias that fails over from Anthropic to Bedrock or OpenRouter.

- **To an `anthropic` provider:** requests pass through unchanged, including
  prompt caching, extended thinking and `anthropic-beta` flags.
- **To any other provider:** requests are translated to OpenAI chat and back.
  Text, images, PDFs, tools and tool results, streaming and usage carry over.
  Thinking blocks and `cache_control` are dropped, and Anthropic server tools
  (such as web search) are refused.

## Security

- Virtual keys are stored only as SHA-256 hashes.
- Provider keys are sent only in request headers, never in URLs, and are
  redacted from logs by type.
- Startup fails if a referenced secret is missing or empty.
- To report a vulnerability, see [SECURITY.md](SECURITY.md).

## Development

```bash
# Dashboard: build once so the binary embeds it (or `npm run dev` for hot
# reload against a gateway on :8080)
(cd web && npm ci && npm run build)
go test -race ./...
# Database tests run when this points at a throwaway Postgres (each test
# uses its own schema):
export ROUNDHOUSE_TEST_DATABASE_URL=postgres://postgres:test@localhost:5432/roundhouse?sslmode=disable
go test ./internal/sse -run='^$' -fuzz=FuzzReader -fuzztime=30s
```

`test/fakeupstream` is a scriptable fake provider. It can return 429/401/5xx
errors, delay the first token, drop a stream partway through, or hang, and
the failover tests use it for every path.

## License

[Apache-2.0](LICENSE)
