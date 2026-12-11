-- MCP servers added from the console, and which tools each application may
-- call through the MCP gateway (globs on "server__tool"; empty = all).
CREATE TABLE mcp_servers (
    name        text PRIMARY KEY,
    url         text NOT NULL,
    headers     bytea,                 -- sealed JSON object of header -> value
    header_hint jsonb NOT NULL DEFAULT '{}'::jsonb,
    tools       text[] NOT NULL DEFAULT '{}',
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);

ALTER TABLE virtual_keys ADD COLUMN mcp_tools text[] NOT NULL DEFAULT '{}';
