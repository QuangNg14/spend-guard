//go:build integration

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuangNg14/spend-guard/internal/pgtest"
	"github.com/QuangNg14/spend-guard/policy"
	"github.com/QuangNg14/spend-guard/store"
)

type caller struct {
	t     *testing.T
	url   string
	token string
}

func newClient(t *testing.T) (*caller, *Server) {
	db, _ := pgtest.New(t)
	s := &Server{DB: db}
	srv := httptest.NewServer(s.Routes())
	t.Cleanup(srv.Close)
	c := &caller{t: t, url: srv.URL}
	return c.as(s, "admin@example.test", store.RoleAdmin, store.RoleApprover, store.RoleFinance, store.RoleOperator), s
}

// as returns a caller signed in as the given person.
func (c *caller) as(s *Server, id string, roles ...string) *caller {
	c.t.Helper()
	token, err := store.IssueToken(context.Background(), s.DB, "test", id, roles, time.Hour)
	if err != nil {
		c.t.Fatal(err)
	}
	return &caller{t: c.t, url: c.url, token: token}
}

// call sends body as JSON and decodes the response into out when out is not nil.
func (c *caller) call(method, path string, body, out any) int {
	c.t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, c.url+path, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			c.t.Fatalf("%s %s: decode: %v", method, path, err)
		}
	}
	return resp.StatusCode
}

func spend(id, merchant, category string, cents int64) transactionRequest {
	return transactionRequest{ID: id, Spend: policy.Spend{Merchant: merchant, Category: category, AmountCents: cents, Currency: "USD"}}
}

func TestPolicyEditChangesTheNextDecision(t *testing.T) {
	c, s := newClient(t)

	var before store.Transaction
	if code := c.call("POST", "/api/transactions", spend("t1", "Blue Fern Cafe", "meals", 4000), &before); code != 201 {
		t.Fatalf("status %d", code)
	}
	if before.Decision.Outcome != policy.Approved || !before.Decision.ReceiptRequired || before.LedgerEntryID == nil || before.Decision.PolicyVersion != 1 {
		t.Fatalf("before edit: %+v", before)
	}

	edit := policyEdit{BaseVersion: 1, Policy: policy.Policy{
		CategoryLimits:       map[string]int64{"meals": 3000, "travel": 50000},
		MonthlyBudgets:       map[string]int64{},
		BlockedMerchants:     []string{"Blue Fern Cafe"},
		ReceiptRequiredCents: 5000,
	}}
	var saved policy.Policy
	if code := c.call("PUT", "/api/policy", edit, &saved); code != 200 || saved.Version != 2 {
		t.Fatalf("save: status %d, %+v", code, saved)
	}

	var blocked, overLimit store.Transaction
	c.call("POST", "/api/transactions", spend("t2", "blue fern cafe", "meals", 2000), &blocked)
	c.call("POST", "/api/transactions", spend("t3", "Harbor Deli", "meals", 4000), &overLimit)
	if blocked.Decision.Outcome != policy.Declined || blocked.LedgerEntryID != nil || blocked.Decision.PolicyVersion != 2 ||
		!strings.Contains(blocked.Decision.Reasons[0], "is blocked") {
		t.Fatalf("blocked merchant: %+v", blocked)
	}
	if overLimit.Decision.Outcome != policy.NeedsApproval || overLimit.Decision.ReceiptRequired || overLimit.LedgerEntryID != nil ||
		overLimit.Decision.Reasons[0] != "$40.00 exceeds the meals limit of $30.00" {
		t.Fatalf("over the new limit: %+v", overLimit)
	}

	var ledgerRows int
	s.DB.QueryRow(context.Background(), `SELECT count(*) FROM ledger_entries`).Scan(&ledgerRows)
	if ledgerRows != 1 {
		t.Fatalf("ledger rows = %d, want only the approved t1", ledgerRows)
	}

	var trail []store.AuditEntry
	c.call("GET", "/api/audit", nil, &trail)
	trail = slices.DeleteFunc(trail, func(e store.AuditEntry) bool { return e.Action == "person.token_issued" })
	var detail struct{ Before, After policy.Policy }
	if len(trail) != 1 || trail[0].Actor != "admin@example.test" || trail[0].Action != "policy.update" ||
		json.Unmarshal(trail[0].Detail, &detail) != nil || detail.Before.Version != 1 || detail.After.CategoryLimits["meals"] != 3000 {
		t.Fatalf("audit trail: %+v", trail)
	}
}

func TestConcurrentEditsFromTheSameVersionAllowOneWinner(t *testing.T) {
	c, _ := newClient(t)
	var wg sync.WaitGroup
	codes := make([]int, 8)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			edit := policyEdit{BaseVersion: 1, Policy: policy.Policy{CategoryLimits: map[string]int64{"meals": int64(1000 + i)}, MonthlyBudgets: map[string]int64{}}}
			codes[i] = c.call("PUT", "/api/policy", edit, nil)
		}()
	}
	wg.Wait()
	wins := 0
	for _, code := range codes {
		switch code {
		case 200:
			wins++
		case 409:
		default:
			t.Fatalf("unexpected status %d", code)
		}
	}
	var current policy.Policy
	c.call("GET", "/api/policy", nil, &current)
	if wins != 1 || current.Version != 2 {
		t.Fatalf("wins = %d, current version = %d; want exactly one new version", wins, current.Version)
	}
}

func TestRetriedTransactionKeepsItsFirstDecision(t *testing.T) {
	c, s := newClient(t)
	req := spend("retry-1", "Skyline Air", "travel", 42000)

	var wg sync.WaitGroup
	codes := make([]int, 10)
	results := make([]store.Transaction, 10)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = c.call("POST", "/api/transactions", req, &results[i])
		}()
	}
	wg.Wait()
	created := 0
	for i, code := range codes {
		if code == 201 {
			created++
		}
		if results[i].LedgerEntryID == nil || *results[i].LedgerEntryID != *results[0].LedgerEntryID {
			t.Fatalf("request %d: status %d, %+v; want request 0's ledger entry", i, code, results[i])
		}
	}
	if created != 1 {
		t.Fatalf("created = %d, want 1 (codes %v)", created, codes)
	}

	edit := policyEdit{BaseVersion: 1, Policy: policy.Policy{CategoryLimits: map[string]int64{"travel": 100}, MonthlyBudgets: map[string]int64{}}}
	if code := c.call("PUT", "/api/policy", edit, nil); code != 200 {
		t.Fatalf("policy edit status %d", code)
	}
	var replay store.Transaction
	if code := c.call("POST", "/api/transactions", req, &replay); code != 200 || replay.Decision.Outcome != policy.Approved || replay.Decision.PolicyVersion != 1 {
		t.Fatalf("replay after policy change: status %d, %+v", code, replay)
	}
	if code := c.call("POST", "/api/transactions", spend("retry-1", "Skyline Air", "travel", 42001), nil); code != 409 {
		t.Fatalf("same id with a different amount: status %d, want 409", code)
	}

	var rows int
	s.DB.QueryRow(context.Background(), `SELECT count(*) FROM ledger_entries WHERE idempotency_key = 'card:retry-1'`).Scan(&rows)
	if rows != 1 {
		t.Fatalf("ledger rows = %d, want 1", rows)
	}
}

func TestRejectsInvalidRequests(t *testing.T) {
	c, _ := newClient(t)
	cases := map[string]struct {
		method, path string
		body         any
	}{
		"zero amount":        {"POST", "/api/transactions", spend("z", "Cafe", "meals", 0)},
		"missing id":         {"POST", "/api/transactions", spend("", "Cafe", "meals", 100)},
		"lowercase currency": {"POST", "/api/transactions", transactionRequest{ID: "c", Spend: policy.Spend{Merchant: "Cafe", Category: "meals", AmountCents: 1, Currency: "usd"}}},
		"unknown field":      {"POST", "/api/transactions", map[string]any{"id": "u", "amount": 5}},
		"uppercase category": {"PUT", "/api/policy", policyEdit{BaseVersion: 1, Policy: policy.Policy{CategoryLimits: map[string]int64{"Meals": 1}, MonthlyBudgets: map[string]int64{}}}},
	}
	for name, tc := range cases {
		if code := c.call(tc.method, tc.path, tc.body, nil); code != 400 {
			t.Errorf("%s: status %d, want 400", name, code)
		}
	}
}

func TestHistoryTablesAreAppendOnly(t *testing.T) {
	c, s := newClient(t)
	c.call("POST", "/api/transactions", spend("a1", "Blue Fern Cafe", "meals", 1000), nil)
	c.call("PUT", "/api/policy", policyEdit{BaseVersion: 1, Policy: policy.Policy{CategoryLimits: map[string]int64{"meals": 1}, MonthlyBudgets: map[string]int64{}}}, nil)
	for _, stmt := range []string{
		`UPDATE ledger_entries SET amount_cents = 1`,
		`DELETE FROM ledger_entries`,
		`TRUNCATE ledger_entries CASCADE`,
		`UPDATE policy_versions SET receipt_required_cents = 0`,
		`DELETE FROM card_transactions`,
		`DELETE FROM audit_log`,
	} {
		_, err := s.DB.Exec(context.Background(), stmt)
		if err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("%s: err = %v, want append-only rejection", stmt, err)
		}
	}
}
