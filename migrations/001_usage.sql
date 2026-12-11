-- Usage history: one row per request, plus hourly rollups.

CREATE TABLE requests (
    id                uuid        NOT NULL,
    created_at        timestamptz NOT NULL,
    trace_id          text        NOT NULL DEFAULT '',
    virtual_key       text        NOT NULL,
    tags              jsonb       NOT NULL DEFAULT '{}',
    requested_model   text        NOT NULL,
    route             text        NOT NULL DEFAULT '',  -- the alias that matched, e.g. "openrouter/*"
    provider          text        NOT NULL DEFAULT '',
    upstream_model    text        NOT NULL DEFAULT '',
    provider_key      text        NOT NULL DEFAULT '',  -- key label, never the secret
    attempts          smallint    NOT NULL DEFAULT 0,   -- upstream calls made
    fallback_chain    jsonb       NOT NULL DEFAULT '[]', -- every attempt and skipped target
    status            text        NOT NULL,             -- ok | error | partial | cancelled
    http_status       smallint    NOT NULL DEFAULT 0,
    error_class       text        NOT NULL DEFAULT '',
    error_message     text        NOT NULL DEFAULT '',
    stream            boolean     NOT NULL DEFAULT false,
    ttft_ms           real,
    latency_ms        real        NOT NULL DEFAULT 0,
    prompt_tokens     integer     NOT NULL DEFAULT 0,
    completion_tokens integer     NOT NULL DEFAULT 0,
    cached_tokens     integer     NOT NULL DEFAULT 0,
    reasoning_tokens  integer     NOT NULL DEFAULT 0,
    cost_usd          numeric(20, 10),
    cost_source       text        NOT NULL DEFAULT '',  -- provider | catalog | ''
    client_ip         text        NOT NULL DEFAULT '',
    user_agent        text        NOT NULL DEFAULT '',
    PRIMARY KEY (created_at, id)
) PARTITION BY RANGE (created_at);

-- Rows whose month has no partition yet land here instead of failing.
CREATE TABLE requests_default PARTITION OF requests DEFAULT;

CREATE INDEX requests_key_time   ON requests (virtual_key, created_at DESC);
CREATE INDEX requests_model_time ON requests (requested_model, created_at DESC);
CREATE INDEX requests_id         ON requests (id);
CREATE INDEX requests_problems   ON requests (created_at DESC) WHERE status <> 'ok';

-- Hourly totals per key, model and provider. The dashboard and usage API
-- read these, so charts stay fast over years of data. Kept forever.
CREATE TABLE usage_hourly (
    hour              timestamptz NOT NULL,
    virtual_key       text        NOT NULL,
    requested_model   text        NOT NULL,
    provider          text        NOT NULL,
    upstream_model    text        NOT NULL,
    requests          bigint      NOT NULL DEFAULT 0,
    errors            bigint      NOT NULL DEFAULT 0,  -- status error or partial
    fallbacks         bigint      NOT NULL DEFAULT 0,  -- needed more than the first choice
    stream_requests   bigint      NOT NULL DEFAULT 0,
    prompt_tokens     bigint      NOT NULL DEFAULT 0,
    completion_tokens bigint      NOT NULL DEFAULT 0,
    cached_tokens     bigint      NOT NULL DEFAULT 0,
    reasoning_tokens  bigint      NOT NULL DEFAULT 0,
    cost_usd          numeric(24, 10) NOT NULL DEFAULT 0,
    latency_ms_sum    double precision NOT NULL DEFAULT 0,
    ttft_ms_sum       double precision NOT NULL DEFAULT 0,
    PRIMARY KEY (hour, virtual_key, requested_model, provider, upstream_model)
);

-- Hourly totals per tag (key=value), for "which team / feature spends what".
CREATE TABLE usage_hourly_tags (
    hour              timestamptz NOT NULL,
    tag_key           text        NOT NULL,
    tag_value         text        NOT NULL,
    virtual_key       text        NOT NULL,
    requests          bigint      NOT NULL DEFAULT 0,
    errors            bigint      NOT NULL DEFAULT 0,
    prompt_tokens     bigint      NOT NULL DEFAULT 0,
    completion_tokens bigint      NOT NULL DEFAULT 0,
    cost_usd          numeric(24, 10) NOT NULL DEFAULT 0,
    PRIMARY KEY (hour, tag_key, tag_value, virtual_key)
);
