---
path: /guides/llm-failover/
section: guides
order: 2
title: LLM failover: keep requests working when OpenAI or Anthropic fails
description: How to fail over LLM requests across API keys, models and providers: rate limits, outages, bad keys, long prompts, circuit breakers, hedged requests and retry budgets.
---
# LLM failover across keys, models and providers

Every model provider has bad hours: rate limits, 5xx errors, slow
streams, revoked keys. Retrying the same call in a loop makes it worse.
Failover in Roundhouse treats each kind of failure differently, so a
request goes to something that can answer it, and an outage does not turn
into a retry storm.

## Give a model name several targets

Applications ask for a name; the gateway decides where it goes.

```yaml
models:
  smart:
    targets:
      - { provider: anthropic, model: claude-sonnet-4-5 }
      - { provider: bedrock-us, model: us.anthropic.claude-sonnet-4-5-20250929-v1:0 }
      - { provider: openai, model: gpt-5 }
    hedge: { after: auto }
    fail_over_on: [ empty_reply, invalid_json ]
```

## What happens on each failure

| Failure | What Roundhouse does |
|---|---|
| 429 rate limited | That key rests (honouring `Retry-After`), another key is tried |
| 401, 403, 402 | The key is parked for 10 minutes, then probed; an alert is sent |
| 5xx | One retry on another key, then the next target |
| Timeout or connection error | The next target |
| Prompt too long | The next target with a larger context window |
| Empty or invalid reply | The next target, if listed in `fail_over_on` |
| Other 4xx | Returned: the request is at fault, not the provider |

## Stop calling what is down

Each provider and model has a **circuit breaker**. When half of the
recent requests fail, the target is skipped and probed every so often
instead of being called for every request.

## Cut the slow tail

With `hedge`, if the first target has not answered within its usual
latency, the next target is called too and the first good answer wins.
This helps most when a provider is slow rather than down.

## Keep outages from multiplying traffic

A **retry budget** caps retries across requests to roughly the normal
request rate, so during an outage upstream traffic stays at most about
double instead of several times over.

## Choose the order

Targets can be tried in the order written, by weight, or by measured
latency, cost, or an adaptive score that inflates latency by the recent
error rate. See [routing strategies](/docs/architecture/#strategies).

Every attempt is recorded, so the console shows exactly which keys and
providers each request tried and why it moved on.
