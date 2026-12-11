# Architecture

Roundhouse is one Go binary. It holds no state that it cannot rebuild,
apart from usage records waiting to be written. Postgres is the system of
record for usage and for keys created at runtime. Redis is optional and
only shares state between instances.

```
applications                      Roundhouse                           providers
                       +--------------------------------+
 billing-service --->  | auth, limits, budgets          |  ---> anthropic
 support-bot     --->  | guardrails, cache              |  ---> bedrock-us
 Claude Code     --->  | route: alias -> ordered targets|  ---> openrouter
                       | call, fail over, stream        |  ---> azure
                       | record usage (async)           |
                       +--------------------------------+
                                |             |
                             Postgres       Redis (optional)
```

## A request, step by step

1. **Authenticate.** The key's SHA-256 is looked up in an in-memory snapshot
   of all keys, from the config file and the database. No database round
   trip.
2. **Resolve the model.** The alias, exact or wildcard, gives an ordered list
   of targets (provider plus upstream model).
3. **Check.** In order: is the model allowed for the key, do routing override
   headers apply, do guardrails block or redact, is the key within its
   `rpm`, `tpm` and budgets, and is there a cached answer.
4. **Order the targets** with the model's strategy.
5. **Call** the first usable target with the least busy usable key. On
   failure, apply the failover rules below and move on.
6. **Respond.** The response is converted to the client's format if the
   provider uses another one. Streams are relayed event by event.
7. **Record.** A usage record (key, tags, model, target, attempt chain,
   tokens, cost, latency, time to first token) goes onto a queue. A
   background writer batches records into Postgres.

## Strategies

| Strategy | Order of targets |
|---|---|
| `fallback` | As written in the config. |
| `weighted` | Random, in proportion to `weight`. `weight: 0` targets are used only as fallbacks. |
| `lowest_latency` | Fastest first, by measured time to first token for streams and total latency otherwise. New targets are tried first so they get measured, and now and then a random target goes first so a slow one gets measured again. |
| `lowest_cost` | Cheapest first for this request's estimated tokens, using the price catalogue. |
| `adaptive` | Best expected result first: measured latency, inflated by the recent error rate (a target failing 10% of attempts counts as three times slower). Unmeasured targets rank with the best so they get measured, and now and then a random target goes first. |

## Failover

| Upstream result | What Roundhouse does |
|---|---|
| 429 rate limited | That key rests: `Retry-After` if sent, otherwise 1s, 2s, 4s and so on, up to 2 minutes. Another key is tried. |
| 401, 403 (bad key), 402 (out of credit) | That key is parked for 10 minutes, then one request probes it. An alert is sent. Another key is tried. |
| 5xx | One retry after a short jittered wait, preferring another key, then the next target. |
| Timeout or connection error | The next target. |
| Prompt too long for the model | The next target with a larger `context_window`. |
| Refused by a content filter | Returned to the client with code `content_filter`. |
| Any other 4xx | Returned to the client: it is the request's fault, not the provider's. |
| A 2xx that is not valid JSON | Treated as a 5xx. |
| A 2xx that is empty, or not the JSON the request asked for | The next target, if the model lists it in `fail_over_on`. |

Within a provider, each request goes to the usable key with the fewest
requests in flight.

**Circuit breakers.** Each (provider, model) pair has a breaker. By default it
opens when at least half of five or more requests in the last minute failed
with a 5xx, timeout or connection error. While it is open, the target is
skipped without being called. After 30 seconds one request probes it.
Success closes the breaker. Failure doubles the wait, up to 5 minutes.

**Skipped targets.** A target is skipped when its circuit is open, all its
keys are resting, the prompt clearly exceeds its context window, or it
cannot serve the endpoint (embeddings on Anthropic, for example). Skips
appear in the attempt chain with the reason. If every target was skipped
for health or size, one is still tried, because a guess should not fail a
request that might have worked. If every key is resting, the client gets a
429 with `Retry-After` set to when the first key is back.

**Attempt budget.** `retry.max_attempts` caps upstream calls per request
across all targets and keys. `timeouts.total` caps the time.

**Retry budget.** Across requests, `reliability.retry_budget` caps the
calls beyond the first for each model name, by default to as many as there
were requests in the last ten seconds (and at least 10 a second). During an
outage that keeps upstream traffic at most about double, instead of
`max_attempts` times. A request stopped by the budget shows a
`retry_budget` skip in its attempt chain.

## Hedged requests

With `hedge` set on a model, Roundhouse calls the first target and, if it
has not answered by the hedge delay, calls the next target as well. For a
non-streaming request "answered" means the whole reply; for a stream it
means the first event, the same commit point used for failover. The first
good answer is sent to the client and the other call is cancelled. It
appears in the attempt chain as `hedge_lost` and does not count against the
key or the circuit.

`hedge: { after: auto }` waits 1.5 times the first target's average latency
(time to first token for streams), between 200ms and 10s, and 2s before
anything has been measured. Hedging trades some extra upstream calls for a
shorter tail: it helps most when a provider is occasionally slow rather
than down. Hedge calls count against `max_attempts` and the retry budget.

If the first target fails before the hedge is due, the request continues
through normal failover.

## Streams

Roundhouse waits for the upstream's first event before it sends anything to
the client. Until then a failure is invisible to the client, and the next
target is tried. After the first event the stream is committed: if it then
breaks, the client gets an SSE error event and the request is recorded as
`partial`.

Usage is always collected from streams. `stream_options.include_usage` is
added to OpenAI-format requests, and the usage chunk is passed on only if
the client asked for it.

## Request bodies

OpenAI-format requests sent to OpenAI-compatible providers are passed
through as raw bytes. Only the `model` field is rewritten, so fields
Roundhouse does not know about still reach the provider. Bodies are parsed
fully only for translation between formats, for guardrails and for the
cache key.

## Usage storage

- Records are written by a background writer in batches (`COPY` into a
  temporary table, then an idempotent insert), so storage never slows a
  request down.
- The `requests` table is partitioned by month. Old partitions are dropped
  after `usage.retention`.
- Hourly totals are kept in a rollup table forever, so long-range reports
  stay fast.
- If Postgres is slow or down, records go to a spill file on disk and are
  replayed when it returns. Replays are idempotent, so nothing is counted
  twice.

## Cost

1. The provider's own figure, when it reports one (OpenRouter's
   `usage.cost`).
2. Otherwise tokens multiplied by the price catalogue. The catalogue is
   synced from OpenRouter's public model list every 6 hours, together with
   context windows. Prices you set under a provider win.

Each record says which source its cost came from.

## Keys and limits

Virtual keys are stored as SHA-256 hashes. Config keys and database keys are
merged into one snapshot that is swapped atomically when keys change.
Limits use in-memory token buckets. Budgets are seeded from usage history at
startup and reconciled every minute. With Redis, limits are counted in
Redis with a Lua script using Redis's clock, budgets are synced through
Redis every second, and key changes are published to all instances.

## Packages

| Package | |
|---|---|
| `cmd/roundhouse` | CLI: `serve`, `check`, `keygen`, `healthcheck`, `version` |
| `internal/server` | Wiring, HTTP routes, health, console |
| `internal/proxy` | The request path: operations per endpoint, failover, streaming, cache |
| `internal/provider` | Provider adapters: `openaicompat`, `anthropic`, `bedrock` |
| `internal/translate` | OpenAI and Anthropic format translation |
| `internal/router` | Aliases, wildcards and strategies |
| `internal/keys`, `internal/health` | Provider key pools and circuit breakers |
| `internal/auth`, `internal/ratelimit`, `internal/budget` | Virtual keys, limits and budgets |
| `internal/guardrails` | Request checks |
| `internal/usage`, `internal/store` | Usage records and Postgres |
| `internal/export` | ClickHouse export |
| `internal/pricing` | Price catalogue |
| `internal/metrics`, `internal/tracing`, `internal/alerts` | Observability |
| `internal/shared` | Redis |
| `web` | The console (Svelte), embedded into the binary |
