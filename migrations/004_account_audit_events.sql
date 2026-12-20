-- Audit trail for auth/account events (starting with anonymizing account
-- deletion) alongside the existing match event log.

CREATE TABLE audit_events (
    id uuid PRIMARY KEY,
    user_id uuid REFERENCES users (id),
    type text NOT NULL
        CONSTRAINT audit_events_type_check
        CHECK (type IN ('account_deleted')),
    data jsonb NOT NULL DEFAULT '{}'::jsonb
        CONSTRAINT audit_events_data_object_check
        CHECK (jsonb_typeof(data) = 'object'),
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX audit_events_user_id_created_at_idx ON audit_events (user_id, created_at DESC);
CREATE INDEX audit_events_type_created_at_idx ON audit_events (type, created_at DESC);

---- create above / drop below ----

DROP TABLE IF EXISTS audit_events;
