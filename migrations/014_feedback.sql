-- Scores applications report for their own requests, to compare models,
-- prompt versions and shadow candidates by outcome as well as cost.
CREATE TABLE request_feedback (
    request_id  uuid NOT NULL,
    virtual_key text NOT NULL,
    score       double precision NOT NULL,
    comment     text NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (request_id)
);
CREATE INDEX request_feedback_key ON request_feedback (virtual_key, created_at DESC);
