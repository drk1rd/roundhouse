---
path: /guides/self-hosted-models/
section: guides
order: 4
title: Ollama and vLLM behind an LLM gateway, with cloud fallback
description: Serve self-hosted models from Ollama, vLLM or LM Studio through one OpenAI-compatible endpoint, with per-application keys and automatic fallback to a cloud provider.
---
# Ollama and vLLM behind a gateway

Self-hosted models are cheap per token and keep data inside your network,
but a single GPU box is a single point of failure. Roundhouse puts Ollama,
vLLM or LM Studio behind the same OpenAI-compatible endpoint as the cloud
providers, so applications use one URL and one key, and a request falls
back to a hosted model when your own server is busy or down.

## Add the servers as providers

```yaml
providers:
  ollama:
    type: openai_compat
    base_url: http://ollama:11434/v1
    keys: [ "ollama" ]    # ignored by Ollama, but a key is required
  vllm:
    type: openai_compat
    base_url: http://vllm:8000/v1
    keys: [ "${VLLM_API_KEY}" ]
  openrouter:
    type: openai_compat
    base_url: https://openrouter.ai/api/v1
    keys: [ "${OPENROUTER_API_KEY}" ]
```

## Prefer your own model, fall back to the cloud

```yaml
models:
  local:
    targets:
      - { provider: vllm, model: meta-llama/Llama-3.3-70B-Instruct, context_window: 32768 }
      - { provider: ollama, model: llama3.3 }
      - { provider: openrouter, model: meta-llama/llama-3.3-70b-instruct }
```

Targets are tried in order. When the GPU server times out or errors, its
circuit breaker opens and requests go straight to the next target until a
probe succeeds. A prompt longer than `context_window` skips to a target
that can hold it.

## Or send a share of traffic

Use `strategy: weighted` to send most requests to your own servers and a
share to a hosted model, or `lowest_cost` to pick the cheapest target
that works. See [routing strategies](/docs/architecture/#strategies).

Usage for self-hosted models is recorded like any other, with tokens per
application; set `prices` if you want an internal cost per token. The
full provider list is in [Providers](/docs/providers/).
