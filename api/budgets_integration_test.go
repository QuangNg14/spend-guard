//go:build integration

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/QuangNg14/spend-guard/internal/pgtest"
	"github.com/QuangNg14/spend-guard/policy"
	"github.com/QuangNg14/spend-guard/receipt"
	"github.com/QuangNg14/spend-guard/store"
)

func (c *caller) setBudgets(base int64, budgets map[string]int64) {
	c.t.Helper()
	edit := policyEdit{BaseVersion: base, Policy: policy.Policy{
		CategoryLimits: map[string]int64{"meals": 7500, "travel": 50000}, MonthlyBudgets: budgets, ReceiptRequiredCents: 2500}}
	if code := c.call("PUT", "/api/policy", edit, nil); code != 200 {
		c.t.Fatalf("save budgets: status %d", code)
	}
}

func (c *caller) spent(category string) int64 {
	c.t.Helper()
	var uses []store.BudgetUse
	if code := c.call("GET", "/api/budgets", nil, &uses); code != 200 {
		c.t.Fatalf("budgets: status %d", code)
	}
	for _, u := range uses {
		if u.Category == category {
			return u.SpentCents
		}
	}
	c.t.Fatalf("no budget for %s in %+v", category, uses)
	return 0
}

// Two servers and the expense worker decide 90 spends of $10 at the same moment against a $200 budget. Together
// they approve exactly $200, whichever process gets there first.
func TestBudgetHoldsAcrossServersAndTheWorker(t *testing.T) {
	ctx := context.Background()
	db, url := pgtest.New(t)
	c := &caller{t: t}
	first := &Server{DB: db}
	var urls []string
	for _, s := range []*Server{first, {DB: connect(t, url)}} {
		srv := httptest.NewServer(s.Routes())
		t.Cleanup(srv.Close)
		urls = append(urls, srv.URL)
	}
	c.url = urls[0]
	c = c.as(first, "admin@example.test", store.RoleAdmin)
	c.setBudgets(1, map[string]int64{"meals": 20000})
	worker := connect(t, url)

	var wg sync.WaitGroup
	var mu sync.Mutex
	approved := map[string]int{}
	start := make(chan struct{})
	for i := range 90 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			kind, outcome := "card", policy.Outcome("")
			if i%3 == 2 {
				kind = "expense"
				id := fmt.Sprintf("e%d", i)
				if _, err := store.CreateExpense(ctx, worker, id, "dana@example.test", "lunch"); err != nil {
					t.Error(err)
				}
				lunch := receipt.Extraction{Fields: receipt.Fields{Merchant: "Harbor Deli", Currency: "USD", TotalCents: 1000}}
				if err := store.SaveExtraction(ctx, worker, id, lunch); err != nil {
					t.Error(err)
				}
				<-start
				d, err := store.DecideExpense(ctx, worker, id, lunch.Spend())
				if err != nil {
					t.Error(err)
				}
				outcome = d.Outcome
			} else {
				<-start
				var tx store.Transaction
				server := caller{t: t, url: urls[i%3], token: c.token}
				if code := server.call("POST", "/api/transactions", spend(fmt.Sprintf("c%d", i), "Harbor Deli", "meals", 1000), &tx); code != 201 {
					t.Errorf("spend %d: status %d", i, code)
				}
				outcome = tx.Decision.Outcome
			}
			if outcome == policy.Approved {
				mu.Lock()
				approved[kind]++
				mu.Unlock()
			}
		}()
	}
	close(start)
	wg.Wait()
	if approved["card"]+approved["expense"] != 20 || c.spent("meals") != 20000 {
		t.Fatalf("approved %v, spent %d cents; want 20 spends and 20000", approved, c.spent("meals"))
	}

	// Posting the approved expenses moves them into the ledger without counting them twice.
	rows, err := db.Query(ctx, `SELECT id FROM expenses WHERE status = 'approved'`)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for rows.Next() {
		var id string
		rows.Scan(&id)
		ids = append(ids, id)
	}
	if len(ids) != approved["expense"] {
		t.Fatalf("%d approved expenses, want %d", len(ids), approved["expense"])
	}
	for _, id := range ids {
		if _, err := store.PostExpense(ctx, db, id); err != nil {
			t.Fatal(err)
		}
		if got := c.spent("meals"); got != 20000 {
			t.Fatalf("spent %d cents after posting %s, want 20000", got, id)
		}
	}
}

func connect(t *testing.T, url string) *pgxpool.Pool {
	t.Helper()
	db, err := store.Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db
}

// Months follow UTC whatever the database session's time zone, and only US dollars count.
func TestBudgetCountsThisMonthInDollars(t *testing.T) {
	c, s := newClient(t)
	c.setBudgets(1, map[string]int64{"meals": 10000, "travel": 90000})
	inZone := func(zone string) *pgxpool.Pool {
		t.Helper()
		config := s.DB.Config()
		config.ConnConfig.RuntimeParams["timezone"] = zone
		db, err := pgxpool.NewWithConfig(context.Background(), config)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(db.Close)
		return db
	}
	west, east := inZone("America/New_York"), inZone("Pacific/Kiritimati")
	book := func(db *pgxpool.Pool, key, currency, when string, cents int64) {
		t.Helper()
		if _, err := db.Exec(context.Background(), `
			INSERT INTO ledger_entries (idempotency_key, source, account, amount_cents, currency, created_at)
			SELECT $1, $1, 'meals', $2, $3, (date_trunc('month', now() AT TIME ZONE 'UTC') + $4::interval) AT TIME ZONE 'UTC'`,
			key, cents, currency, when); err != nil {
			t.Fatal(err)
		}
	}
	book(west, "first moment of the month", "USD", "0", 100)
	book(east, "last moment of the month", "USD", "1 month -1 microsecond", 20)
	book(east, "last month", "USD", "-1 microsecond", 5000)
	book(west, "next month", "USD", "1 month", 5000)
	book(s.DB, "euros", "EUR", "0", 5000)
	book(s.DB, "a reversal", "USD", "1 day", -7)
	if got := c.spent("meals"); got != 113 {
		t.Fatalf("spent %d cents, want 113", got)
	}
	if got := c.spent("travel"); got != 0 {
		t.Fatalf("travel spent %d cents, want 0", got)
	}
	for _, db := range []*pgxpool.Pool{west, east} {
		uses, err := store.Budgets(context.Background(), db)
		if err != nil || uses[0].SpentCents != 113 {
			t.Fatalf("%+v, %v; want 113 cents spent on meals", uses, err)
		}
	}
}

func TestBudgetReasonsReplaysAndCorrections(t *testing.T) {
	c, s := newClient(t)
	ctx := context.Background()
	c.setBudgets(1, map[string]int64{"meals": 10000, "travel": 10000})
	var kept, refused, replay store.Transaction
	c.call("POST", "/api/transactions", spend("b1", "Harbor Deli", "meals", 7000), &kept)
	c.call("POST", "/api/transactions", spend("b2", "Harbor Deli", "meals", 4000), &refused)
	if kept.Decision.Outcome != policy.Approved || refused.Decision.Outcome != policy.NeedsApproval || refused.LedgerEntryID != nil ||
		refused.Decision.Reasons[0] != "only $30.00 of the $100.00 monthly meals budget is left" {
		t.Fatalf("within budget: %+v; past it: %+v", kept.Decision, refused.Decision)
	}
	// A retry of the first spend keeps its approval although the same amount would no longer fit.
	if code := c.call("POST", "/api/transactions", spend("b1", "Harbor Deli", "meals", 7000), &replay); code != 200 ||
		replay.Decision.Outcome != policy.Approved || c.spent("meals") != 7000 {
		t.Fatalf("replay: status %d, %+v; spent %d", code, replay.Decision, c.spent("meals"))
	}
	if d, err := store.CheckPolicy(ctx, s.DB, spend("", "Harbor Deli", "meals", 3001).Spend); err != nil || d.Outcome != policy.NeedsApproval {
		t.Fatalf("policy check past the budget: %+v, %v", d, err)
	}

	// A posted expense is corrected from $20 to $120, past the whole budget: the money is already spent.
	if _, err := store.CreateExpense(ctx, s.DB, "taxi", "dana@example.test", "receipt"); err != nil {
		t.Fatal(err)
	}
	taxi := receipt.Extraction{Fields: receipt.Fields{Merchant: "Skyline Air", Currency: "USD", TotalCents: 2000}}
	if err := store.SaveExtraction(ctx, s.DB, "taxi", taxi); err != nil {
		t.Fatal(err)
	}
	if d, err := store.DecideExpense(ctx, s.DB, "taxi", taxi.Spend()); err != nil || d.Outcome != policy.Approved {
		t.Fatalf("expense: %+v, %v", d, err)
	}
	if _, err := store.PostExpense(ctx, s.DB, "taxi"); err != nil {
		t.Fatal(err)
	}
	var fixed store.ExpenseDetail
	code := c.call("POST", "/api/expenses/taxi/corrections", map[string]any{"id": "fix", "reason": "misread total",
		"fields": map[string]any{"merchant": "Skyline Air", "currency": "USD", "totalCents": 12000}}, &fixed)
	if code != 200 || fixed.Status != "posted" || len(fixed.Ledger) != 3 || c.spent("travel") != 12000 {
		t.Fatalf("correction: status %d, %+v; spent %d, want 12000", code, fixed, c.spent("travel"))
	}

	for name, body := range map[string]any{
		"budgets left out":       map[string]any{"baseVersion": 2, "categoryLimits": map[string]int64{"meals": 1}},
		"budget without a limit": policyEdit{BaseVersion: 2, Policy: policy.Policy{CategoryLimits: map[string]int64{"meals": 1}, MonthlyBudgets: map[string]int64{"fun": 1}}},
	} {
		if code := c.call("PUT", "/api/policy", body, nil); code != 400 {
			t.Errorf("%s: status %d, want 400", name, code)
		}
	}
	var current policy.Policy
	c.call("GET", "/api/policy", nil, &current)
	if current.Version != 2 || current.MonthlyBudgets["meals"] != 10000 {
		t.Fatalf("policy after refused edits: %+v", current)
	}
	var trail []store.AuditEntry
	c.call("GET", "/api/audit", nil, &trail)
	if !slices.ContainsFunc(trail, func(e store.AuditEntry) bool { return e.Action == "policy.update" }) {
		t.Fatal("the budget change left no audit row")
	}
}

// Corrections that move money between the same two categories in opposite directions, all at once, wait for each other
// instead of deadlocking.
func TestOppositeCorrectionsDoNotDeadlock(t *testing.T) {
	c, s := newClient(t)
	ctx := context.Background()
	taxi := receipt.Fields{Merchant: "Skyline Air", Currency: "USD", TotalCents: 2000}
	lunch := receipt.Fields{Merchant: "Harbor Deli", Currency: "USD", TotalCents: 2000}
	fields := []receipt.Fields{taxi, lunch}
	for i := range 40 {
		id := fmt.Sprintf("e%d", i)
		x := receipt.Extraction{Fields: fields[i%2]}
		_, err1 := store.CreateExpense(ctx, s.DB, id, "dana@example.test", "receipt")
		err2 := store.SaveExtraction(ctx, s.DB, id, x)
		_, err3 := store.DecideExpense(ctx, s.DB, id, x.Spend())
		_, err4 := store.PostExpense(ctx, s.DB, id)
		if err := errors.Join(err1, err2, err3, err4); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := store.CorrectExpense(ctx, s.DB, fmt.Sprintf("e%d", i), "fix", "ops@example.test", "wrong merchant", fields[(i+1)%2]); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	c.setBudgets(1, map[string]int64{"meals": 100000, "travel": 100000})
	if meals, travel := c.spent("meals"), c.spent("travel"); meals != 40000 || travel != 40000 {
		t.Fatalf("meals %d, travel %d cents; want 40000 each", meals, travel)
	}
}
