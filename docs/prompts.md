# Prompts, shadow traffic and feedback

Three tools to change what applications get without changing their code,
and to know whether the change was better.

## Prompt templates

A prompt is a named, versioned set of messages kept in the gateway. An
application refers to it instead of carrying the instructions itself:

```json
{
  "prompt": { "id": "support-reply", "variables": { "company": "Northwind", "name": "Ana" } },
  "messages": [ { "role": "user", "content": "My order is late." } ]
}
```

The template's messages, with `{{company}}` and `{{name}}` filled in, go
before the request's own; for Anthropic-format requests, system messages
go to `system`. A template can also give the model name and parameters
such as `temperature`, used when the request has none. A missing variable
is refused with a 400 that names it.

Manage prompts under **Configuration, Prompts** or the admin API:

| | |
|---|---|
| `POST /admin/api/prompts` | `{"name", "description", "template": {"messages": [...], "model", "params"}}`. Version 1 is live. |
| `POST /admin/api/prompts/{name}/versions` | `{"template", "note"}`: a new version, not live yet. |
| `PUT /admin/api/prompts/{name}/release` | `{"live_version", "canary_version", "canary_percent"}`. |
| `GET /admin/api/prompts`, `DELETE /admin/api/prompts/{name}` | |

**Canaries.** Release a new version to a share of traffic first: with
`canary_version: 2, canary_percent: 10`, one request in ten uses version 2
and the rest the live version. A request can pin a version with
`"version": 2`.

Every request that uses a prompt is tagged `prompt=<name>` and
`prompt_version=<n>`, so **Usage and cost, Split by tag** compares versions
on cost, tokens and errors, and feedback compares them on outcome.

## Shadow traffic

```yaml
models:
  support:
    targets: [ { provider: openai, model: gpt-5 } ]
    shadow: { model: candidate, percent: 5 }
  candidate:
    targets: [ { provider: anthropic, model: claude-sonnet-4-5 } ]
```

After a successful request, `percent` of the time, Roundhouse sends a copy
to the `candidate` model in the background (never streamed) and discards
the answer. The client is not delayed and never sees it. The copy is
recorded under the same application with the tags `shadow=candidate` and
`shadow_of=<original request id>`, and its prompt and answer are stored if
payload logging is on, so the two answers can be compared side by side.
Shadow copies cost real tokens and count toward the application's budget.
**Monitoring, Experiments** shows shadow volume, errors and spend.

## Feedback

Applications report how a request went:

```bash
curl https://llm.example.com/v1/feedback -H "Authorization: Bearer rh-live_..." \
  -d '{"request_id": "<the X-Request-Id of the request>", "score": 1, "comment": "solved it"}'
```

The score is any number your application uses (thumbs as 1 and -1, or 1
to 5). An application can only score its own requests; scoring again
replaces the score. **Monitoring, Experiments** and
`GET /admin/api/feedback?group_by=model|upstream_model|prompt_version|application`
show the number of scored requests, the average score, and the average
cost and latency of the same requests, so a cheaper model or a new prompt
version can be judged on results as well as price.
