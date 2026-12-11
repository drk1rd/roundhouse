-- Files and batches created through the gateway: which provider account
-- holds each, and which application owns it. Batch costs are recorded
-- once the batch completes.
CREATE TABLE provider_objects (
    id            text NOT NULL,
    kind          text NOT NULL CHECK (kind IN ('file', 'batch')),
    provider      text NOT NULL,
    key_label     text NOT NULL,
    virtual_key   text NOT NULL,
    status        text NOT NULL DEFAULT '',
    object        jsonb,
    input_tokens  bigint NOT NULL DEFAULT 0,
    output_tokens bigint NOT NULL DEFAULT 0,
    cost_usd      numeric(14, 6) NOT NULL DEFAULT 0,
    recorded      boolean NOT NULL DEFAULT false,
    deleted       boolean NOT NULL DEFAULT false,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (provider, id)
);
CREATE INDEX provider_objects_owner ON provider_objects (virtual_key, kind, created_at DESC);
CREATE INDEX provider_objects_open ON provider_objects (kind, status) WHERE NOT recorded;
