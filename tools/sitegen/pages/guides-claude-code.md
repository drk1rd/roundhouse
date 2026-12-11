---
path: /guides/claude-code/
section: guides
order: 1
title: Claude Code through an LLM gateway, with Bedrock failover
description: Point Claude Code at a self-hosted gateway with ANTHROPIC_BASE_URL, give each developer their own key and budget, and fail over from Anthropic to Bedrock or OpenRouter.
---
# Claude Code through a gateway

Claude Code talks to the Anthropic Messages API. Roundhouse serves that
API, so Claude Code can use it with two environment variables. Each
developer or team gets its own key, limits and budget, every session's
cost is recorded, and when Anthropic's API is rate limited or down the
same model is served from Amazon Bedrock, Google Vertex AI or OpenRouter.

## 1. Point Claude Code at the gateway

Create an application key in the console (**Access, Applications**), then:

```bash
export ANTHROPIC_BASE_URL=https://llm.example.com
export ANTHROPIC_AUTH_TOKEN=rh-live_...
claude
```

## 2. Make Claude's model names fail over

Claude Code asks for model names such as `claude-sonnet-4-5`. Turn them
into aliases with several targets. A wildcard keeps dated variants working:

```yaml
models:
  "claude-sonnet-4-5*":
    targets:
      - { provider: anthropic, model: claude-sonnet-4-5 }
      - { provider: bedrock-us, model: us.anthropic.claude-sonnet-4-5-20250929-v1:0 }
      - { provider: openrouter, model: anthropic/claude-sonnet-4.5 }
```

A 429 rests that key and tries another; a provider error moves to the next
target; a rejected key is parked and you get an alert. Streams fail over
until the first event reaches Claude Code, so a session never sees a
half-answer from one provider and the rest from another. The
[failover rules](/docs/architecture/#failover) list every case.

## 3. Give each developer a budget

```yaml
virtual_keys:
  - name: alice-claude-code
    key_sha256: "${ALICE_KEY_SHA256}"
    models: [ "claude-*" ]
    daily_budget_usd: 40
    budget_mode: soft
```

With `budget_mode: soft` a developer over budget keeps working and the
reply carries a warning header; `hard` refuses with `429
insufficient_quota`. Group keys under a team to give the team a budget
too; see [teams, customers and tiers](/docs/configuration/#teams-customers-and-tiers).

## What you see

The console's request log shows every Claude Code request with its
attempts, tokens, cost and time to first token, and **Usage and cost**
splits spend by application or team. The provider details are in
[Providers: Claude Code](/docs/providers/#claude-code).
