# Providers

Every provider has one of five types. Any client format can be served by any
provider type, so one model name can fail over from Anthropic to Bedrock to
OpenRouter. The client always gets the format it asked for.

| Type | Covers |
|---|---|
| `openai_compat` | Anything with an OpenAI-compatible API: OpenAI, OpenRouter, Gemini, Groq, Together, Fireworks, DeepSeek, Mistral, Cohere, xAI, Cerebras, Perplexity, Hugging Face, vLLM, Ollama, LM Studio and others |
| `anthropic` | The Anthropic API |
| `azure_openai` | Azure OpenAI deployments |
| `bedrock` | Amazon Bedrock through the Converse API |
| `vertex` | Google Vertex AI (Gemini and the partner models it serves), with Google credentials |

## OpenAI-compatible

```yaml
providers:
  openai:
    type: openai_compat
    base_url: https://api.openai.com/v1
    keys: [ "${OPENAI_API_KEY}" ]
  openrouter:
    type: openai_compat
    base_url: https://openrouter.ai/api/v1
    keys: [ "${OPENROUTER_API_KEY}" ]
  gemini:
    type: openai_compat
    base_url: https://generativelanguage.googleapis.com/v1beta/openai
    keys: [ "${GEMINI_API_KEY}" ]
  groq:
    type: openai_compat
    base_url: https://api.groq.com/openai/v1
    keys: [ "${GROQ_API_KEY}" ]
  ollama:
    type: openai_compat
    base_url: http://ollama:11434/v1
    keys: [ "ollama" ]    # ignored by Ollama, but a key is required
```

Chat requests pass through as raw bytes, so fields Roundhouse does not know
about reach the provider untouched. Embeddings and the Responses API are sent
to these providers too.

OpenRouter reports the cost of each request, and Roundhouse records that
figure. For other providers, cost comes from the price catalogue or from
`prices`.

## Anthropic

```yaml
providers:
  anthropic:
    type: anthropic
    keys: [ "${ANTHROPIC_API_KEY}" ]
    max_tokens: 8192    # used when an OpenAI-format request sets no limit
```

- Requests to `/v1/messages` (Claude Code, Anthropic SDKs) pass through
  unchanged, including prompt caching, extended thinking and `anthropic-beta`
  headers.
- OpenAI-format chat requests are translated to Messages and back:
  system prompts, images, tools, tool results, streaming and usage.

## Azure OpenAI

```yaml
providers:
  azure:
    type: azure_openai
    base_url: https://my-resource.openai.azure.com
    api_version: "2024-10-21"
    keys: [ "${AZURE_OPENAI_KEY}" ]
models:
  smart:
    targets: [ { provider: azure, model: my-gpt-5-deployment } ]
```

Target models are deployment names. The key is sent in the `api-key` header.

## Amazon Bedrock

```yaml
providers:
  bedrock-us:
    type: bedrock
    region: us-east-1
    auth: { mode: iam_role }
    prices:
      us.anthropic.claude-sonnet-4-5-20250929-v1:0: { input: 3, output: 15, cached_input: 0.3 }
```

- Target models are Bedrock model ids or inference profiles.
- Requests use the Converse API and are signed with SigV4.
- `auth.mode`:
  - `iam_role` (default) and `env` use the AWS default chain: environment,
    web identity, ECS task role, EC2 instance role.
  - `profile` uses a named profile from the shared config.
  - `static` uses `access_key_id`, `secret_access_key` and `session_token`.
- `base_url` can point at a VPC endpoint.
- Bedrock prices are not in the synced catalogue, so set `prices` to record
  costs.

## Google Vertex AI

```yaml
providers:
  vertex:
    type: vertex
    project: my-gcp-project
    region: us-central1          # or global
    keys:                        # service-account JSON keys; omit to use default credentials
      - { label: gateway-sa, value: "${VERTEX_SA_JSON}" }
```

Roundhouse uses Vertex AI's OpenAI-compatible endpoint, so chat requests
(and anything that translates to chat) work with model ids such as
`google/gemini-2.5-pro`. Each key is a service account's JSON key; it is
exchanged for an access token, which is reused until it expires. Several
service accounts spread load and fail over like several API keys. With no
keys, the machine's Google credentials are used: workload identity on GKE,
the metadata server on Compute Engine and Cloud Run, or
`GOOGLE_APPLICATION_CREDENTIALS`. `base_url` is set from the project and
region; give it only to use another endpoint.

## Other presets in the console

The console's **Add provider** list fills in the address for OpenAI,
Anthropic, OpenRouter, Gemini, Groq, Mistral, DeepSeek, Together, xAI,
Cohere, Fireworks, Cerebras, Perplexity, Hugging Face, Azure OpenAI,
Bedrock and Vertex AI, and for self-hosted vLLM, Ollama and LM Studio.

## Translation between formats

| Client format | To `anthropic` or `bedrock` | To `openai_compat` or `azure_openai` |
|---|---|---|
| OpenAI chat | Translated | Passed through |
| Anthropic Messages | Passed through (`anthropic`) or translated (`bedrock`) | Translated |
| Embeddings | Target skipped | Passed through |
| Responses API | Target skipped | Passed through (`openai_compat`) |

When Anthropic Messages requests are translated to OpenAI chat:

- Text, images, PDFs, tools, tool results, streaming and usage carry over.
- Thinking blocks and `cache_control` markers are dropped.
- Anthropic server tools, such as web search, are refused, so the request
  fails over to a target that can run them.

## Claude Code

```bash
export ANTHROPIC_BASE_URL=https://llm.example.com
export ANTHROPIC_AUTH_TOKEN=rh-live_...
```

Make the model names Claude Code asks for into aliases that fail over:

```yaml
models:
  "claude-sonnet-4-5*":
    targets:
      - { provider: anthropic, model: claude-sonnet-4-5 }
      - { provider: bedrock-us, model: us.anthropic.claude-sonnet-4-5-20250929-v1:0 }
      - { provider: openrouter, model: anthropic/claude-sonnet-4.5 }
```
