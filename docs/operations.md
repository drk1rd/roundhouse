# Operations

## Console

Open the gateway's address in a browser and sign in with single sign-on
(if `server.sso` is set) or `server.admin_token`. The console is built into
the binary. What each person can do depends on their
[role](configuration.md#single-sign-on).

| Page | |
|---|---|
| Overview | Spend, requests, error rate, fallback rate, latency and tokens against the previous period; spend and requests over time; top applications, models and providers; recent failovers |
| Usage and cost | Totals grouped by any mix of application, model, provider, upstream model, hour or day; split by a tag; CSV export |
| Request log | Every request with filters. Open one to see each attempt, skipped targets and why, and, with payload logging on, the prompt and response as a conversation or raw JSON. |
| Provider health | Each provider key's state, requests in flight and last error, and each model's circuit. Refreshed every 10 seconds. |
| Providers | Add providers and keys, test keys, see which models use each provider. No restart. |
| Models | Create model names and their ordered targets, strategies, timeouts and caching. No restart. |
| MCP servers | Add MCP servers and their credentials, see their tools and connection state. See [MCP gateway](mcp.md). |
| Applications | One entry per application or tenant: its key, how it connects (shared URL, private URL with key, private URL only), allowed models and MCP tools, limits, budgets and spend. Create, edit, rotate and revoke. |
| Audit log | Who changed what, and every sign-in. Admins only. |

The admin token is kept only in the browser tab's session storage; an SSO
session is an HttpOnly cookie. Pages are
served with a strict Content-Security-Policy and load nothing from other
origins. Set `server.dashboard: false` to turn the console off and keep the
admin API.

## Metrics

`GET /metrics` serves Prometheus metrics when `server.metrics_token` is set.

```yaml
scrape_configs:
  - job_name: roundhouse
    authorization: { credentials: "<metrics token>" }
    static_configs: [ { targets: [ "roundhouse:8080" ] } ]
```

| Metric | Labels | |
|---|---|---|
| `roundhouse_requests_total` | key, route, provider, status | Requests by outcome |
| `roundhouse_attempts_total` | route, provider, result | Upstream calls by result class |
| `roundhouse_tokens_total` | key, route, provider, type | Prompt, completion, cached and reasoning tokens |
| `roundhouse_cost_usd_total` | key, route, provider | Spend |
| `roundhouse_request_duration_seconds` | route, provider, stream | Latency histogram |
| `roundhouse_ttft_seconds` | route, provider | Time to first token histogram (streams) |
| `roundhouse_provider_key_state` | provider, key, state | 1 for the current state: healthy, cooling or dead (parked) |
| `roundhouse_provider_key_in_flight` | provider, key | Requests in flight |
| `roundhouse_circuit_open` | provider, model | 1 while a circuit is open or half-open |
| `roundhouse_cache_hits_total`, `_misses_total`, `_evictions_total`, `_entries`, `_bytes` | | Response cache |
| `roundhouse_guardrail_actions_total` | rule, action | Blocks and redactions |
| `roundhouse_usage_queue_depth`, `_written_total`, `_spilled_total`, `_replayed_total`, `_lost_total`, `_failed_batches_total` | | Usage writer |
| `roundhouse_export_written_total`, `_dropped_total` | sink | ClickHouse export |

Useful alerts beyond the built-in ones:

```promql
# Usage records are being lost
increase(roundhouse_usage_lost_total[10m]) > 0
# More than 5% of requests failed after every fallback
sum(rate(roundhouse_requests_total{status="error"}[5m])) / sum(rate(roundhouse_requests_total[5m])) > 0.05
```

## Alerts

Roundhouse posts alerts to Slack incoming webhooks, or as JSON to any URL.

| Event | When |
|---|---|
| `key_parked`, `key_recovered` | A provider rejected a key (401, 403 or 402) and traffic moved off it; it works again |
| `circuit_open`, `circuit_closed` | A model kept failing and traffic is skipping it; it recovered |
| `budget_threshold` | A key crossed a share of its daily or monthly budget (80% and 100% by default) |
| `error_spike` | A model's error rate after all fallbacks crossed the threshold |
| `usage_spilling`, `usage_lost` | Postgres is unreachable and usage is going to disk; records could not be stored at all |
| `spend_spike` | An application's last hour cost at least 3 times its usual hour (the average of the previous 7 days) and at least $1. Checked every 10 minutes. |
| `budget_forecast` | An application, team or customer is on track to exceed its monthly budget at the last 7 days' pace; says when it runs out. At most once a day each. |

Each alert (event and subject) is sent at most once per `alerts.cooldown`.
Every alert is also logged. Webhook URLs are treated as secrets.

## Forecasts

The **Overview** page shows each application's, team's and customer's spend
so far this month, its average daily spend over the last 7 days, the
projected month-end total at that pace, and its monthly budget: over
budget, with the day it runs out, or the share of the budget it will use.
The same data is at `GET /admin/api/forecast`.

## Tracing

Set `tracing.endpoint` to an OTLP/HTTP collector (Jaeger, Tempo, Honeycomb,
Grafana Cloud and others).

- Every model request is a span with the key, tags, model, the provider and
  model that served it, status, tokens, cost and time to first token.
- Each upstream attempt is a child span. Skipped targets are span events.
- A client's `traceparent` is continued.
- Prompt and response text is never put on spans.

## Logs

JSON on stdout. With `usage.log_requests` on, each request is one line with
its id, key, model, provider, status, tokens, cost and latency. Provider
keys, virtual keys and webhook URLs never appear in logs.

## ClickHouse

Set `clickhouse.url` to send a copy of every request record to ClickHouse
for analytics alongside Postgres. Postgres stays the system of record:
budgets and the console read from it.

- At startup Roundhouse creates the table if it does not exist: a
  MergeTree partitioned by month and ordered by key and time.
- Records are inserted in batches of up to 1000, or every second, as
  `JSONEachRow` over HTTP.
- The export never blocks requests. If ClickHouse is down or slow, its
  queue fills and records are dropped from the export (they stay in
  Postgres). Drops are counted in `roundhouse_export_dropped_total`.

```sql
SELECT virtual_key, sum(cost_usd) AS spend
FROM roundhouse_requests
WHERE created_at > now() - INTERVAL 30 DAY
GROUP BY virtual_key ORDER BY spend DESC;
```

## When Postgres is unavailable

Requests keep working. Usage records wait in memory, then in spill files
under `usage.spill_dir`, and are written when Postgres returns. A
`usage_spilling` alert is sent. Keys created at runtime stay usable from the
in-memory snapshot. Budgets keep counting in memory and are reconciled once
the database is back.

## Shutdown

On SIGTERM, `/readyz` starts returning 503 so load balancers stop sending
traffic. In-flight requests and streams get `server.shutdown_timeout` to
finish, then queued usage records are flushed.
