package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Roles a person can hold. Anyone who can sign in may submit their own expenses.
const (
	RoleAdmin    = "admin"    // edits the policy
	RoleApprover = "approver" // decides expenses that wait for a manager
	RoleFinance  = "finance"  // decides escalated expenses
	RoleOperator = "operator" // corrects posted expenses
)

type Person struct {
	ID    string   `json:"id"`
	Roles []string `json:"roles"`
}

// Has reports whether p holds at least one of roles.
func (p Person) Has(roles ...string) bool {
	return slices.ContainsFunc(roles, func(r string) bool { return slices.Contains(p.Roles, r) })
}

// Is reports whether p is the named employee. Agents type employee names, so case and outer spaces are ignored:
// otherwise "Dana@Example.test" would let dana@example.test approve their own expense.
func (p Person) Is(employee string) bool {
	return strings.EqualFold(strings.TrimSpace(employee), p.ID)
}

// IssueToken creates or updates a person and returns a new bearer token that works for ttl. Any earlier token of
// theirs stops working. The audit log names actor.
func IssueToken(ctx context.Context, db *pgxpool.Pool, actor, id string, roles []string, ttl time.Duration) (string, error) {
	id = strings.ToLower(strings.TrimSpace(id))
	roles = append([]string{}, roles...) // no roles is an empty array, not NULL
	token, sum := newToken("sgp_")
	tx, err := db.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		INSERT INTO people (id, roles, token_sha256, expires_at) VALUES ($1, $2, $3, $4)
		ON CONFLICT (id) DO UPDATE SET roles = $2, token_sha256 = $3, expires_at = $4`,
		id, roles, sum, time.Now().Add(ttl)); err != nil {
		return "", err
	}
	if err := audit(ctx, tx, actor, "person.token_issued", "person:"+id, map[string]any{"roles": roles, "ttl": ttl.String()}); err != nil {
		return "", err
	}
	return token, tx.Commit(ctx)
}

// RevokePerson ends a person's access at once. The audit log names actor.
func RevokePerson(ctx context.Context, db *pgxpool.Pool, actor, id string) error {
	return revoke(ctx, db, `DELETE FROM people WHERE id = $1`, strings.ToLower(strings.TrimSpace(id)), actor, "person")
}

func PersonForToken(ctx context.Context, db *pgxpool.Pool, token string) (Person, error) {
	sum := sha256.Sum256([]byte(token))
	var p Person
	err := db.QueryRow(ctx, `SELECT id, roles FROM people WHERE token_sha256 = $1 AND expires_at > now()`, sum[:]).Scan(&p.ID, &p.Roles)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}
