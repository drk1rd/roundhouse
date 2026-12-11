# MCP gateway

Roundhouse can sit in front of your MCP (Model Context Protocol) servers the
same way it sits in front of model providers. Applications connect to one
MCP endpoint with their own API key. Roundhouse:

- lists the tools of every MCP server behind it together, named
  `server__tool` (for example `github__create_issue`);
- shows each application only the tools it is allowed to use, and refuses
  calls to any other;
- adds each server's credentials, so applications never hold them;
- records every tool call in the request log and usage reports, like a
  model request: application, tags, tool, server, status and duration, and
  the arguments and result if [payload logging](configuration.md#payloads)
  is on for that application.

## Connecting an application

The endpoint is `https://llm.example.com/mcp`, speaking the Streamable HTTP
transport (JSON-RPC over POST). Authenticate with the application's key:

```json
{
  "mcpServers": {
    "roundhouse": {
      "url": "https://llm.example.com/mcp",
      "headers": { "Authorization": "Bearer rh-live_..." }
    }
  }
}
```

An application with a private URL uses `<private URL>/mcp` instead, with or
without its key depending on its [connection mode](api.md#connecting-applications).

The gateway is stateless: it does not issue session ids and does not offer
a server-to-client stream, so `GET /mcp` answers 405, as the transport
allows. It supports `initialize`, `ping`, `tools/list` and `tools/call`;
`resources/list` and `prompts/list` answer with empty lists.

## Adding MCP servers

From the console: **Configuration, MCP servers, Add MCP server**. Give it a
name (the tool prefix), its Streamable HTTP URL and any headers it needs,
such as `Authorization`. **Test connection** lists its tools before you save.
Headers are stored encrypted under `server.secret_key` and are never shown
again. Changes apply at once on every instance.

Or in the config file:

```yaml
mcp_servers:
  github:
    url: https://api.githubcopilot.com/mcp/
    headers: { Authorization: "Bearer ${GITHUB_MCP_TOKEN}" }
    tools: [ "get_*", "search_*", "list_*" ]   # offer only these; empty = all
  docs:
    url: http://docs-mcp:8000/mcp
```

`tools` limits what a server offers to anyone. Servers that only run over
stdio can be put behind an HTTP bridge such as `supergateway` or
`mcp-proxy`.

## Limiting tools per application

Each application has **Allowed MCP tools**: globs on `server__tool`. Empty
allows every tool the servers offer.

```yaml
virtual_keys:
  - name: support-bot
    key_sha256: ...
    mcp_tools: [ "docs__*", "github__get_issue" ]
```

From the admin API, set `mcp_tools` on `POST /admin/api/keys` or
`PATCH /admin/api/keys/{name}`.

## What is recorded

Each `tools/call` becomes a request record with endpoint `mcp`, model
`server__tool`, provider `server`, and status:

| Status | Meaning |
|---|---|
| `ok` | The server ran the tool. If the tool itself reported a failure (`isError`), the error class is `tool_error`. |
| `error`, `tool_not_allowed` | The application may not use that tool. The server was not called. |
| `error`, `unknown_tool` | No such server or tool. |
| `error`, `tool_rpc_error` | The server answered with a JSON-RPC error. |
| `error`, `upstream_error` | The server could not be reached or failed. |

Filter the request log by endpoint, or group usage by application and model
to see which tools each application calls.

## Admin API

| Method and path | |
|---|---|
| `GET /admin/api/settings/mcp` | Servers, their tools, connection state and header hints. `?refresh=1` asks every server again. |
| `POST /admin/api/settings/mcp` | Add: `{"name", "url", "headers": {...}, "tools": [...]}`. |
| `PUT /admin/api/settings/mcp/{name}` | Change. Omit `headers` to keep the stored ones. |
| `DELETE /admin/api/settings/mcp/{name}` | Remove. |
| `POST /admin/api/settings/mcp/{name}/refresh` | List the server's tools again. |
| `POST /admin/api/settings/test-mcp` | Connect to an unsaved server and list its tools. |
