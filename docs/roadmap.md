# Roadmap

Roundhouse is below 1.0. The configuration format and admin API may still
change between minor versions; changes are listed in the
[changelog](../CHANGELOG.md).

## Planned

- **MCP gateway.** One endpoint for MCP tool servers, with per-key access,
  usage records and audit of tool calls.
- **Semantic cache.** Answer near-identical prompts from the cache, with a
  similarity threshold per model.
- **Response guardrails.** Check model output as well as requests.
- **Helm chart** and Kubernetes examples.
- **More native providers.** Google Vertex AI and Gemini's own API, with
  their own authentication.
- **Single sign-on for the console** (OIDC) and admin roles.
- **Per-key provider pinning**: limit a key to certain providers, for data
  residency.

## Not planned

- Prompt management or a playground. Roundhouse sits between applications
  and providers and keeps out of the application's own logic.
- A hosted version. Roundhouse is meant to run in your own infrastructure.

Suggestions are welcome as GitHub issues.
