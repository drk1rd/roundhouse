-- Who changed what through the admin API and console, and sign-ins.
CREATE TABLE audit_log (
    id          bigserial PRIMARY KEY,
    at          timestamptz NOT NULL DEFAULT now(),
    actor       text NOT NULL,        -- email, or "admin token"
    via         text NOT NULL,        -- token | sso
    role        text NOT NULL DEFAULT '',
    action      text NOT NULL,        -- e.g. "POST /admin/api/keys" or "sso.login"
    target      text NOT NULL DEFAULT '',
    status      int  NOT NULL,
    ip          text NOT NULL DEFAULT '',
    detail      jsonb
);
CREATE INDEX audit_log_at ON audit_log (at DESC);
CREATE INDEX audit_log_actor ON audit_log (actor, at DESC);
