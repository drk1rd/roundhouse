---
path: /compare/
section: compare
hub: true
order: 0
title: Open-source LLM gateways compared: LiteLLM, Portkey, Bifrost, Kong
description: Open-source LLM gateways compared feature by feature: failover, routing, MCP, guardrails, caching, SSO, audit logs, budgets, and what each charges for.
---
# Open-source LLM gateways compared

An LLM gateway sits between your applications and the model providers. It
holds the provider keys, routes each request, fails over when a provider
breaks, and records usage and cost. Several open-source gateways do this;
they differ in what they handle for free, what they sell separately, and
how they are built.

{{compare all}}

## One gateway at a time

{{list compare}}

## Measure it yourself

Overhead figures in the table are each project's own. Roundhouse ships a
[benchmark harness](/docs/benchmarks/) that can be pointed at any
OpenAI-compatible gateway, so you can compare them on the same machine
with the same load.
