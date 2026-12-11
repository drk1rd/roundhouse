-- Providers and models added at runtime from the console or admin API.
-- Provider keys are encrypted (AES-256-GCM) with server.secret_key, which
-- is never stored here.
CREATE TABLE providers (
    name       text PRIMARY KEY,
    spec       jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE provider_keys (
    provider   text NOT NULL REFERENCES providers (name) ON DELETE CASCADE,
    label      text NOT NULL,
    secret     bytea NOT NULL,
    hint       text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (provider, label)
);

CREATE TABLE models (
    alias      text PRIMARY KEY,
    spec       jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- Per-application endpoint URLs. Only the SHA-256 of the URL token is kept.
ALTER TABLE virtual_keys
    ADD COLUMN endpoint_hash  bytea UNIQUE,
    ADD COLUMN endpoint_hint  text,
    ADD COLUMN endpoint_mode  text NOT NULL DEFAULT 'off';
