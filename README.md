# Roundhouse

**One gateway for every LLM call your organization makes.**

Roundhouse is a self-hosted, OpenAI-compatible LLM gateway written in Go. Put
all your provider keys into it, give each of your applications its own key,
and route any model name to any provider, with automatic failover.

> In a railway roundhouse, every engine comes home to one central building,
> and its turntable sends each one out on whichever track it needs.

> **Status: early development (milestone M0).** The core proxy works: routing,
> streaming, failover across keys and providers, and per-application keys.
> Usage history in Postgres, cost tracking, budgets and the dashboard are
> next. See [the plan](docs/PLAN.md).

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
Anything with an OpenAI-compatible API works as a provider: OpenRouter,
OpenAI, Gemini, Groq, Together, DeepSeek, Mistral, xAI, vLLM, Ollama and more.
Native Anthropic, AWS Bedrock and Azure OpenAI adapters are planned.

## How failover works

| Upstream result | What Roundhouse does |
|---|---|
| 429 rate limited, 401/403 bad key, 402 out of credit | Try the next key for the same target |
| 5xx | Retry once (preferring another key), then go to the next target |
| Timeout or connection error | Go to the next target |
| Prompt too long for the model | Go to the next target |
| Any other 4xx | Return it to the client, in OpenAI error format |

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

## API

| Endpoint | |
|---|---|
| `POST /v1/chat/completions` | Streaming and non-streaming; unknown fields pass through untouched |
| `GET /v1/models` | The model names this key may use |
| `GET /healthz`, `GET /readyz` | Liveness and readiness (readiness turns off while draining) |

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

## Security

- Virtual keys are stored only as SHA-256 hashes.
- Provider keys are sent only in request headers, never in URLs, and are
  redacted from logs by type.
- Startup fails if a referenced secret is missing or empty.
- To report a vulnerability, see [SECURITY.md](SECURITY.md).

## Development

```bash
go test -race ./...
go test ./internal/sse -run='^$' -fuzz=FuzzReader -fuzztime=30s
```

`test/fakeupstream` is a scriptable fake provider. It can return 429/401/5xx
errors, delay the first token, drop a stream partway through, or hang, and
the failover tests use it for every path.

## License

[Apache-2.0](LICENSE)
