-- Teams and customers above applications, with their own limits and
-- budgets, and tiers: named limit templates for applications.
CREATE TABLE groups (
    name               text PRIMARY KEY,
    kind               text NOT NULL CHECK (kind IN ('team', 'customer')),
    parent             text REFERENCES groups (name) ON DELETE SET NULL,
    tags               jsonb NOT NULL DEFAULT '{}'::jsonb,
    rpm                integer NOT NULL DEFAULT 0,
    tpm                integer NOT NULL DEFAULT 0,
    daily_budget_usd   numeric(14, 6),
    monthly_budget_usd numeric(14, 6),
    budget_mode        text NOT NULL DEFAULT 'hard',
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE tiers (
    name               text PRIMARY KEY,
    description        text NOT NULL DEFAULT '',
    rpm                integer NOT NULL DEFAULT 0,
    tpm                integer NOT NULL DEFAULT 0,
    daily_budget_usd   numeric(14, 6),
    monthly_budget_usd numeric(14, 6),
    budget_mode        text NOT NULL DEFAULT 'hard',
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now()
);

ALTER TABLE virtual_keys
    ADD COLUMN group_name text REFERENCES groups (name) ON DELETE SET NULL,
    ADD COLUMN tier text REFERENCES tiers (name) ON DELETE SET NULL;
