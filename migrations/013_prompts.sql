-- Prompt templates: versioned messages applications refer to by name, with
-- a live version and an optional canary that gets a share of traffic.
CREATE TABLE prompts (
    name           text PRIMARY KEY,
    description    text NOT NULL DEFAULT '',
    live_version   integer,
    canary_version integer,
    canary_percent integer NOT NULL DEFAULT 0 CHECK (canary_percent BETWEEN 0 AND 100),
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE prompt_versions (
    prompt     text NOT NULL REFERENCES prompts (name) ON DELETE CASCADE,
    version    integer NOT NULL,
    template   jsonb NOT NULL,      -- {"messages": [...], "model": "...", "params": {...}}
    note       text NOT NULL DEFAULT '',
    created_by text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (prompt, version)
);
