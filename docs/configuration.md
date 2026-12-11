# Configuration

Roundhouse reads one YAML file, `roundhouse.yaml` by default. Set another
path with `-config` or `ROUNDHOUSE_CONFIG`. The fully commented example is
[`roundhouse.example.yaml`](../roundhouse.example.yaml).

```bash
roundhouse check -config roundhouse.yaml   # validate without starting
```

## Environment variables

Any value can reference the environment:

| Syntax | Meaning |
|---|---|
| `${NAME}` | Required. A missing or empty variable stops startup, so a forgotten secret never becomes an empty key. |
| `${NAME:-default}` | Optional, with a default (which may be empty). |
| `$${` | A literal `${`. |

### Secret managers

Any value can also come from a secret manager or a mounted file:

| Syntax | Reads |
|---|---|
| `${file:/run/secrets/openai}` | A file, trimmed (Docker and Kubernetes secrets). |
| `${vault:secret/openai#api_key}` | HashiCorp Vault KV v2 at `VAULT_ADDR`, with `VAULT_TOKEN` (or `VAULT_TOKEN_FILE`, and `VAULT_NAMESPACE`). |
| `${aws-sm:prod/openai#api_key}` | AWS Secrets Manager, with the default AWS credentials and region. |
| `${gcp-sm:projects/my-proj/secrets/openai}` | Google Secret Manager (latest version unless one is given), with the default Google credentials. |

`#field` picks a field when the secret is a JSON object. A reference that
cannot be read stops startup and the error says which one and why.

When the file uses any of these, Roundhouse reads them again every
`server.secrets_refresh` (default `5m`, `0` turns it off) and puts changed
provider keys and MCP server credentials into service without a restart:
rotate a key in the secret manager and the gateway follows. Providers whose
keys did not change keep their state (cooldowns, parked keys). Other
changes to the file still need a restart.

Durations are written as `500ms`, `30s`, `10m`, `6h` or `90d`.

## server

| Field | Default | |
|---|---|---|
| `listen` | `:8080` | Address to listen on. HTTP/1.1 and h2c. |
| `max_body_bytes` | 32 MiB | Largest request body accepted. |
| `shutdown_timeout` | `60s` | How long in-flight requests and streams get to finish on SIGTERM. |
| `trust_request_id` | `false` | Use the client's `X-Request-Id` as the trace id in logs. |
| `admin_token` | none | Turns on the admin API and the console, with the admin role. Use at least 32 random bytes (`openssl rand -hex 32`). |
| `dashboard` | `true` | Serve the console at `/` (needs `admin_token` or `sso`). |
| `metrics_token` | none | Turns on `GET /metrics`, protected by this bearer token. |
| `secret_key` | none | Encrypts provider keys added from the console. At least 32 random characters (`openssl rand -hex 32`). Keep it outside the database and do not change it once keys are stored. |
| `sso` | off | Sign in to the console with OpenID Connect. See below. |

### Single sign-on

```yaml
server:
  sso:
    issuer: https://accounts.google.com      # or Okta, Entra ID, Keycloak, Auth0, Dex...
    client_id: "${SSO_CLIENT_ID}"
    client_secret: "${SSO_CLIENT_SECRET}"
    redirect_url: https://llm.example.com/admin/sso/callback   # optional
    allowed_domains: [ example.com ]
    admins: [ "group:platform", "alice@example.com" ]
    operators: [ "*@sre.example.com" ]
    viewers: []
    default_role: viewer                     # or none to refuse everyone not listed
    session_ttl: 12h
```

Register `https://<gateway>/admin/sso/callback` as the redirect URI with
your identity provider. If `redirect_url` is not set, it is built from the
request's host. The flow is authorization code with PKCE; the ID token's
signature, audience, expiry and nonce are checked, and unverified email
addresses are refused.

Role lists hold email addresses or globs (`*@example.com`) and groups
(`group:name`, read from the `groups` claim, or `groups_claim`). The first
list a person matches decides the role:

| Role | Can |
|---|---|
| `viewer` | Read every page: overview, usage, request log (without stored prompts), provider health, settings. Change nothing. |
| `operator` | Also read stored prompts and responses, create, change, rotate and revoke applications, and test providers and MCP servers. |
| `admin` | Everything: providers, models, MCP servers, and the audit log. |

The admin token keeps working as the admin role, for automation and as a
way in if the identity provider is down; leave `admin_token` unset to allow
SSO only. Sessions are a signed, HttpOnly cookie (signed with
`secret_key`); changes are only accepted from the console's own origin.

### Audit log

Every change made through the admin API or the console, and every sign-in,
is recorded with who made it, their role, the action, the result, the
address it came from, and the request body with secrets (key values,
headers, tokens) removed. Admins read it under **Access, Audit log** or at
`GET /admin/api/audit?actor=&action=&before=`. It needs `database.url`;
without it, entries go to the process log only.

## Managing providers and models from the console

Providers and models can live in this file, in the database (added from the
console or the [settings API](api.md#providers-and-models)), or both.

- Database entries take effect at once on every instance, without a
  restart. Instances reload them every 30 seconds, and at once when Redis is
  configured.
- They need `database.url`, `server.admin_token` and `server.secret_key`.
- Provider keys are encrypted with AES-256-GCM under `server.secret_key`
  before they are stored, and are never shown again (the console shows a
  hint such as `sk-...4f2a`).
- Entries in this file are read-only in the console, and a database entry
  cannot reuse a name from the file.
- Every change is validated together with the rest of the configuration;
  a change that would leave a model pointing at a missing provider, or a
  provider without keys, is refused and nothing changes.
- With the console in use, `providers` and `models` in this file may be
  empty.

## log

`level`: `debug`, `info` (default), `warn` or `error`. Logs are JSON on
stdout. Provider keys, virtual keys and webhook URLs are redacted by type.

## providers

A provider is one upstream account with a pool of keys.

```yaml
providers:
  openrouter:
    type: openai_compat
    base_url: https://openrouter.ai/api/v1
    keys:
      - { label: main, value: "${OPENROUTER_API_KEY}" }
      - "${OPENROUTER_API_KEY_2}"          # label generated
    headers: { X-Title: "Roundhouse" }   # sent with every request
```

| Field | Applies to | |
|---|---|---|
| `type` | all | `openai_compat`, `anthropic`, `azure_openai` or `bedrock`. See [providers](providers.md). |
| `base_url` | all (optional for anthropic and bedrock) | The API root, for example `https://api.openai.com/v1`. |
| `keys` | all but bedrock | Strings or `{label, value}`. Labels appear in the console and logs instead of the key. |
| `headers` | all | Extra headers for every upstream request. |
| `timeouts.connect` | all | TCP and TLS connect timeout. Default `5s`. |
| `prices` | all | USD per million tokens by upstream model: `{input, output, cached_input}`. Overrides synced prices. |
| `pricing_sync` | all | `openrouter` or `none`. Defaults to `openrouter` for openrouter.ai URLs. |
| `api_version` | azure, anthropic | Azure `api-version` (default `2024-10-21`) or `anthropic-version` (default `2023-06-01`). |
| `max_tokens` | anthropic, bedrock | Sent when an OpenAI-format request sets no limit. Default 8192. |
| `region`, `auth` | bedrock | AWS region. `auth.mode` is `iam_role` (default), `env`, `profile` (with `auth.profile`) or `static` (with `access_key_id`, `secret_access_key` and an optional `session_token`). |

## models

The names your applications ask for. Each name maps to ordered targets.

```yaml
models:
  smart:
    strategy: fallback
    targets:
      - { provider: anthropic, model: claude-sonnet-4-5, context_window: 200000 }
      - { provider: openrouter, model: anthropic/claude-sonnet-4.5 }
    retry: { max_attempts: 4 }
    timeouts: { ttft: 30s, idle: 60s, total: 10m }
    cache: { ttl: 1h, scope: key }
    hedge: { after: auto }
    fail_over_on: [ empty_reply, invalid_json ]
  "openrouter/*":
    targets: [ { provider: openrouter, model: "$1" } ]
```

| Field | Default | |
|---|---|---|
| `strategy` | `fallback` | `fallback` (as written), `weighted`, `lowest_latency`, `lowest_cost` or `adaptive`. See [architecture](architecture.md#strategies). |
| `targets[].provider`, `targets[].model` | | Where to send the request. In a wildcard alias, `$1` is the part matched by `*`. |
| `targets[].weight` | 1 | For `weighted`. `0` means only as a fallback. |
| `targets[].context_window` | from the price catalogue | In tokens. Prompts that clearly will not fit skip the target. |
| `retry.max_attempts` | 4 | Upstream calls per request, across all targets and keys. |
| `timeouts.ttft` | `60s` | Streams: time to the first event. |
| `timeouts.idle` | `90s` | Streams: longest gap between events. |
| `timeouts.total` | `10m` | The whole request, every attempt included. |
| `cache.ttl` | off | Exact-match cache for non-streaming requests. |
| `cache.scope` | `key` | `key` keeps each application's answers to itself; `global` shares them. |
| `cache.semantic.embedding_model` | off | Also reuse an answer for a later prompt that means the same thing. Prompts are embedded with this model name (one on this gateway that serves embeddings). See [semantic cache](#semantic-cache). |
| `cache.semantic.threshold` | `0.95` | Cosine similarity needed to reuse an answer. Lower reuses more, and risks answering a slightly different question. |
| `hedge.after` | off | A duration such as `2s`, or `auto` (1.5 times the first target's usual latency, between 200ms and 10s). If the first target has not answered by then, the next target is called too and the first answer wins. See [hedged requests](architecture.md#hedged-requests). |
| `fail_over_on` | none | Successful replies that still move on to the next target: `empty_reply` (no text and no tool call) and `invalid_json` (the request set `response_format` to JSON and the reply is not JSON). Non-streaming requests only. |
| `shadow.model`, `shadow.percent` | off | Copy this share of successful requests to another model name in the background, to compare it. See [shadow traffic](prompts.md#shadow-traffic). |

Aliases are matched exactly first, then by wildcard.

### Semantic cache

```yaml
models:
  support:
    targets: [ { provider: openai, model: gpt-5-mini } ]
    cache: { ttl: 24h, semantic: { embedding_model: embed, threshold: 0.95 } }
  embed:
    targets: [ { provider: openai, model: text-embedding-3-small } ]
```

For a non-streaming chat or messages request that misses the exact cache,
Roundhouse embeds the conversation (every turn with its role, up to the
last 8,000 characters) through the `embed` model, and looks for a stored
answer to a prompt with a similarity of at least `threshold`. The answer
must also have been made with the same settings: tools, temperature,
response format and every other field but the conversation, and within the
same application unless `scope: global`. A hit returns the stored answer
with `X-Gateway-Cache: semantic-hit` and `X-Gateway-Cache-Similarity`, and
costs only the embedding.

The embedding call goes through the gateway like any request (failover,
budget, usage under the same application) but is not counted against the
application's rate limits or model allow-list. Vectors are searched in
memory and stored in Postgres, so every instance shares them; Postgres
needs no extension. Clients can still send `X-Gateway-Cache: no-store` or
`refresh`.

## virtual_keys

One key per application. Keys can live here or in the database (created
from the console or the admin API). Both kinds work together.

```yaml
virtual_keys:
  - name: billing-service
    key_sha256: "${BILLING_SERVICE_KEY_SHA256}"   # from `roundhouse keygen -name billing-service`
    models: [ "smart", "fast" ]
    tags: { team: payments }
    rpm: 600
    tpm: 2000000
    daily_budget_usd: 50
    monthly_budget_usd: 1000
    budget_mode: hard
    allow_overrides: false
    expires_at: 2027-06-30T00:00:00Z
```

| Field | |
|---|---|
| `name` | Unique. Shown in usage and logs. |
| `key_sha256` | SHA-256 of the key. The key itself is never stored. |
| `models` | Allow-list of aliases (globs). Empty allows all. |
| `tags` | Attached to every request. They override tags the client sends. |
| `rpm`, `tpm` | Requests and tokens per minute. 0 means unlimited. |
| `daily_budget_usd`, `monthly_budget_usd` | Spend per UTC day and month. |
| `budget_mode` | `hard` (default) refuses with `429 insufficient_quota`. `soft` allows the request and adds `X-Gateway-Budget-Warning`. |
| `allow_overrides` | Lets the key send `X-Gateway-Route` and `X-Gateway-No-Fallback`. |
| `expires_at`, `disabled` | Turn the key off at a set time, or now. |
| `mcp_tools` | MCP tools the application may use, globs on `server__tool`. Empty allows all. See [MCP gateway](mcp.md). |
| `group` | The team or customer it belongs to (created in the console). |
| `tier` | A tier whose limits fill in any of the above left at 0. |

Applications created in the console can also get a private URL; see
[connecting applications](api.md#connecting-applications). Keys in this file
use the shared URL.

### Teams, customers and tiers

Applications can be grouped under a **team**, and teams under a
**customer**, from the console (**Access, Teams and customers**) or the
admin API. Each group has its own requests and tokens per minute and daily
and monthly budgets, and they apply at every level: a request has to fit
its application's limits, its team's and its customer's. A customer's
spend includes all of its teams' applications, so one tenant's budget
covers everything it runs.

Every request from a grouped application carries the tags `team=<name>`
and `customer=<name>` (plus any tags set on the groups), so **Usage and
cost, Split by tag** reports spend per team or per customer.

A **tier** is a named set of limits (for example free, pro, enterprise).
An application on a tier uses the tier's limits for any of its own that
are 0, so changing a tier changes every application on it at once.

```bash
curl -X POST -H "Authorization: Bearer $ADMIN" https://llm.example.com/admin/api/groups \
  -d '{"name":"acme","kind":"customer","monthly_budget_usd":500}'
curl -X POST -H "Authorization: Bearer $ADMIN" https://llm.example.com/admin/api/groups \
  -d '{"name":"acme-support","kind":"team","parent":"acme","rpm":600}'
curl -X POST -H "Authorization: Bearer $ADMIN" https://llm.example.com/admin/api/tiers \
  -d '{"name":"pro","rpm":300,"tpm":1000000,"monthly_budget_usd":200}'
curl -X PATCH -H "Authorization: Bearer $ADMIN" https://llm.example.com/admin/api/keys/support-bot \
  -d '{"group":"acme-support","tier":"pro"}'
```

## guardrails

Rules that check request text before it reaches a provider.

```yaml
guardrails:
  - name: pii
    action: redact
    detectors: [email, credit_card, us_ssn]
  - name: secrets
    action: block
    detectors: [aws_access_key, private_key, api_key]
    patterns: [ "(?i)project nightingale" ]
    models: [ "external-*" ]
    keys: [ "support-*" ]
```

| Field | |
|---|---|
| `action` | `block` refuses the request with `400 guardrail_blocked`. `redact` replaces each match with `[REDACTED <detector>]` and sends the request on. |
| `detectors` | Built in: `email`, `credit_card` (Luhn-checked), `us_ssn`, `aws_access_key`, `private_key` and `api_key` (OpenAI, Anthropic, OpenRouter, GitHub, Slack and Google key formats). |
| `patterns` | Your own regular expressions, in RE2 syntax. |
| `models`, `keys` | Globs limiting where the rule applies. Empty means everywhere. |

Only text values are checked: message contents, system prompts and inputs.
Identifiers such as `model`, `role` and tool ids are skipped, and so is
image or file data. Blocked requests are recorded with the error class
`guardrail_blocked` and cost nothing. Redactions are reported in the
`X-Gateway-Guardrails` response header and counted in
`roundhouse_guardrail_actions_total`.

`prompt_injection` is also a built-in detector: it catches common attempts
to override a system prompt ("ignore all previous instructions", "reveal
your system prompt", "you are now DAN"). It is a cheap first line; an
`llm_judge` rule catches what it misses.

### External checkers

Beyond patterns, a rule can ask another service:

```yaml
guardrails:
  - name: moderation
    type: openai_moderation             # any OpenAI-compatible /moderations endpoint
    action: block
    headers: { Authorization: "Bearer ${OPENAI_API_KEY}" }
    categories: [ violence, self-harm ] # optional: only these
    threshold: 0.7                      # optional: block at this category score
  - name: pii
    type: presidio                      # Microsoft Presidio Analyzer
    action: redact                      # or block
    url: http://presidio-analyzer:3000
    entities: [ PERSON, PHONE_NUMBER, IBAN_CODE ]
  - name: competitors
    type: llm_judge                     # a model on this gateway decides
    action: block
    model: cheap
    policy: "Questions about our competitors' products or prices."
    mode: async                         # check in the background, alert, never block
  - name: compliance
    type: webhook                       # your own service
    action: block
    url: https://compliance.internal/check
    headers: { Authorization: "Bearer ${COMPLIANCE_TOKEN}" }
    stage: output                       # check replies instead of requests
    on_error: block                     # if the service is down, refuse
```

| Field | Default | |
|---|---|---|
| `type` | `regex` | `regex`, `webhook`, `openai_moderation`, `presidio` or `llm_judge`. |
| `stage` | `input` | `output` checks non-streaming replies before they are sent; a blocked reply becomes `400 guardrail_blocked_output` (its tokens are still recorded). Output rules can only block. |
| `mode` | `blocking` | `async` runs the check in the background: the request is never delayed or blocked, and a finding is logged, counted and sent as a `guardrail_flag` alert. |
| `on_error` | `allow` | What to do when the checker cannot answer in time: `allow` (and log), or `block`. |
| `timeout` | `3s` | How long to wait for the checker. |

A **webhook** receives `{"stage", "key", "model", "texts": [...]}` and
answers `{"action": "allow" | "block", "reason": "..."}`; the reason is
shown in the error. **openai_moderation** blocks what the endpoint flags
(`url` defaults to OpenAI's, `model` to `omni-moderation-latest`).
**presidio** sends each text to the Analyzer's `/analyze`, and blocks or
replaces each finding with `[REDACTED <ENTITY>]`. **llm_judge** asks a chat
model on this gateway, with temperature 0, whether the text breaks `policy`
(it must answer ALLOW or BLOCK); the call is recorded under the same
application. Blocking checkers run in parallel; their time adds to the
request's latency.

## payloads

Stores the request and response body of each request (prompts and
completions) in Postgres, so administrators can review them in the console's
request log or through the admin API. Off by default.

```yaml
payloads:
  enabled: true
  max_bytes: 262144        # per request and per response (default 256 KiB)
  retention: 30d           # default 30d; 0 keeps them
  models: [ "smart" ]      # alias globs; empty = all
  keys: [ "support-*" ]    # virtual key globs; empty = all
```

| Field | |
|---|---|
| `enabled` | Turn storage on. Needs `database.url`. |
| `max_bytes` | Bodies longer than this are cut, and the cut is flagged. The client always gets the full response. |
| `retention` | Stored bodies older than this are deleted every hour. |
| `models`, `keys` | Limit storage to some models or applications. |

- The request is stored after guardrails, so redacted text is stored in its
  redacted form, and the text of a blocked request is not stored at all.
- Streams are stored as the SSE events sent to the client. The console
  joins them back into the answer.
- Bodies are written in the same batches as usage records, off the request
  path, and survive a Postgres outage through the spill files.
- Stored prompts can contain personal or confidential data. Anyone with the
  admin token can read them. Limit `keys` and `retention` to what you need.

## reliability

```yaml
reliability:
  retry_backoff: 200ms
  retry_budget: { ratio: 1.0, min_per_second: 10 }
  key_cooldown: { rate_limit_base: 1s, rate_limit_max: 2m, auth_failure: 10m, payment: 10m }
  circuit_breaker:
    enabled: true
    window: 1m
    min_requests: 5
    failure_rate: 0.5
    open_for: 30s
    max_open_for: 5m
```

The values shown are the defaults. What each one does is described under
[failover](architecture.md#failover).

`retry_budget` caps the extra upstream calls (retries, failovers and hedges)
made for each model name: over the last ten seconds, at most `ratio` times
the number of requests, and always at least `min_per_second` a second. When
the budget is spent, requests make one call and return its error instead of
walking every target, so an outage does not multiply the load on providers
that are already struggling. `ratio: 0` turns it off.

## database and usage

```yaml
database:
  url: "${DATABASE_URL}"   # postgres://user:pass@host:5432/roundhouse
  max_conns: 10
usage:
  retention: 90d           # raw request rows (default: keep forever); hourly totals are always kept
  log_requests: true       # also log one line per request
  spill_dir: /var/lib/roundhouse/spill
  queue_size: 10000
  batch_size: 1000
  flush_interval: 500ms
```

Without a database, records go only to the log and to `/metrics`, and the
console's usage pages are empty. Migrations run at startup.

## pricing

`sync_interval` (default `6h`) sets how often prices and context windows are
loaded from OpenRouter's public model list. Prices set under a provider's
`prices` always win.

## cache

Limits for the in-memory response cache: `max_bytes` (default 256 MiB) and
`max_entry_bytes` (default 1 MiB). Caching itself is turned on per model.
With Redis configured, the cache lives in Redis.

## alerts

```yaml
alerts:
  cooldown: 30m
  budget_thresholds: [0.8, 1]
  error_rate: { threshold: 0.25, window: 5m, min_requests: 20 }
  spend_spike: { factor: 3, min_usd: 1 }   # factor 0 turns it off
  forecast: true                           # alert when a monthly budget will be exceeded
  webhooks:
    - url: "${SLACK_WEBHOOK_URL}"
      format: slack          # slack | json
      events: [key_parked, circuit_open, budget_threshold, error_spike]
```

The events are listed under [alerts](operations.md#alerts).

## tracing

```yaml
tracing:
  endpoint: http://otel-collector:4318   # OTLP/HTTP
  sample_ratio: 1.0
  service_name: roundhouse
  headers: { x-honeycomb-team: "${HONEYCOMB_API_KEY}" }
```

## redis

```yaml
redis:
  url: "${REDIS_URL}"   # redis://:password@redis:6379/0 or rediss://
  prefix: "rh:"
```

Needed only to run several instances as one. See
[several instances](deployment.md#several-instances).

## clickhouse

```yaml
clickhouse:
  url: http://clickhouse:8123
  database: default
  table: roundhouse_requests
  user: roundhouse
  password: "${CLICKHOUSE_PASSWORD}"
```

Sends a copy of every request record to ClickHouse for analytics. See
[ClickHouse](operations.md#clickhouse).
