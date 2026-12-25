//go:build integration

// Package pgtest gives each integration test its own freshly created PostgreSQL database.
package pgtest

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/QuangNg14/spend-guard/store"
)

// New returns a pool for a new database with the schema applied, plus its URL for child processes.
func New(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	base := os.Getenv("DATABASE_URL")
	if base == "" {
		t.Fatal("DATABASE_URL is required; run integration tests through scripts/local.py")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("test_%d", rand.Uint64())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	db, err := store.Open(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Whatever a test did, the running totals must equal the ledger.
		var wrong int
		if err := db.QueryRow(ctx, `
			SELECT count(*) FROM ledger_totals t FULL JOIN (
				SELECT account, date_trunc('month', created_at AT TIME ZONE 'UTC')::date AS month, currency, sum(amount_cents) AS cents
				FROM ledger_entries GROUP BY 1, 2, 3) l USING (account, month, currency)
			WHERE t.amount_cents IS DISTINCT FROM l.cents`).Scan(&wrong); err != nil || wrong != 0 {
			t.Errorf("%d monthly totals differ from the ledger, %v", wrong, err)
		}
		db.Close()
		admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)")
		admin.Close(ctx)
	})
	return db, u.String()
}
