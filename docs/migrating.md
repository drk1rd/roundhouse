# Moving services onto Roundhouse

Services that already call an OpenAI-compatible or Anthropic API change only
their base URL and key.

## 1. Keep today's model names

Add the model names your services use now as aliases, so no service code
changes:

```yaml
models:
  gpt-5-mini:
    targets:
      - { provider: openai, model: gpt-5-mini }
      - { provider: openrouter, model: openai/gpt-5-mini }
  claude-sonnet-4-5:
    targets:
      - { provider: anthropic, model: claude-sonnet-4-5 }
      - { provider: bedrock-us, model: us.anthropic.claude-sonnet-4-5-20250929-v1:0 }
```

Later you can move services to role names such as `smart`, `fast` or
`cheap`, and change what those mean in one place.

## 2. One key per service

Create a key for each service in the console (API keys, then New key) or
with the admin API. Usage is split by service from the first request. Add
tags such as `team` or `env` to group services in reports.

## 3. Change the base URL

| Client | Setting |
|---|---|
| OpenAI SDKs | `base_url="https://llm.example.com/v1"`, `api_key="rh-live_..."` |
| Anthropic SDKs | `base_url="https://llm.example.com"`, `api_key="rh-live_..."` |
| Claude Code | `ANTHROPIC_BASE_URL=https://llm.example.com`, `ANTHROPIC_AUTH_TOKEN=rh-live_...` |
| LangChain, LlamaIndex, Vercel AI SDK | Their OpenAI provider with the base URL and key above |
| Anything using `OPENAI_BASE_URL` | `OPENAI_BASE_URL=https://llm.example.com/v1`, `OPENAI_API_KEY=rh-live_...` |

## 4. Move one service first

Pick a low-risk service, switch it, and compare its error rate, latency and
spend in the console with what you saw before. Then move the rest.

## 5. Take provider keys out of services

Once every service goes through Roundhouse, the provider keys exist only in
Roundhouse. Rotate them at the providers so the old copies in services stop
working.

## Coming from another gateway

- **LiteLLM proxy.** `model_list` entries become `models` aliases with
  targets. Router fallbacks become extra targets on the same alias.
  LiteLLM virtual keys become Roundhouse keys. Applications keep their
  OpenAI-compatible calls.
- **Direct OpenRouter use.** Keep OpenRouter as one provider and add a
  wildcard alias `"openrouter/*"` so existing model ids keep working while
  you add direct providers as fallbacks.
