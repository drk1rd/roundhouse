# API

## Connecting applications

Each application (or tenant) can reach Roundhouse in one of three ways,
chosen per application in the console (Applications, then Connect) or with
`POST /admin/api/keys/{name}/endpoint`:

| Mode | Base URL | Credential |
|---|---|---|
| Shared URL with an API key (`off`, the default) | `https://llm.example.com/v1` | The application's key |
| Private URL with an API key (`url_and_key`) | `https://llm.example.com/e/rhe_.../v1` | The application's key. A key of another application is refused on this URL. |
| Private URL only (`url_only`) | `https://llm.example.com/e/rhe_.../v1` | None: the URL is the credential. For tools that cannot send headers. |

- Private URLs contain 192 random bits. Only their SHA-256 is stored, so the
  full URL is shown once, when it is made.
- Only the model endpoints are reachable under a private URL.
- Anthropic clients use the private URL without `/v1` as their base URL.
- Whatever the mode, requests are counted against the application, with its
  limits, budgets, tags and allowed models.

```bash
# Give an application a private URL that also needs its key
curl -X POST -H "Authorization: Bearer $ADMIN" https://llm.example.com/admin/api/keys/acme-corp/endpoint \
  -d '{"mode":"url_and_key"}'
# -> {"endpoint_path": "/e/rhe_.../v1", ...}  (shown once)

# Switch to URL only (same URL), make a new URL, or remove it
-d '{"mode":"url_only"}'
-d '{"mode":"url_only","regenerate":true}'
-d '{"mode":"off"}'
```

## Model endpoints

Authenticate with a virtual key: `Authorization: Bearer rh-live_...`, or
`x-api-key: rh-live_...` for Anthropic clients. With a private URL, send the
same requests to `/e/rhe_.../v1/...`.

| Endpoint | |
|---|---|
| `POST /v1/chat/completions` | OpenAI chat, streaming and non-streaming. Unknown fields pass through. |
| `POST /v1/messages` | Anthropic Messages, streaming and non-streaming. |
| `POST /v1/messages/count_tokens` | A local estimate. No upstream call. |
| `POST /v1/embeddings` | Sent to providers that offer embeddings. Others are skipped. |
| `POST /v1/responses` | OpenAI Responses API, sent to providers that offer it. Others are skipped. |
| `GET /v1/models` | The model names this key may use. |
| `POST /v1/images/generations`, `POST /v1/images/edits` | Image generation and edits (multipart), sent to OpenAI-compatible providers, with failover. |
| `POST /v1/audio/speech` | Text to speech; the audio is returned as the provider sent it. |
| `POST /v1/audio/transcriptions`, `POST /v1/audio/translations` | Speech to text (multipart uploads). The `model` field is rewritten for each target, so failover works. |
| `POST /v1/rerank` | Reranking (Cohere, Jina, vLLM and other `/rerank` APIs). |
| `/v1/files`, `/v1/batches` | The OpenAI Files and Batch APIs. See [batches](#files-and-batches). |
| `POST /mcp` | The [MCP gateway](mcp.md). |

Images, audio and rerank are routed by model name with the same failover,
limits, budgets and recording as chat. Tokens are taken from the usage the
provider reports (input and output tokens for images and newer audio
models, billed search units for Cohere rerank); set `prices` on the
provider for endpoints the price catalogue does not cover.

### Files and batches

```yaml
batches:
  provider: openai     # the provider account that holds files and batches
  discount: 0.5        # batch price factor (default 0.5)
```

`POST /v1/files` uploads to `batches.provider` (a key with
`allow_overrides` may pick another with `X-Gateway-Provider`), and the
gateway remembers which provider and key hold each file and batch, and
which application created it. Every later call (`GET /v1/files/{id}`,
`/content`, `DELETE`, `POST /v1/batches`, `GET /v1/batches/{id}`,
`/cancel`) goes to the same account, and an application only ever sees its
own files and batches; `GET /v1/files` and `GET /v1/batches` list them.

When a batch completes (seen by a client reading it, or by a check every
two minutes), Roundhouse reads its output file once and records the tokens
per model against the application, priced at `discount` times the normal
price. Batch spend counts toward budgets and shows in usage reports with
endpoint `batch`. Needs `database.url`.

### Request headers

| Header | |
|---|---|
| `X-Gateway-Tags: feature=summarize,env=prod` | Tags for this request. Tags set on the key win. |
| `X-Gateway-Cache: no-store` or `refresh` | Skip the response cache, or fetch a fresh answer and store it. |
| `X-Gateway-Route: anthropic/claude-sonnet-4-5` | Use only this target. It must be one of the model's configured targets. Needs `allow_overrides` on the key. |
| `X-Gateway-No-Fallback: true` | Try only the first target in strategy order. Needs `allow_overrides` on the key. |
| `traceparent` | Continue the client's trace. |

### Response headers

| Header | |
|---|---|
| `X-Request-Id` | The request's id, also used in the console and the admin API. |
| `X-Gateway-Provider`, `X-Gateway-Upstream-Model` | What served the request. |
| `X-Gateway-Attempts` | Upstream calls made. |
| `X-Gateway-Cost-USD` | Cost, when known at response time (non-streaming). |
| `X-Gateway-Cache` | `hit` or `miss` for models with caching. |
| `X-Gateway-Guardrails` | What a guardrail redacted, for example `redacted: pii/email=1`. |
| `X-Gateway-Budget-Warning` | The key is over a soft budget. |
| `x-ratelimit-*` | Remaining requests and tokens for keys with limits. |

### Errors

Errors use the OpenAI shape on OpenAI endpoints and the Anthropic shape on
`/v1/messages`:

```json
{"error": {"message": "...", "type": "rate_limit_error", "param": null, "code": "rate_limited"}}
```

| Status | Type / code | When |
|---|---|---|
| 400 | `invalid_request_error` | Bad request, unknown route target, or `guardrail_blocked` |
| 401 | `authentication_error` | Missing, unknown, expired or disabled key |
| 403 | `permission_error` | Model not allowed for this key, or `overrides_not_allowed` |
| 404 | `not_found_error` / `model_not_found` | No alias matches the model name |
| 429 | `rate_limit_error` | The key's `rpm` or `tpm` was reached, or every provider key is resting. `Retry-After` is set. |
| 429 | `insufficient_quota` | The key's hard budget is spent |
| 502, 503, 504 | `api_error` | Every target failed. The message names the last failure. |

A provider's 4xx that is the client's fault (a bad parameter, for example) is
returned as is, without failover.

## Admin API

All admin endpoints need `Authorization: Bearer <server.admin_token>`. The
usage and request endpoints also need a database.

### Keys

```bash
# Create. The secret is in the response, once.
curl -X POST -H "Authorization: Bearer $ADMIN" https://llm.example.com/admin/api/keys \
  -d '{"name":"billing-service","models":["smart"],"tags":{"team":"payments"},"rpm":600,"daily_budget_usd":50}'

# List, with today's and this month's spend
curl -H "Authorization: Bearer $ADMIN" https://llm.example.com/admin/api/keys

# Change limits
curl -X PATCH -H "Authorization: Bearer $ADMIN" https://llm.example.com/admin/api/keys/billing-service \
  -d '{"rpm":1200,"allow_overrides":true}'

# Rotate. The old secret keeps working for the grace period.
curl -X POST -H "Authorization: Bearer $ADMIN" https://llm.example.com/admin/api/keys/billing-service/rotate \
  -d '{"grace_period":"24h"}'

# Revoke
curl -X DELETE -H "Authorization: Bearer $ADMIN" https://llm.example.com/admin/api/keys/billing-service
```

Key fields: `name`, `models`, `tags`, `rpm`, `tpm`, `daily_budget_usd`,
`monthly_budget_usd`, `budget_mode`, `expires_at`, `disabled`,
`allow_overrides`. Keys defined in the config file are listed but read-only.

### Usage

`GET /admin/api/usage` returns totals: requests, errors, fallbacks, cache
hits, tokens, cost, average latency and time to first token.

| Parameter | |
|---|---|
| `group_by` | Any of `key`, `model`, `provider`, `upstream_model`, `hour`, `day` |
| `key`, `model`, `provider` | Filters |
| `from`, `to` | RFC 3339 times or dates. Default: the last 7 days. |

`GET /admin/api/usage/tags?tag=team` returns totals per tag value. Add
`group_by=key` to split them by application.

```bash
curl -H "Authorization: Bearer $ADMIN" "https://llm.example.com/admin/api/usage?group_by=key,provider"
curl -H "Authorization: Bearer $ADMIN" "https://llm.example.com/admin/api/usage?group_by=day,model&key=billing-service&from=2026-12-01"
```

### Requests

`GET /admin/api/requests` is the request log, newest first. Filters: `key`,
`model`, `provider`, `status`, `error_class`, `tag=k:v`, `fallback=true`,
`since`, `before` and `limit`. Page with the returned `next_before`.

`GET /admin/api/requests/{id}` returns one request with its full attempt
chain, skipped targets included.

### Providers and models

Providers and models added here are stored in the database and take effect
immediately, without a restart. Entries from the config file are listed
with `"source": "config"` and cannot be changed here.

| Endpoint | |
|---|---|
| `GET /admin/api/settings/providers` | Every provider with its settings, key labels and hints, and the models using it |
| `POST /admin/api/settings/providers` | Add a provider with its keys |
| `PUT /admin/api/settings/providers/{name}` | Change a provider's settings (keys are kept) |
| `DELETE /admin/api/settings/providers/{name}` | Remove a provider that no model uses |
| `POST /admin/api/settings/providers/{name}/keys` | Add a key: `{"label": "...", "value": "..."}` |
| `DELETE /admin/api/settings/providers/{name}/keys/{label}` | Remove a key |
| `POST /admin/api/settings/providers/{name}/test` | Check each key with a free read-only call, and list the provider's models |
| `POST /admin/api/settings/test-provider` | The same check before saving (body as for adding) |
| `GET /admin/api/settings/models` | Every model alias with its targets |
| `POST /admin/api/settings/models` | Add a model alias |
| `PUT /admin/api/settings/models/{alias}` | Replace a model alias's settings |
| `DELETE /admin/api/settings/models/{alias}` | Remove a model alias |

```bash
curl -X POST -H "Authorization: Bearer $ADMIN" https://llm.example.com/admin/api/settings/providers -d '{
  "name": "mistral", "type": "openai_compat", "base_url": "https://api.mistral.ai/v1",
  "keys": [{"label": "prod", "value": "..."}, {"label": "spare", "value": "..."}]
}'
curl -X POST -H "Authorization: Bearer $ADMIN" https://llm.example.com/admin/api/settings/models -d '{
  "alias": "docs-search", "strategy": "fallback",
  "targets": [{"provider": "mistral", "model": "mistral-large-latest"},
              {"provider": "openrouter", "model": "mistralai/mistral-large"}],
  "cache_ttl": "1h"
}'
```

Provider fields: `type`, `base_url`, `headers`, `api_version`, `max_tokens`,
`pricing_sync`, `prices`; for Bedrock `region`, `auth_mode`,
`auth_profile` and `aws` (`access_key_id`, `secret_access_key`). Model
fields: `strategy`, `targets` (`provider`, `model`, `weight`,
`context_window`), `max_attempts`, `ttft`, `idle`, `total`, `cache_ttl`,
`cache_scope`. A change that would make the configuration invalid is
refused with `400 invalid_configuration`. Adding keys needs
`server.secret_key`.

### Stored payloads

`GET /admin/api/requests/{id}/payload` returns the stored request and
response bodies when [payload logging](configuration.md#payloads) is on:

```json
{"request_id": "...", "created_at": "...", "request": "{...}", "response": "{...}",
 "request_truncated": false, "response_truncated": false}
```

It answers 404 with code `payload_logging_off` when the feature is off, and
`payload_not_stored` when this request was not covered.

### Providers

`GET /admin/api/providers` returns each provider key's state (healthy,
cooling down or parked), requests in flight and last error, and each
target's circuit state and measured latency.

## Health and metrics

| Endpoint | |
|---|---|
| `GET /healthz` | The process is up. |
| `GET /readyz` | Ready for traffic. Reports whether the database and Redis answer, and returns 503 while draining on shutdown. |
| `GET /metrics` | Prometheus metrics. Needs `server.metrics_token`. See [operations](operations.md#metrics). |
