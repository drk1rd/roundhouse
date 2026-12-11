---
path: /compare/portkey/
section: compare
order: 2
title: A self-hosted Portkey alternative: Roundhouse vs Portkey AI Gateway
description: Roundhouse is a self-hosted, open-source alternative to the Portkey AI Gateway, with routing by latency, cost or error rate, SSO, audit logs and budgets all free.
---
# Roundhouse vs Portkey

Portkey offers an open-source AI gateway written in TypeScript and a
hosted platform with observability, prompt management and governance on
top. Roundhouse is fully self-hosted: the gateway, the console, usage and
cost history, and the team features run in your own infrastructure, from
one Go binary.

{{compare portkey}}

## Where they differ

- **Everything runs on your side.** Requests, prompts and usage records
  stay in your Postgres. No hosted control plane is involved.
- **Routing.** Beyond ordered fallbacks and weights, Roundhouse can route
  by [measured latency, cost or error rate](/docs/architecture/#strategies),
  and hedge slow requests.
- **Teams and customers.** Applications group under teams and customers,
  with limits and budgets at every level and spend reported per group.
- **Prompts.** Prompt templates with canary releases, shadow traffic and
  outcome feedback are part of the open-source release; see
  [prompts](/docs/prompts/).

## When Portkey may suit you better

If you would rather not run a gateway yourself and want a hosted service
with dashboards from day one, Portkey's hosted platform is built for that.
