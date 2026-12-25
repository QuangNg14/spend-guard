package store

import (
	"context"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/QuangNg14/spend-guard/policy"
)

// decisionTx reads committed data, so a decision that waited for the budget lock sees what the holder committed.
var decisionTx = pgx.TxOptions{IsoLevel: pgx.ReadCommitted}

// lockCategories makes other decisions and corrections in these categories wait until the transaction ends. Every
// caller locks in the same order, so two of them cannot each hold what the other needs. The first key is arbitrary.
func lockCategories(ctx context.Context, tx pgx.Tx, categories ...string) error {
	_, err := tx.Exec(ctx, `
		SELECT pg_advisory_xact_lock(7355609, h) FROM (SELECT DISTINCT hashtext(c) AS h FROM unnest($1::text[]) c ORDER BY h) o`,
		categories)
	return err
}

// decide evaluates a spend under the current policy inside the transaction that will record the decision. If its
// category has a budget it takes the category's lock; otherwise two spends could each see the same money left and
// both be approved.
func decide(ctx context.Context, tx pgx.Tx, s policy.Spend) (policy.Decision, error) {
	p, err := CurrentPolicy(ctx, tx)
	if err != nil {
		return policy.Decision{}, err
	}
	if _, ok := p.MonthlyBudgets[s.Category]; !ok {
		return policy.Evaluate(p, s, 0), nil
	}
	if err := lockCategories(ctx, tx, s.Category); err != nil {
		return policy.Decision{}, err
	}
	spent, err := monthSpent(ctx, tx, s.Category)
	return policy.Evaluate(p, s, spent), err
}

// CheckPolicy says what the current policy would decide, without recording anything or reserving any budget.
func CheckPolicy(ctx context.Context, db *pgxpool.Pool, s policy.Spend) (policy.Decision, error) {
	p, err := CurrentPolicy(ctx, db)
	if err != nil {
		return policy.Decision{}, err
	}
	var spent int64
	if _, ok := p.MonthlyBudgets[s.Category]; ok {
		if spent, err = monthSpent(ctx, db, s.Category); err != nil {
			return policy.Decision{}, err
		}
	}
	return policy.Evaluate(p, s, spent), nil
}

// monthSpent is what a category booked in the ledger this calendar month (UTC) plus what is approved but not booked
// yet, in US dollars. It is one statement on purpose: an expense moves from the second part to the first when it
// posts, and two statements could miss it in between.
func monthSpent(ctx context.Context, q querier, category string) (int64, error) {
	var cents int64
	err := q.QueryRow(ctx, `
		SELECT (COALESCE((
			SELECT amount_cents FROM ledger_totals
			WHERE account = $1 AND currency = 'USD' AND month = date_trunc('month', now() AT TIME ZONE 'UTC')), 0)
		+ COALESCE((
			SELECT sum(amount_cents) FROM expenses
			WHERE status = 'approved' AND category = $1 AND currency = 'USD'), 0))::bigint`, category).Scan(&cents)
	return cents, err
}

// BudgetUse is what a category has used of its budget this month.
type BudgetUse struct {
	Category    string `json:"category"`
	BudgetCents int64  `json:"budgetCents"`
	SpentCents  int64  `json:"spentCents"`
}

// Budgets lists the current policy's budgets by category.
func Budgets(ctx context.Context, db *pgxpool.Pool) ([]BudgetUse, error) {
	p, err := CurrentPolicy(ctx, db)
	if err != nil {
		return nil, err
	}
	uses := []BudgetUse{}
	for _, c := range slices.Sorted(maps.Keys(p.MonthlyBudgets)) {
		spent, err := monthSpent(ctx, db, c)
		if err != nil {
			return nil, err
		}
		uses = append(uses, BudgetUse{Category: c, BudgetCents: p.MonthlyBudgets[c], SpentCents: spent})
	}
	return uses, nil
}
