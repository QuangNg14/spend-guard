package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/QuangNg14/spend-guard/policy"
	"github.com/QuangNg14/spend-guard/receipt"
)

// CorrectExpense fixes mis-extracted fields on a posted expense without editing the ledger: it reverses the
// active entry and, if the corrected expense is still within the policy version it was decided under, posts a
// corrected entry. Otherwise the expense ends reversed. Reusing a correction id returns without changes.
func CorrectExpense(ctx context.Context, db *pgxpool.Pool, expenseID, correctionID, actor, reason string, f receipt.Fields) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var status string
	var before receipt.Fields
	var date *string
	var version int64
	err = tx.QueryRow(ctx, `
		SELECT status, merchant, receipt_date, currency, amount_cents, policy_version
		FROM expenses WHERE id = $1 FOR UPDATE`, expenseID).
		Scan(&status, &before.Merchant, &date, &before.Currency, &before.TotalCents, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if date != nil {
		before.Date = *date
	}

	key := fmt.Sprintf("expense:%s:correction:%s", expenseID, correctionID)
	var applied bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ledger_entries WHERE idempotency_key = $1)`, key+":reversal").
		Scan(&applied); err != nil || applied {
		return err
	}
	if status != "posted" {
		return fmt.Errorf("%w: only posted expenses can be corrected; this one is %s", ErrConflict, status)
	}
	if f == before {
		return fmt.Errorf("%w: the correction changes nothing", ErrInvalid)
	}

	source := "expense:" + expenseID
	var active LedgerEntry
	if err := tx.QueryRow(ctx, `
		SELECT id, account, amount_cents, currency FROM ledger_entries l
		WHERE source = $1 AND reverses IS NULL AND NOT EXISTS (SELECT 1 FROM ledger_entries r WHERE r.reverses = l.id)`,
		source).Scan(&active.ID, &active.Account, &active.AmountCents, &active.Currency); err != nil {
		return fmt.Errorf("finding the active ledger entry: %w", err)
	}
	var reversal int64
	if err := tx.QueryRow(ctx, `
		INSERT INTO ledger_entries (idempotency_key, source, account, amount_cents, currency, reverses)
		VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`,
		key+":reversal", source, active.Account, -active.AmountCents, active.Currency, active.ID).Scan(&reversal); err != nil {
		return err
	}

	p, err := PolicyVersion(ctx, tx, version)
	if err != nil {
		return err
	}
	spend := f.Spend()
	d := policy.Evaluate(p, spend)
	status = "reversed"
	var corrected *int64
	if d.Outcome == policy.Approved {
		status = "posted"
		corrected = new(int64)
		if err := tx.QueryRow(ctx, `
			INSERT INTO ledger_entries (idempotency_key, source, account, amount_cents, currency)
			VALUES ($1, $2, $3, $4, $5) RETURNING id`,
			key+":entry", source, spend.Category, spend.AmountCents, spend.Currency).Scan(corrected); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE expenses SET merchant = $2, receipt_date = NULLIF($3, ''), currency = $4, amount_cents = $5,
		       category = $6, outcome = $7, reasons = $8, status = $9, updated_at = now()
		WHERE id = $1`,
		expenseID, f.Merchant, f.Date, f.Currency, f.TotalCents, spend.Category, d.Outcome, d.Reasons, status); err != nil {
		return err
	}
	if err := audit(ctx, tx, actor, "expense.corrected", source, map[string]any{
		"correctionId": correctionID, "reason": reason, "before": before, "after": f,
		"reversalEntry": reversal, "correctedEntry": corrected, "decision": d,
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
