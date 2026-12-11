-- Stored request and response bodies (payload logging, off by default).
CREATE TABLE request_payloads (
    request_id         uuid PRIMARY KEY,
    created_at         timestamptz NOT NULL,
    request            text,
    response           text,
    request_truncated  boolean NOT NULL DEFAULT false,
    response_truncated boolean NOT NULL DEFAULT false
);
CREATE INDEX request_payloads_created_at ON request_payloads (created_at);
