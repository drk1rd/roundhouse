# Changelog

All notable changes to Roundhouse. Versions follow
[Semantic Versioning](https://semver.org); before 1.0, minor versions may
change the configuration format or the admin API.

## v0.2.1 (2026-12-11)

- New mark: a ring with the engine on it in signal red, in the console,
  on the site, and as favicon, app icons and link-preview card

## v0.2.0 (2026-12-11)

### Reliability
- Hedged requests: `hedge: { after: 2s | auto }` calls the next target when
  the first is slow and keeps the first good answer; streams race to the
  first event
- `adaptive` strategy: targets ranked by latency and recent error rate,
  shown on Provider health
- Retry budget per model (`reliability.retry_budget`): an outage at most
  doubles upstream traffic
- `fail_over_on: [empty_reply, invalid_json]` moves unusable replies to the
  next target

### New surfaces
- MCP gateway at `/mcp`: tools from every MCP server as `server__tool`,
  allowed per application, credentials added by the gateway, every call
  recorded; servers managed from the console
- Images, speech, transcription, translation and rerank endpoints, routed
  with failover; the Files and Batch APIs, pinned to the account that holds
  each object, owned per application, with batch spend recorded at the batch
  discount
- Google Vertex AI provider (service accounts or default credentials), and
  console presets for Cohere, Fireworks, Cerebras, Perplexity, Hugging Face,
  vLLM, Ollama and LM Studio

### Access and governance
- Single sign-on (OpenID Connect) with viewer, operator and admin roles, and
  an audit log of every change and sign-in, all free
- Teams and customers above applications, with nested budgets and rate
  limits, team and customer tags on every request, and named limit tiers
- Secret references to Vault, AWS Secrets Manager, Google Secret Manager and
  files, re-read on an interval so rotated keys go into service without a
  restart

### Cost and quality
- Month-end spend forecasts against every budget, and `spend_spike` and
  `budget_forecast` alerts
- Semantic cache on plain Postgres
- Pluggable guardrails: OpenAI moderation, Presidio PII, an LLM judge and
  webhooks, on requests or replies, blocking or in the background; a
  prompt-injection detector
- Versioned prompt templates with canary releases, shadow traffic to a
  candidate model, and per-request feedback, compared on the new
  Experiments page

### Deployment
- Helm chart (`oci://ghcr.io/drk1rd/charts/roundhouse`) with an optional
  Gateway API HTTPRoute, HPA, PodDisruptionBudget and ServiceMonitor
- The benchmark can measure any OpenAI-compatible gateway; a manual
  workflow runs it on a standard runner

### Fixes
- A data race in the alert watcher's clock

### Upgrading
Migrations 008 to 014 run at startup. No configuration changes are needed;
every new feature is off until configured, except the retry budget, which
defaults to as many extra calls as requests (set `ratio: 0` to turn it off).

## v0.1.0 (2026-12-11)

First public release.

### Gateway
- OpenAI chat completions, embeddings and Responses API; Anthropic Messages
  and token counting; model listing
- Providers: any OpenAI-compatible API, Anthropic, Azure OpenAI and Amazon
  Bedrock (Converse, SigV4), with translation between the OpenAI and
  Anthropic formats in both directions
- Model aliases with wildcards and four strategies: fallback, weighted,
  lowest latency and lowest cost
- Failover across keys, models and providers, including streams before the
  first token; key cooldowns and parking; circuit breakers; context window
  aware routing; attempt budgets and timeouts per model
- Per-request routing overrides for trusted keys (`X-Gateway-Route`,
  `X-Gateway-No-Fallback`)
- Providers, provider keys and models managed from the console or admin API
  at runtime, without a restart, on every instance; keys encrypted with
  AES-256-GCM; keys tested before saving
- Three ways for an application to connect: the shared URL with its key, a
  private URL plus its key, or a private URL alone
- Exact-match response cache, per key or global
- Guardrails: built-in detectors and custom patterns, block or redact

### Access and cost
- Virtual keys per application, in the config file or the database, with
  model allow-lists, tags, requests and tokens per minute, daily and monthly
  budgets, expiry, rotation with a grace period, and revocation
- Usage history in Postgres with the full attempt chain, tokens and cost;
  monthly partitions, retention and hourly rollups; spill to disk when
  Postgres is unavailable
- Price catalogue synced from OpenRouter, with prices per provider
- Optional payload logging: store each request's prompt and response, by
  model and key, with a size cap and retention, viewable in the console
- Optional export of request records to ClickHouse

### Operations
- Built-in console: overview, usage and cost, request log, provider health
  and key management
- Prometheus metrics, OpenTelemetry tracing, and alerts to Slack or JSON
  webhooks
- Redis for running several instances with shared limits, budgets, cache and
  key changes
- Distroless multi-architecture image, Docker Compose file, signed releases
