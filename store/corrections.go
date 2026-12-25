package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/QuangNg14/spend-guard/policy"
	"github.com/QuangNg14/spend-guard/receipt"
)

// CorrectExpense fixes mis-extracted fields on a posted expense without editing the ledger: it reverses the
// active entry and, if the corrected expense is still within the policy version it was decided under, posts a
// corrected entry. Otherwise the expense ends reversed. Retrying a correction id with the same fields and reason
// changes nothing; reusing it with different content is a conflict.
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
		SELECT status, COALESCE(merchant, ''), receipt_date, COALESCE(currency, ''), COALESCE(amount_cents, 0),
		       COALESCE(policy_version, 0)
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

	requested, err := json.Marshal(f)
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO corrections (expense_id, correction_id, actor, reason, fields) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (expense_id, correction_id) DO NOTHING`, expenseID, correctionID, actor, reason, requested)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		var priorReason string
		var prior receipt.Fields
		if err := tx.QueryRow(ctx, `SELECT reason, fields FROM corrections WHERE expense_id = $1 AND correction_id = $2`,
			expenseID, correctionID).Scan(&priorReason, &prior); err != nil {
			return err
		}
		if priorReason != reason || prior != f {
			return fmt.Errorf("%w: correction %s was already applied with different content", ErrConflict, correctionID)
		}
		return nil
	}
	if status != "posted" {
		return fmt.Errorf("%w: only posted expenses can be corrected; this one is %s", ErrConflict, status)
	}
	if f == before {
		return fmt.Errorf("%w: the correction changes nothing", ErrInvalid)
	}

	// Quoting keeps the key unambiguous whatever characters the two ids contain.
	key := fmt.Sprintf("correction:%q:%q", expenseID, correctionID)
	source := "expense:" + expenseID
	var active LedgerEntry
	if err := tx.QueryRow(ctx, `
		SELECT id, account, amount_cents, currency FROM ledger_entries l
		WHERE source = $1 AND reverses IS NULL AND NOT EXISTS (SELECT 1 FROM ledger_entries r WHERE r.reverses = l.id)`,
		source).Scan(&active.ID, &active.Account, &active.AmountCents, &active.Currency); err != nil {
		return fmt.Errorf("finding the active ledger entry: %w", err)
	}
	spend := f.Spend()
	if err := lockCategories(ctx, tx, active.Account, spend.Category); err != nil {
		return err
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
	p.MonthlyBudgets = nil // The money is already spent; correcting the record cannot be refused for lack of budget.
	d := policy.Evaluate(p, spend, 0)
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
