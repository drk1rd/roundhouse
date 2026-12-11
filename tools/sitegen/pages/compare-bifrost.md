---
path: /compare/bifrost/
section: compare
order: 3
title: A Bifrost alternative: Roundhouse vs Bifrost LLM gateway
description: Roundhouse and Bifrost are both open-source LLM gateways written in Go. Compare failover, hedged requests, adaptive routing, SSO, audit logs and spend forecasts.
---
# Roundhouse vs Bifrost

Bifrost is an open-source LLM gateway written in Go with a focus on low
overhead. Roundhouse is also written in Go and adds very little latency
(about 0.26 ms at the median in its [benchmark](/docs/benchmarks/)); where
the two differ most is in how failures are handled and what is free.

{{compare bifrost}}

## Where they differ

- **Error-by-error failover.** Rested and parked keys, larger-context
  fallback, and a bad-reply check that fails over on empty or malformed
  answers. See the [failover rules](/docs/architecture/#failover).
- **Hedged requests and retry budgets**, for a shorter tail and bounded
  traffic during an outage.
- **Adaptive routing** by latency, cost or recent error rate is in the
  open-source release.
- **Governance.** Single sign-on, roles and the audit log are free.

## Measure both

Overhead numbers measured by different people on different machines do
not compare well. Run the [benchmark harness](/docs/benchmarks/) against
both gateways on the same hardware.
