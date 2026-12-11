-- Requests answered from the response cache (no upstream call).
ALTER TABLE requests ADD COLUMN cache_hit boolean NOT NULL DEFAULT false;
ALTER TABLE usage_hourly ADD COLUMN cache_hits bigint NOT NULL DEFAULT 0;
