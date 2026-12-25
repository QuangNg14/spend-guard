package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/QuangNg14/spend-guard/policy"
	"github.com/QuangNg14/spend-guard/receipt"
)

type Expense struct {
	ID          string           `json:"id"`
	Employee    string           `json:"employee"`
	Status      string           `json:"status"`
	Fields      *receipt.Fields  `json:"fields"`
	Explanation string           `json:"explanation"`
	Category    string           `json:"category"`
	Decision    *policy.Decision `json:"decision"`
	CreatedAt   time.Time        `json:"createdAt"`
	UpdatedAt   time.Time        `json:"updatedAt"`
}

type ExpenseDetail struct {
	Expense
	ReceiptText string        `json:"receiptText"`
	Ledger      []LedgerEntry `json:"ledger"`
	Audit       []AuditEntry  `json:"audit"`
}

// CreateExpense stores a submitted receipt and reports whether it is new. Resubmitting the same id and content is a no-op.
func CreateExpense(ctx context.Context, db *pgxpool.Pool, id, employee, text string) (bool, error) {
	tag, err := db.Exec(ctx, `
		INSERT INTO expenses (id, employee, receipt_text) VALUES ($1, $2, $3) ON CONFLICT (id) DO NOTHING`,
		id, employee, text)
	if err != nil || tag.RowsAffected() == 1 {
		return err == nil, err
	}
	var priorEmployee, priorText string
	if err := db.QueryRow(ctx, `SELECT employee, receipt_text FROM expenses WHERE id = $1`, id).
		Scan(&priorEmployee, &priorText); err != nil {
		return false, err
	}
	if priorEmployee != employee || priorText != text {
		return false, ErrConflict
	}
	return false, nil
}

// Statuses of an expense that still has work to do: the system's, and a person's.
var (
	SystemStatuses = []string{"submitted", "approved"}
	PeopleStatuses = []string{"needs_approval", "escalated"}
)

// Untouched lists the expenses in the given statuses that have not changed for longer than age, oldest first.
func Untouched(ctx context.Context, db *pgxpool.Pool, statuses []string, age time.Duration) ([]string, error) {
	rows, err := db.Query(ctx, `
		SELECT id FROM expenses
		WHERE status IN ('submitted', 'needs_approval', 'escalated', 'approved') AND status = ANY($1)
		  AND updated_at < now() - $2::interval
		ORDER BY updated_at`, statuses, age)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// OpenExpenses counts the expenses in each unfinished status, and how many the system rather than a person has left
// untouched for an hour.
func OpenExpenses(ctx context.Context, db *pgxpool.Pool) (byStatus map[string]int64, stuck int64, err error) {
	byStatus = map[string]int64{"submitted": 0, "needs_approval": 0, "escalated": 0, "approved": 0}
	rows, err := db.Query(ctx, `
		SELECT status, count(*),
		       count(*) FILTER (WHERE status IN ('submitted', 'approved') AND updated_at < now() - interval '1 hour')
		FROM expenses WHERE status IN ('submitted', 'needs_approval', 'escalated', 'approved') GROUP BY status`)
	if err != nil {
		return nil, 0, err
	}
	var status string
	var n, late int64
	_, err = pgx.ForEachRow(rows, []any{&status, &n, &late}, func() error {
		byStatus[status] = n
		stuck += late
		return nil
	})
	return byStatus, stuck, err
}

func ReceiptText(ctx context.Context, db *pgxpool.Pool, id string) (string, error) {
	var text string
	err := db.QueryRow(ctx, `SELECT receipt_text FROM expenses WHERE id = $1`, id).Scan(&text)
	return text, err
}

// SaveExtraction records extracted fields until the expense has been decided.
func SaveExtraction(ctx context.Context, db *pgxpool.Pool, id string, x receipt.Extraction) error {
	_, err := db.Exec(ctx, `
		UPDATE expenses SET merchant = $2, receipt_date = NULLIF($3, ''), currency = $4, amount_cents = $5,
		       explanation = $6, updated_at = now()
		WHERE id = $1 AND status = 'submitted'`,
		id, x.Merchant, x.Date, x.Currency, x.TotalCents, x.Explanation)
	return err
}

// DecideExpense evaluates the spend once; a retry returns the recorded decision even if the policy changed since,
// or approved if a person has approved the expense since.
func DecideExpense(ctx context.Context, db *pgxpool.Pool, id string, s policy.Spend) (policy.Decision, error) {
	tx, err := db.BeginTx(ctx, decisionTx)
	if err != nil {
		return policy.Decision{}, err
	}
	defer tx.Rollback(ctx)

	var d policy.Decision
	var status string
	var outcome *string
	var version *int64
	if err := tx.QueryRow(ctx, `SELECT status, outcome, reasons, policy_version FROM expenses WHERE id = $1 FOR UPDATE`, id).
		Scan(&status, &outcome, &d.Reasons, &version); err != nil {
		return d, err
	}
	if outcome != nil {
		d.Outcome, d.PolicyVersion = policy.Outcome(*outcome), *version
		if status == "approved" {
			d.Outcome = policy.Approved
		}
		return d, nil
	}
	if d, err = decide(ctx, tx, s); err != nil {
		return d, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE expenses SET category = $2, outcome = $3, reasons = $4, policy_version = $5, status = $3, updated_at = now()
		WHERE id = $1`, id, s.Category, d.Outcome, d.Reasons, d.PolicyVersion); err != nil {
		return d, err
	}
	return d, tx.Commit(ctx)
}

func EscalateExpense(ctx context.Context, db *pgxpool.Pool, id string) error {
	return transition(ctx, db, id, "escalated", []string{"needs_approval"}, "system", map[string]any{"to": "finance"})
}

func RecordApproval(ctx context.Context, db *pgxpool.Pool, id string, approved bool, approver, note string) error {
	status := "rejected"
	if approved {
		status = "approved"
	}
	return transition(ctx, db, id, status, []string{"needs_approval", "escalated"}, approver, map[string]any{"note": note})
}

// transition moves an expense between states and audits the move; repeating it changes nothing.
func transition(ctx context.Context, db *pgxpool.Pool, id, to string, from []string, actor string, detail map[string]any) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE expenses SET status = $2, updated_at = now() WHERE id = $1 AND status = ANY($3)`, id, to, from)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		if err := audit(ctx, tx, actor, "expense."+to, "expense:"+id, detail); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// PostExpense writes the approved expense to the ledger at most once, keyed by the expense id.
func PostExpense(ctx context.Context, db *pgxpool.Pool, id string) (int64, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	var status, account, currency string
	var amount int64
	if err := tx.QueryRow(ctx, `
		SELECT status, COALESCE(NULLIF(category, ''), 'uncategorized'), currency, amount_cents
		FROM expenses WHERE id = $1 FOR UPDATE`, id).
		Scan(&status, &account, &currency, &amount); err != nil {
		return 0, err
	}
	if status != "approved" && status != "posted" {
		return 0, fmt.Errorf("%w: expense %s is %s, not approved", ErrInvalid, id, status)
	}
	key := "expense:" + id
	if _, err := tx.Exec(ctx, `
		INSERT INTO ledger_entries (idempotency_key, source, account, amount_cents, currency)
		VALUES ($1, $1, $2, $3, $4) ON CONFLICT (idempotency_key) DO NOTHING`, key, account, amount, currency); err != nil {
		return 0, err
	}
	var entry int64
	if err := tx.QueryRow(ctx, `SELECT id FROM ledger_entries WHERE idempotency_key = $1`, key).Scan(&entry); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `UPDATE expenses SET status = 'posted', updated_at = now() WHERE id = $1`, id); err != nil {
		return 0, err
	}
	return entry, tx.Commit(ctx)
}

const expenseColumns = `
	SELECT id, employee, status, merchant, receipt_date, currency, amount_cents, explanation, category,
	       outcome, reasons, policy_version, created_at, updated_at
	FROM expenses`

func scanExpense(row pgx.Row) (Expense, error) {
	var e Expense
	var merchant, date, currency, explanation, category, outcome *string
	var amount, version *int64
	var reasons []string
	err := row.Scan(&e.ID, &e.Employee, &e.Status, &merchant, &date, &currency, &amount, &explanation, &category,
		&outcome, &reasons, &version, &e.CreatedAt, &e.UpdatedAt)
	if err != nil {
		return e, err
	}
	if merchant != nil {
		e.Fields = &receipt.Fields{Merchant: *merchant, Currency: *currency, TotalCents: *amount}
		if date != nil {
			e.Fields.Date = *date
		}
		e.Explanation = *explanation
	}
	if outcome != nil {
		e.Category = *category
		e.Decision = &policy.Decision{Outcome: policy.Outcome(*outcome), Reasons: reasons, PolicyVersion: *version}
	}
	return e, nil
}

// RecentExpenses returns the newest expenses, only the given employee's unless employee is empty.
func RecentExpenses(ctx context.Context, db *pgxpool.Pool, employee string, limit int) ([]Expense, error) {
	rows, err := db.Query(ctx, expenseColumns+` WHERE $1 = '' OR lower(employee) = lower($1) ORDER BY created_at DESC, id LIMIT $2`, employee, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Expense, error) { return scanExpense(r) })
}

func GetExpense(ctx context.Context, db *pgxpool.Pool, id string) (ExpenseDetail, error) {
	e, err := scanExpense(db.QueryRow(ctx, expenseColumns+` WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return ExpenseDetail{}, ErrNotFound
	}
	if err != nil {
		return ExpenseDetail{}, err
	}
	d := ExpenseDetail{Expense: e}
	if err := db.QueryRow(ctx, `SELECT receipt_text FROM expenses WHERE id = $1`, id).Scan(&d.ReceiptText); err != nil {
		return d, err
	}
	rows, err := db.Query(ctx, `
		SELECT id, source, account, amount_cents, currency, reverses, created_at
		FROM ledger_entries WHERE source = $1 ORDER BY id`, "expense:"+id)
	if err != nil {
		return d, err
	}
	if d.Ledger, err = pgx.CollectRows(rows, pgx.RowToStructByPos[LedgerEntry]); err != nil {
		return d, err
	}
	rows, err = db.Query(ctx, `
		SELECT id, actor, action, subject, detail, created_at FROM audit_log WHERE subject = $1 ORDER BY id`, "expense:"+id)
	if err != nil {
		return d, err
	}
	d.Audit, err = pgx.CollectRows(rows, pgx.RowToStructByPos[AuditEntry])
	return d, err
}
