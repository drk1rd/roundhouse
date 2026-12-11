# Roadmap

Roundhouse is below 1.0. The configuration format and admin API may still
change between minor versions; changes are listed in the
[changelog](../CHANGELOG.md).

## Planned

- **Per-key provider pinning**: limit an application to certain
  providers, for data residency.
- **Gemini's own API**, with its own authentication. Gemini works today
  through its OpenAI-compatible endpoint (see [providers](providers.md)),
  and through Vertex AI.

## Shipped in v0.2.0

Items that were on this list and are now in the release:

- **MCP gateway**: one endpoint for MCP tool servers, with tool access per
  application and every call recorded. See [MCP gateway](mcp.md).
- **Semantic cache**, with a similarity threshold per model. See
  [semantic cache](configuration.md#semantic-cache).
- **Response guardrails**: checks on model output as well as requests. See
  [guardrails](configuration.md#guardrails).
- **Helm chart** for Kubernetes. See [deployment](deployment.md).
- **Google Vertex AI** as a native provider, with service-account
  authentication. See [providers](providers.md#google-vertex-ai).
- **Single sign-on for the console** (OpenID Connect), with viewer,
  operator and admin roles and an audit log. See
  [single sign-on](configuration.md#single-sign-on).

## Not planned

- A playground. Roundhouse sits between applications and providers and
  keeps out of the application's own logic.
- A hosted version. Roundhouse is meant to run in your own infrastructure.

Suggestions are welcome as GitHub issues.
