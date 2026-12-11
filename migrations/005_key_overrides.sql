-- Keys allowed to override routing per request (X-Gateway-Route,
-- X-Gateway-No-Fallback).
ALTER TABLE virtual_keys ADD COLUMN allow_overrides boolean NOT NULL DEFAULT false;
