-- +goose Up
-- Monthly budget per category, in cents. The default lets a server from before this migration keep saving policies
-- while a deployment replaces it.
ALTER TABLE policy_versions ADD COLUMN monthly_budgets jsonb NOT NULL DEFAULT '{}';

-- What each account booked in each month (UTC), kept by the database so that every way of writing to the ledger
-- counts. Adding up the ledger instead would make each decision slower as the month goes on.
CREATE TABLE ledger_totals (
    account      text NOT NULL,
    month        date NOT NULL,
    currency     text NOT NULL,
    amount_cents bigint NOT NULL,
    PRIMARY KEY (account, month, currency)
);

-- +goose StatementBegin
CREATE FUNCTION add_to_ledger_total() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO ledger_totals AS t (account, month, currency, amount_cents)
    SELECT account, date_trunc('month', created_at AT TIME ZONE 'UTC'), currency, sum(amount_cents)
    FROM added GROUP BY 1, 2, 3 ORDER BY 1, 2, 3
    ON CONFLICT (account, month, currency) DO UPDATE SET amount_cents = t.amount_cents + EXCLUDED.amount_cents;
    RETURN NULL;
END
$$;
-- +goose StatementEnd

-- Creating the trigger waits for writers and blocks new ones until this commits, so no entry is missed or counted twice.
CREATE TRIGGER ledger_totals_add AFTER INSERT ON ledger_entries
    REFERENCING NEW TABLE AS added FOR EACH STATEMENT EXECUTE FUNCTION add_to_ledger_total();

INSERT INTO ledger_totals (account, month, currency, amount_cents)
SELECT account, date_trunc('month', created_at AT TIME ZONE 'UTC'), currency, sum(amount_cents)
FROM ledger_entries GROUP BY 1, 2, 3;

-- Expenses still in progress, which stay few however large the table grows.
CREATE INDEX expenses_open ON expenses (status, updated_at)
    WHERE status IN ('submitted', 'needs_approval', 'escalated', 'approved');
