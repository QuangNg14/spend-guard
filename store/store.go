// Package store keeps policies, decisions, ledger entries and the audit trail in PostgreSQL.
package store

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/QuangNg14/spend-guard/policy"
)

//go:embed schema.sql
var schema string

var (
	ErrInvalid  = errors.New("invalid request")
	ErrStale    = errors.New("policy changed since it was loaded")
	ErrConflict = errors.New("id already used with different content")
	ErrNotFound = errors.New("not found")
)

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Open connects and creates the schema on an empty database.
func Open(ctx context.Context, url string) (*pgxpool.Pool, error) {
	db, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, err
	}
	var exists bool
	if err := db.QueryRow(ctx, `SELECT to_regclass('public.policy_versions') IS NOT NULL`).Scan(&exists); err != nil {
		db.Close()
		return nil, err
	}
	if !exists {
		if _, err := db.Exec(ctx, schema); err != nil {
			db.Close()
			return nil, fmt.Errorf("apply schema: %w", err)
		}
	}
	return db, nil
}

func CurrentPolicy(ctx context.Context, q querier) (policy.Policy, error) {
	var p policy.Policy
	err := q.QueryRow(ctx, `
		SELECT version, category_limits, blocked_merchants, receipt_required_cents
		FROM policy_versions ORDER BY version DESC LIMIT 1`).
		Scan(&p.Version, &p.CategoryLimits, &p.BlockedMerchants, &p.ReceiptRequiredCents)
	return p, err
}

func PolicyVersion(ctx context.Context, q querier, version int64) (policy.Policy, error) {
	p := policy.Policy{Version: version}
	err := q.QueryRow(ctx, `
		SELECT category_limits, blocked_merchants, receipt_required_cents
		FROM policy_versions WHERE version = $1`, version).
		Scan(&p.CategoryLimits, &p.BlockedMerchants, &p.ReceiptRequiredCents)
	return p, err
}

// SavePolicy appends a new version only if baseVersion is still the current one.
func SavePolicy(ctx context.Context, db *pgxpool.Pool, actor string, baseVersion int64, p policy.Policy) (policy.Policy, error) {
	merchants := []string{}
	for _, m := range p.BlockedMerchants {
		merchants = append(merchants, strings.TrimSpace(m))
	}
	p.BlockedMerchants = merchants
	if err := p.Validate(); err != nil {
		return policy.Policy{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return policy.Policy{}, err
	}
	defer tx.Rollback(ctx)

	before, err := CurrentPolicy(ctx, tx)
	if err != nil {
		return policy.Policy{}, err
	}
	if before.Version != baseVersion {
		return policy.Policy{}, ErrStale
	}
	limits, err := json.Marshal(p.CategoryLimits)
	if err != nil {
		return policy.Policy{}, err
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO policy_versions (previous_version, category_limits, blocked_merchants, receipt_required_cents, created_by)
		VALUES ($1, $2, $3, $4, $5) RETURNING version`,
		baseVersion, limits, p.BlockedMerchants, p.ReceiptRequiredCents, actor).Scan(&p.Version)
	if isUniqueViolation(err) {
		return policy.Policy{}, ErrStale
	}
	if err != nil {
		return policy.Policy{}, err
	}
	if err := audit(ctx, tx, actor, "policy.update", fmt.Sprintf("policy:%d", p.Version),
		map[string]any{"before": before, "after": p}); err != nil {
		return policy.Policy{}, err
	}
	return p, tx.Commit(ctx)
}

type Transaction struct {
	ID string `json:"id"`
	policy.Spend
	Decision      policy.Decision `json:"decision"`
	LedgerEntryID *int64          `json:"ledgerEntryId"`
	CreatedAt     time.Time       `json:"createdAt"`
}

// DecideTransaction evaluates a card spend against the current policy and posts approved spend to the ledger.
// Repeating an id returns the first decision; the boolean reports that replay.
func DecideTransaction(ctx context.Context, db *pgxpool.Pool, id string, s policy.Spend) (Transaction, bool, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return Transaction{}, false, err
	}
	defer tx.Rollback(ctx)

	p, err := CurrentPolicy(ctx, tx)
	if err != nil {
		return Transaction{}, false, err
	}
	d := policy.Evaluate(p, s)
	tag, err := tx.Exec(ctx, `
		INSERT INTO card_transactions (id, merchant, category, amount_cents, currency, outcome, receipt_required, reasons, policy_version)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) ON CONFLICT (id) DO NOTHING`,
		id, s.Merchant, s.Category, s.AmountCents, s.Currency, d.Outcome, d.ReceiptRequired, d.Reasons, d.PolicyVersion)
	if err != nil {
		return Transaction{}, false, err
	}
	if tag.RowsAffected() == 0 {
		tx.Rollback(ctx)
		prior, err := transaction(ctx, db, id)
		if err != nil {
			return Transaction{}, false, err
		}
		if prior.Spend != s {
			return Transaction{}, false, ErrConflict
		}
		return prior, true, nil
	}
	if d.Outcome == policy.Approved {
		key := "card:" + id
		if _, err := tx.Exec(ctx, `
			INSERT INTO ledger_entries (idempotency_key, source, account, amount_cents, currency)
			VALUES ($1, $1, $2, $3, $4)`, key, s.Category, s.AmountCents, s.Currency); err != nil {
			return Transaction{}, false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Transaction{}, false, err
	}
	t, err := transaction(ctx, db, id)
	return t, false, err
}

const transactionColumns = `
	SELECT t.id, t.merchant, t.category, t.amount_cents, t.currency, t.outcome, t.receipt_required, t.reasons,
	       t.policy_version, l.id, t.created_at
	FROM card_transactions t LEFT JOIN ledger_entries l ON l.idempotency_key = 'card:' || t.id`

func scanTransaction(row pgx.Row) (Transaction, error) {
	var t Transaction
	err := row.Scan(&t.ID, &t.Merchant, &t.Category, &t.AmountCents, &t.Currency, &t.Decision.Outcome,
		&t.Decision.ReceiptRequired, &t.Decision.Reasons, &t.Decision.PolicyVersion, &t.LedgerEntryID, &t.CreatedAt)
	return t, err
}

func transaction(ctx context.Context, q querier, id string) (Transaction, error) {
	t, err := scanTransaction(q.QueryRow(ctx, transactionColumns+` WHERE t.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNotFound
	}
	return t, err
}

func RecentTransactions(ctx context.Context, db *pgxpool.Pool, limit int) ([]Transaction, error) {
	rows, err := db.Query(ctx, transactionColumns+` ORDER BY t.created_at DESC, t.id LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Transaction, error) { return scanTransaction(r) })
}

type LedgerEntry struct {
	ID          int64     `json:"id"`
	Source      string    `json:"source"`
	Account     string    `json:"account"`
	AmountCents int64     `json:"amountCents"`
	Currency    string    `json:"currency"`
	Reverses    *int64    `json:"reverses"`
	CreatedAt   time.Time `json:"createdAt"`
}

func RecentLedger(ctx context.Context, db *pgxpool.Pool, limit int) ([]LedgerEntry, error) {
	rows, err := db.Query(ctx, `
		SELECT id, source, account, amount_cents, currency, reverses, created_at
		FROM ledger_entries ORDER BY id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[LedgerEntry])
}

type AuditEntry struct {
	ID        int64           `json:"id"`
	Actor     string          `json:"actor"`
	Action    string          `json:"action"`
	Subject   string          `json:"subject"`
	Detail    json.RawMessage `json:"detail"`
	CreatedAt time.Time       `json:"createdAt"`
}

func RecentAudit(ctx context.Context, db *pgxpool.Pool, limit int) ([]AuditEntry, error) {
	rows, err := db.Query(ctx, `
		SELECT id, actor, action, subject, detail, created_at FROM audit_log ORDER BY id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[AuditEntry])
}

func audit(ctx context.Context, tx pgx.Tx, actor, action, subject string, detail any) error {
	b, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO audit_log (actor, action, subject, detail) VALUES ($1, $2, $3, $4)`,
		actor, action, subject, b)
	return err
}

func isUniqueViolation(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

// IsPermanent reports errors that retrying cannot fix: a missing row, a refused state change, bad data or a
// violated constraint.
func IsPermanent(err error) bool {
	var pg *pgconn.PgError
	return errors.Is(err, ErrInvalid) || errors.Is(err, pgx.ErrNoRows) ||
		(errors.As(err, &pg) && (strings.HasPrefix(pg.Code, "22") || strings.HasPrefix(pg.Code, "23")))
}
