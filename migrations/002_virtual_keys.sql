-- Virtual keys managed through the admin API. Keys in the config file are
-- not stored here. Only SHA-256 hashes are kept.

CREATE TABLE virtual_keys (
    id                 uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    name               text        NOT NULL,
    key_hash           bytea       NOT NULL UNIQUE,
    key_prefix         text        NOT NULL,           -- first characters, for display
    prev_key_hash      bytea       UNIQUE,             -- previous secret during a rotation grace period
    prev_valid_until   timestamptz,
    models             text[]      NOT NULL DEFAULT '{}',  -- allowed model globs; empty = all
    tags               jsonb       NOT NULL DEFAULT '{}',
    rpm                integer     NOT NULL DEFAULT 0,      -- requests per minute; 0 = unlimited
    tpm                integer     NOT NULL DEFAULT 0,      -- tokens per minute; 0 = unlimited
    daily_budget_usd   numeric(20, 10),                     -- NULL = no budget
    monthly_budget_usd numeric(20, 10),
    budget_mode        text        NOT NULL DEFAULT 'hard' CHECK (budget_mode IN ('hard', 'soft')),
    expires_at         timestamptz,
    disabled           boolean     NOT NULL DEFAULT false,
    revoked_at         timestamptz,                         -- revoked keys are kept for history
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now()
);

-- A name can be reused once the old key is revoked.
CREATE UNIQUE INDEX virtual_keys_live_name ON virtual_keys (name) WHERE revoked_at IS NULL;
