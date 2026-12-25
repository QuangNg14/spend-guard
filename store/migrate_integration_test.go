//go:build integration

package store

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/pressly/goose/v3"

	"github.com/QuangNg14/spend-guard/policy"
)

// emptyDatabase returns the URL of a new database without a schema.
func emptyDatabase(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("test_%d", rand.Uint64())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)")
		admin.Close(ctx)
	})
	u, err := url.Parse(os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

// A ledger from before budgets existed is totalled by the migration, and a budget set afterwards counts it.
func TestMigrationTotalsTheExistingLedger(t *testing.T) {
	ctx := context.Background()
	databaseURL := emptyDatabase(t)
	old, err := sql.Open("pgx", databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	files, err := fs.Sub(migrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	p, err := goose.NewProvider(goose.DialectPostgres, old, files)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.UpTo(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := old.ExecContext(ctx, `
		INSERT INTO ledger_entries (idempotency_key, source, account, amount_cents, currency, created_at) VALUES
		('a', 'a', 'meals', 100, 'USD', now()), ('b', 'b', 'meals', 20, 'USD', now()), ('c', 'c', 'meals', 5, 'EUR', now()),
		('d', 'd', 'meals', 3, 'USD', now() - interval '40 days'), ('e', 'e', 'travel', 7, 'USD', now())`); err != nil {
		t.Fatal(err)
	}

	db, err := Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	limits := map[string]int64{"meals": 1000, "travel": 1000}
	if _, err := SavePolicy(ctx, db, "test", 1, policy.Policy{CategoryLimits: limits, MonthlyBudgets: limits}); err != nil {
		t.Fatal(err)
	}
	uses, err := Budgets(ctx, db)
	if err != nil || len(uses) != 2 || uses[0].SpentCents != 120 || uses[1].SpentCents != 7 {
		t.Fatalf("%+v, %v; want 120 cents for meals and 7 for travel", uses, err)
	}
}

// A server and several workers that start together on an empty database must all succeed.
func TestConcurrentStartsMigrateOnce(t *testing.T) {
	ctx := context.Background()
	databaseURL := emptyDatabase(t)
	const starts = 5
	errs := make(chan error, starts)
	for range starts {
		go func() {
			db, err := Open(ctx, databaseURL)
			if err == nil {
				var policies int
				err = db.QueryRow(ctx, `SELECT count(*) FROM policy_versions`).Scan(&policies)
				if err == nil && policies != 1 {
					err = fmt.Errorf("%d seed policies, want 1", policies)
				}
				db.Close()
			}
			errs <- err
		}()
	}
	for range starts {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
}
