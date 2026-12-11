# Changelog

All notable changes to Roundhouse. Versions follow
[Semantic Versioning](https://semver.org); before 1.0, minor versions may
change the configuration format or the admin API.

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
