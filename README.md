<p><img src="site/icon-tile.svg" width="64" height="64" alt="Roundhouse"></p>

# Roundhouse

A self-hosted gateway for every LLM call your applications make.

[![CI](https://github.com/drk1rd/roundhouse/actions/workflows/ci.yml/badge.svg)](https://github.com/drk1rd/roundhouse/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/drk1rd/roundhouse?sort=semver)](https://github.com/drk1rd/roundhouse/releases)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue)](LICENSE)

Roundhouse sits between your applications and the model providers. Each
application calls one OpenAI- or Anthropic-compatible endpoint with its own
key. Roundhouse holds the provider keys, sends each request to a model that
is working, fails over across keys, models and providers, and records what
every application used and spent.

[Website](https://roundhouse.drk1rd.com) |
[Documentation](docs/) |
[Releases](https://github.com/drk1rd/roundhouse/releases)

![The Roundhouse console](site/assets/overview.jpg)

## Features

- **Failover that holds.** Rate-limited keys rest, rejected keys are parked
  and probed, failing models are skipped by circuit breakers, and prompts too
  long for one model go to a larger one. Streams fail over too, up to the
  first token.
- **Routing strategies.** Ordered fallback, weighted splits, lowest latency
  or lowest cost, per model name. Wildcards pass any model id straight
  through.
- **One API for every provider.** OpenAI chat, embeddings, Responses,
  images, audio, rerank, files and batches, and Anthropic Messages for
  Claude Code. Any provider can serve either format:
  OpenAI-compatible APIs, Anthropic, Azure OpenAI, Amazon Bedrock and
  Google Vertex AI.
- **Everything from the console.** Add providers and keys, define model
  names and fallbacks, and create applications without a restart. Provider
  keys are stored encrypted.
- **MCP gateway.** One MCP endpoint in front of all your tool servers:
  credentials added by the gateway, tools limited per application, and
  every tool call logged.
- **Single sign-on, roles and an audit log, free.** OpenID Connect sign-in
  with viewer, operator and admin roles, and a record of every change.
- **Teams, customers and tiers.** Group applications under teams and
  customers with nested budgets and rate limits, and give applications
  named limit tiers.
- **Semantic cache.** Reuse answers for prompts that mean the same thing,
  using any embedding model behind the gateway; plain Postgres, no vector
  extension.
- **Pluggable guardrails.** Patterns, prompt-injection detection, OpenAI
  moderation, Presidio PII redaction, an LLM judge or your own webhook, on
  requests or replies, blocking or in the background.
- **Prompts and experiments.** Versioned prompt templates with canary
  releases, shadow traffic to candidate models, and per-request feedback
  to compare them on outcome.
- **Secret managers.** Read provider keys from Vault, AWS Secrets Manager,
  Google Secret Manager or mounted files, and follow rotations without a
  restart.
- **Kubernetes ready.** A Helm chart with probes, autoscaling, a disruption
  budget, and Ingress or a Gateway API HTTPRoute.
- **Three ways to connect.** Each application or tenant uses the shared URL
  with its own key, a private URL plus its key, or a private URL alone.
- **Keys, limits and budgets.** A virtual key per application with model
  allow-lists, tags, requests and tokens per minute, and daily or monthly
  spend limits. Rotate and revoke without restarts.
- **Usage and cost history.** Every request is stored in Postgres with its
  tokens, cost, latency and full attempt chain, with hourly rollups by
  application, model, provider and tag. Optionally store each prompt and
  response for review by administrators. Optional export to ClickHouse.
- **Guardrails.** Block or redact emails, card numbers, cloud keys and your
  own patterns before a request leaves your network.
- **Built for operations.** A web console, Prometheus metrics,
  OpenTelemetry tracing, Slack and webhook alerts, a response cache, and
  Redis for running several instances.
- **Small and fast.** One static Go binary in a distroless image. Adds about
  0.3 ms per request ([benchmarks](docs/benchmarks.md)).
- **Open.** Apache-2.0, with nothing held back for a paid tier.

## Quick start

With Docker Compose (Roundhouse and Postgres):

```bash
git clone https://github.com/drk1rd/roundhouse && cd roundhouse
cp roundhouse.example.yaml deploy/roundhouse.yaml   # edit providers and models
cp deploy/.env.example deploy/.env                   # add keys and passwords
docker compose -f deploy/docker-compose.yml up -d
```

Open `http://localhost:8080` and sign in with the admin token from `.env`.
Add your provider keys under Providers, create model names under Models, and
create an entry for each application under Applications. Then point any
OpenAI or Anthropic client at Roundhouse:

```python
from openai import OpenAI

client = OpenAI(base_url="http://localhost:8080/v1", api_key="rh-live_...")
client.chat.completions.create(model="smart", messages=[{"role": "user", "content": "Hello"}])
```

```bash
# Claude Code
export ANTHROPIC_BASE_URL=http://localhost:8080
export ANTHROPIC_AUTH_TOKEN=rh-live_...
```

## How it compares

What is free in each open-source gateway, from their public docs and pricing
pages in December 2026 (corrections welcome as issues). Roundhouse has no paid
tier.

| | Roundhouse | LiteLLM | Bifrost | Portkey | Kong AI |
|---|---|---|---|---|---|
| Failover across keys, models and providers | Free | Free | Free | Free | Paid |
| Hedged requests and retry budgets | Free | Not found | Not found | Not found | Not found |
| MCP gateway | Free | Free | Free | Free | Not found |
| Guardrails | Free | Partly | Paid | Free | Partly |
| Semantic cache | Free | Free | Free | Paid | Paid |
| SSO, roles and audit log | Free | Paid | Paid | Not found | Paid |
| Teams and customers with nested budgets | Free | Partly | Free | Not found | Not found |
| Spend forecasts, prompt canaries, shadow traffic | Free | Not found | Not found | Partly | Not found |

"Not found" means not in the public open-source docs. To compare overhead,
run [the same benchmark](docs/benchmarks.md#comparing-gateways) against each.

## Install

The current release is [v0.2.1](https://github.com/drk1rd/roundhouse/releases/tag/v0.2.1).

| | |
|---|---|
| Container image | `ghcr.io/drk1rd/roundhouse:v0.2.1` (linux/amd64, linux/arm64), signed with cosign |
| Binaries | Linux, macOS and Windows archives on the [release page](https://github.com/drk1rd/roundhouse/releases/tag/v0.2.1), with SBOMs and a signed `checksums.txt` |
| From source | `go install github.com/drk1rd/roundhouse/cmd/roundhouse@v0.2.1` (API only; build `web/` first to include the console) |

```bash
# Binary (Linux, x86-64)
curl -sL https://github.com/drk1rd/roundhouse/releases/download/v0.2.1/roundhouse_0.2.1_linux_amd64.tar.gz | tar xz
./roundhouse check -config roundhouse.yaml && ./roundhouse serve -config roundhouse.yaml

# Container
docker run -d -p 8080:8080 \
  -v $PWD/roundhouse.yaml:/etc/roundhouse/roundhouse.yaml:ro \
  -e DATABASE_URL -e ROUNDHOUSE_ADMIN_TOKEN -e ROUNDHOUSE_SECRET_KEY \
  ghcr.io/drk1rd/roundhouse:v0.2.1
```

With the console managing providers, models and applications, this
configuration is enough:

```yaml
server:
  admin_token: "${ROUNDHOUSE_ADMIN_TOKEN}"   # openssl rand -hex 32
  secret_key: "${ROUNDHOUSE_SECRET_KEY}"     # openssl rand -hex 32; encrypts provider keys
database:
  url: "${DATABASE_URL}"
```

Verify a download:

```bash
cosign verify-blob checksums.txt --bundle checksums.txt.sigstore.json \
  --certificate-identity-regexp 'https://github.com/drk1rd/roundhouse/' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
sha256sum --ignore-missing -c checksums.txt
```

## Configuration

Providers hold your upstream accounts. Models are the names your
applications ask for, each mapped to ordered targets.

```yaml
providers:
  anthropic:
    type: anthropic
    keys: [ "${ANTHROPIC_API_KEY}" ]
  bedrock-us:
    type: bedrock
    region: us-east-1
  openrouter:
    type: openai_compat
    base_url: https://openrouter.ai/api/v1
    keys: [ "${OPENROUTER_API_KEY}", "${OPENROUTER_API_KEY_2}" ]

models:
  smart:
    targets:                      # tried in order
      - { provider: anthropic, model: claude-sonnet-4-5 }
      - { provider: bedrock-us, model: us.anthropic.claude-sonnet-4-5-20250929-v1:0 }
      - { provider: openrouter, model: anthropic/claude-sonnet-4.5 }
  "openrouter/*":                 # any OpenRouter model, passed through
    targets: [ { provider: openrouter, model: "$1" } ]
```

The fully commented example is [`roundhouse.example.yaml`](roundhouse.example.yaml).

## How failover works

| Upstream result | What Roundhouse does |
|---|---|
| 429 rate limited | Rests that key, honouring `Retry-After`, and uses another key |
| 401, 403, 402 | Parks the key, probes it again later, and sends an alert |
| 5xx | Retries once on another key, then moves to the next target |
| Timeout or connection error | Moves to the next target |
| Prompt too long | Moves to a target with a larger context window |
| Other 4xx | Returns the error to the client unchanged |

Every attempt is recorded and visible in the console's request log. Details
are in [architecture](docs/architecture.md).

## Documentation

| | |
|---|---|
| [Configuration](docs/configuration.md) | Every setting, with defaults |
| [Providers](docs/providers.md) | OpenAI-compatible, Anthropic, Azure, Bedrock; format translation; Claude Code |
| [API](docs/api.md) | Model endpoints, headers, errors and the admin API |
| [Prompts and experiments](docs/prompts.md) | Prompt templates, canaries, shadow traffic, feedback |
| [MCP gateway](docs/mcp.md) | One MCP endpoint for your tool servers, per-application tools, call logging |
| [Deployment](docs/deployment.md) | Docker, binaries, reverse proxies, several instances, Kubernetes |
| [Operations](docs/operations.md) | Console, metrics, alerts, tracing, ClickHouse, outages |
| [Architecture](docs/architecture.md) | The request path, strategies, failover and storage |
| [Moving services over](docs/migrating.md) | Switching existing services to Roundhouse |
| [Benchmarks](docs/benchmarks.md) | Gateway overhead |
| [Roadmap](docs/roadmap.md) | What comes next |

Client examples are in [`examples/`](examples/).

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). To report a vulnerability, see
[SECURITY.md](SECURITY.md).

## License

[Apache-2.0](LICENSE)
