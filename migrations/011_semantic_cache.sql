-- Semantic cache: answers keyed by the embedding of their prompt, reused
-- for prompts that mean the same thing.
CREATE TABLE semantic_cache (
    id             bigserial PRIMARY KEY,
    scope          text NOT NULL,
    embedding      bytea NOT NULL,        -- float32 little-endian, unit length
    body           bytea NOT NULL,
    provider       text NOT NULL DEFAULT '',
    upstream_model text NOT NULL DEFAULT '',
    created_at     timestamptz NOT NULL DEFAULT now(),
    expires_at     timestamptz NOT NULL
);
CREATE INDEX semantic_cache_expires ON semantic_cache (expires_at);
CREATE INDEX semantic_cache_id ON semantic_cache (id);
