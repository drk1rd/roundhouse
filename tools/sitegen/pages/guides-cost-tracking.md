---
path: /guides/cost-tracking/
section: guides
order: 3
title: LLM cost tracking and budgets per application, team and customer
description: Track LLM spend per application, team and customer with a self-hosted gateway: one key each, rate limits, daily and monthly budgets, spend alerts and forecasts.
---
# Cost tracking and budgets per application

When every service calls the providers with the same API key, the bill
arrives as one number. Put a gateway in front and give each application
its own key, and every request is recorded with its tokens and cost, so
you can see who spent what and stop a runaway loop before it costs a
month's budget.

## One key per application

```yaml
virtual_keys:
  - name: support-bot
    key_sha256: "${SUPPORT_BOT_KEY_SHA256}"
    models: [ "fast", "smart" ]
    rpm: 600
    tpm: 2000000
    daily_budget_usd: 50
    monthly_budget_usd: 1000
    budget_mode: hard
```

Or create the application in the console, which shows the key when it is made and
can give it a private URL. Applications change only their base URL and key.

## Teams and customers

Group applications under teams, and teams under customers. Limits and
budgets apply at every level, and every request carries `team` and
`customer` tags, so **Usage and cost** reports spend for each. A **tier**
(free, pro, enterprise) sets limits for every application on it at once.
See [teams, customers and tiers](/docs/configuration/#teams-customers-and-tiers).

## Where the cost comes from

Cost is computed from a built-in price catalogue, or your own `prices`
for negotiated rates. For OpenRouter, the cost it reports is recorded
as is. Batch requests are charged at the batch discount.

## Alerts before the bill

- `spend_spike`: an application's last hour cost at least three times its
  usual hour.
- `budget_forecast`: an application, team or customer is on track to
  exceed its monthly budget at the last week's pace, with the day it runs
  out.

Alerts go to Slack or any webhook; see [alerts](/docs/operations/#alerts)
and [forecasts](/docs/operations/#forecasts).
