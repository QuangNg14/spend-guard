-- +goose Up
-- People who sign in to the UI. Everyone may submit their own expenses; roles add the rest.
-- Only a SHA-256 of each bearer token is kept.
CREATE TABLE people (
    id           text PRIMARY KEY CHECK (id = lower(id)),
    roles        text[] NOT NULL CHECK (roles <@ ARRAY['admin', 'approver', 'finance', 'operator']),
    token_sha256 bytea NOT NULL UNIQUE,
    expires_at   timestamptz NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now()
);

ALTER TABLE api_clients ADD COLUMN expires_at timestamptz NOT NULL DEFAULT now() + interval '90 days';
ALTER TABLE api_clients ALTER COLUMN expires_at DROP DEFAULT;

-- An employee's own expenses, newest first.
CREATE INDEX expenses_by_employee ON expenses (lower(employee), created_at DESC);
