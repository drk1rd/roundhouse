# API

## Model endpoints

Authenticate with a virtual key: `Authorization: Bearer rh-live_...`, or
`x-api-key: rh-live_...` for Anthropic clients.

| Endpoint | |
|---|---|
| `POST /v1/chat/completions` | OpenAI chat, streaming and non-streaming. Unknown fields pass through. |
| `POST /v1/messages` | Anthropic Messages, streaming and non-streaming. |
| `POST /v1/messages/count_tokens` | A local estimate. No upstream call. |
| `POST /v1/embeddings` | Sent to providers that offer embeddings. Others are skipped. |
| `POST /v1/responses` | OpenAI Responses API, sent to providers that offer it. Others are skipped. |
| `GET /v1/models` | The model names this key may use. |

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
