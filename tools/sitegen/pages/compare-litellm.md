---
path: /compare/litellm/
section: compare
order: 1
title: A LiteLLM alternative written in Go: Roundhouse vs LiteLLM
description: Roundhouse is an open-source LiteLLM proxy alternative: one Go binary with failover, hedged requests and retry budgets, and SSO, roles and an audit log that are free.
---
# Roundhouse vs LiteLLM

LiteLLM is the best-known open-source LLM proxy: a Python library and
proxy server with the widest list of providers and a large community.
Roundhouse does the same job, one endpoint in front of every provider,
as a single Go binary on Postgres, and keeps nothing for a paid tier.

{{compare litellm}}

## Where they differ

- **Built as one binary.** Roundhouse is one signed Go binary or container
  image, with Postgres for history. There is no Python runtime to manage.
- **Failover that reads the error.** A rate-limited key rests, a rejected
  key is parked and probed, a prompt too long for a model goes to a model
  with a larger context window, and a request's fault is returned rather
  than retried. See the [failover rules](/docs/architecture/#failover).
- **Tail latency.** Roundhouse can [hedge](/docs/architecture/#hedged-requests)
  a slow request by calling the next provider too, and caps retries across
  requests with a retry budget so an outage does not multiply traffic.
- **Free team features.** Single sign-on, roles and the audit log are in
  the open-source release, as are spend forecasts and alerts.

## When LiteLLM may suit you better

If you want an SDK inside a Python application rather than a separate
service, or you need a provider that only LiteLLM supports, LiteLLM is a
good choice. Roundhouse speaks the OpenAI and Anthropic formats, so most
providers with an OpenAI-compatible API work with it as they are.

## Moving from the LiteLLM proxy

`model_list` entries become `models` aliases with targets, router
fallbacks become extra targets on the same alias, and virtual keys become
Roundhouse application keys. Applications keep their OpenAI-compatible
calls and change only the base URL. The [migration guide](/docs/migrating/)
covers it step by step.
