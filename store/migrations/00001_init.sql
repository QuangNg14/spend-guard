-- +goose Up
-- Policy versions, card transactions, ledger entries and the audit log are append-only.

-- +goose StatementBegin
CREATE FUNCTION reject_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION '% is append-only', TG_TABLE_NAME;
END
$$;
-- +goose StatementEnd

CREATE TABLE policy_versions (
    version                bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    -- Each edit names the version it replaced; UNIQUE rejects a second edit made from the same stale version.
    previous_version       bigint UNIQUE REFERENCES policy_versions (version),
    category_limits        jsonb NOT NULL,
    blocked_merchants      text[] NOT NULL,
    receipt_required_cents bigint NOT NULL CHECK (receipt_required_cents >= 0),
    created_by             text NOT NULL,
    created_at             timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE card_transactions (
    id               text PRIMARY KEY,
    merchant         text NOT NULL,
    category         text NOT NULL,
    amount_cents     bigint NOT NULL CHECK (amount_cents > 0),
    currency         text NOT NULL,
    outcome          text NOT NULL CHECK (outcome IN ('approved', 'needs_approval', 'declined')),
    receipt_required boolean NOT NULL,
    reasons          text[] NOT NULL,
    policy_version   bigint NOT NULL REFERENCES policy_versions (version),
    created_at       timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE ledger_entries (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    idempotency_key text NOT NULL UNIQUE,
    source          text NOT NULL,
    account         text NOT NULL,
    amount_cents    bigint NOT NULL CHECK (amount_cents <> 0),
    currency        text NOT NULL,
    reverses        bigint UNIQUE REFERENCES ledger_entries (id),
    created_at      timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE audit_log (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    actor      text NOT NULL,
    action     text NOT NULL,
    subject    text NOT NULL,
    detail     jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

-- Current state of each expense workflow; its history lives in ledger_entries and audit_log.
CREATE TABLE expenses (
    id             text PRIMARY KEY,
    employee       text NOT NULL,
    receipt_text   text NOT NULL,
    status         text NOT NULL DEFAULT 'submitted'
        CHECK (status IN ('submitted', 'needs_approval', 'escalated', 'approved', 'rejected', 'declined', 'needs_receipt', 'posted', 'reversed')),
    merchant       text,
    receipt_date   text,
    currency       text,
    amount_cents   bigint,
    explanation    text,
    category       text,
    outcome        text,
    reasons        text[],
    policy_version bigint REFERENCES policy_versions (version),
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now()
);

-- Agents calling the v1 API. Only a SHA-256 of each bearer token is kept.
CREATE TABLE api_clients (
    id           text PRIMARY KEY,
    token_sha256 bytea NOT NULL UNIQUE,
    scopes       text[] NOT NULL CHECK (scopes <@ ARRAY['check_policy', 'submit_expense']),
    created_at   timestamptz NOT NULL DEFAULT now()
);

-- What each operator correction asked for; the key lets a retry be recognised and a reused id with new content refused.
CREATE TABLE corrections (
    expense_id    text NOT NULL REFERENCES expenses (id),
    correction_id text NOT NULL,
    actor         text NOT NULL,
    reason        text NOT NULL,
    fields        jsonb NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (expense_id, correction_id)
);

CREATE TRIGGER policy_versions_append_only BEFORE UPDATE OR DELETE ON policy_versions
    FOR EACH ROW EXECUTE FUNCTION reject_change();
CREATE TRIGGER card_transactions_append_only BEFORE UPDATE OR DELETE ON card_transactions
    FOR EACH ROW EXECUTE FUNCTION reject_change();
CREATE TRIGGER ledger_entries_append_only BEFORE UPDATE OR DELETE ON ledger_entries
    FOR EACH ROW EXECUTE FUNCTION reject_change();
CREATE TRIGGER audit_log_append_only BEFORE UPDATE OR DELETE ON audit_log
    FOR EACH ROW EXECUTE FUNCTION reject_change();
CREATE TRIGGER corrections_append_only BEFORE UPDATE OR DELETE ON corrections
    FOR EACH ROW EXECUTE FUNCTION reject_change();
CREATE TRIGGER policy_versions_no_truncate BEFORE TRUNCATE ON policy_versions
    FOR EACH STATEMENT EXECUTE FUNCTION reject_change();
CREATE TRIGGER card_transactions_no_truncate BEFORE TRUNCATE ON card_transactions
    FOR EACH STATEMENT EXECUTE FUNCTION reject_change();
CREATE TRIGGER ledger_entries_no_truncate BEFORE TRUNCATE ON ledger_entries
    FOR EACH STATEMENT EXECUTE FUNCTION reject_change();
CREATE TRIGGER audit_log_no_truncate BEFORE TRUNCATE ON audit_log
    FOR EACH STATEMENT EXECUTE FUNCTION reject_change();

INSERT INTO policy_versions (category_limits, blocked_merchants, receipt_required_cents, created_by)
VALUES ('{"meals": 7500, "travel": 50000, "lodging": 30000, "software": 20000, "office": 15000}', '{}', 2500, 'seed');
