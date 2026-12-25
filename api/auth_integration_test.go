//go:build integration

package api

import (
	"context"
	"testing"
	"time"

	"github.com/QuangNg14/spend-guard/store"
)

// putExpense stores an expense in the given state without running its workflow.
func putExpense(t *testing.T, s *Server, id, employee, status string) {
	t.Helper()
	ctx := context.Background()
	if _, err := store.CreateExpense(ctx, s.DB, id, employee, "receipt"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(ctx, `UPDATE expenses SET status = $2 WHERE id = $1`, id, status); err != nil {
		t.Fatal(err)
	}
}

func TestEveryRouteNeedsARole(t *testing.T) {
	c, s := newClient(t)
	putExpense(t, s, "e1", "dana@example.test", "needs_approval")
	nobody, employee := &caller{t: t, url: c.url, token: "sgp_guess"}, c.as(s, "eli@example.test")
	for _, r := range []struct {
		method, path string
		employee     int // status for a signed-in person without roles
	}{
		{"GET", "/api/me", 200},
		{"GET", "/api/policy", 200},
		{"PUT", "/api/policy", 403},
		{"POST", "/api/transactions", 403},
		{"GET", "/api/transactions", 403},
		{"POST", "/api/expenses", 400}, // allowed, and then rejected for its empty body
		{"GET", "/api/expenses", 200},
		{"GET", "/api/expenses/e1", 404}, // someone else's
		{"POST", "/api/expenses/e1/approval", 403},
		{"POST", "/api/expenses/e1/corrections", 403},
		{"GET", "/api/ledger", 403},
		{"GET", "/api/audit", 403},
	} {
		if code := nobody.call(r.method, r.path, struct{}{}, nil); code != 401 {
			t.Errorf("%s %s with an unknown token: status %d, want 401", r.method, r.path, code)
		}
		if code := employee.call(r.method, r.path, struct{}{}, nil); code != r.employee {
			t.Errorf("%s %s without roles: status %d, want %d", r.method, r.path, code, r.employee)
		}
	}
}

func TestNobodyDecidesOnTheirOwnExpense(t *testing.T) {
	c, s := newClient(t)
	every := []string{store.RoleAdmin, store.RoleApprover, store.RoleFinance, store.RoleOperator}
	dana := c.as(s, "Dana@example.test", every...)
	fields := map[string]any{"merchant": "Cafe", "currency": "USD", "totalCents": 1}
	// An agent may have typed the name in another case.
	for i, employee := range []string{"dana@example.test", " DANA@Example.Test "} {
		waiting, posted := []string{"w0", "w1"}[i], []string{"p0", "p1"}[i]
		putExpense(t, s, waiting, employee, "needs_approval")
		putExpense(t, s, posted, employee, "posted")
		if code := dana.call("POST", "/api/expenses/"+waiting+"/approval", map[string]any{"approved": true}, nil); code != 403 {
			t.Errorf("approving own expense filed as %q: status %d, want 403", employee, code)
		}
		if code := dana.call("POST", "/api/expenses/"+posted+"/corrections", map[string]any{"id": "c", "reason": "r", "fields": fields}, nil); code != 403 {
			t.Errorf("correcting own expense filed as %q: status %d, want 403", employee, code)
		}
	}
}

func TestApprovalNeedsTheRoleForItsStage(t *testing.T) {
	c, s := newClient(t)
	putExpense(t, s, "new", "dana@example.test", "needs_approval")
	putExpense(t, s, "late", "dana@example.test", "escalated")
	manager, finance := c.as(s, "manager@example.test", store.RoleApprover), c.as(s, "finance@example.test", store.RoleFinance)
	if code := manager.call("POST", "/api/expenses/late/approval", map[string]any{"approved": true}, nil); code != 403 {
		t.Errorf("manager after escalation: status %d, want 403", code)
	}
	if code := finance.call("POST", "/api/expenses/new/approval", map[string]any{"approved": true}, nil); code != 403 {
		t.Errorf("finance before escalation: status %d, want 403", code)
	}
}

func TestEmployeesSeeOnlyTheirOwnExpenses(t *testing.T) {
	c, s := newClient(t)
	putExpense(t, s, "d", "dana@example.test", "posted")
	putExpense(t, s, "e", "Eli@example.test", "posted")
	var seen []store.Expense
	c.as(s, "eli@example.test").call("GET", "/api/expenses", nil, &seen)
	if len(seen) != 1 || seen[0].ID != "e" {
		t.Errorf("eli sees %+v, want only their own", seen)
	}
	c.as(s, "manager@example.test", store.RoleApprover).call("GET", "/api/expenses", nil, &seen)
	if len(seen) != 2 {
		t.Errorf("a manager sees %d expenses, want 2", len(seen))
	}
}

func TestTokensExpireRotateAndRevoke(t *testing.T) {
	c, s := newClient(t)
	ctx := context.Background()
	works := func(token string) bool {
		return (&caller{t: t, url: c.url, token: token}).call("GET", "/api/me", nil, nil) == 200
	}
	issue := func(ttl time.Duration) string {
		token, err := store.IssueToken(ctx, s.DB, "test", "dana@example.test", []string{}, ttl)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	if works(issue(-time.Second)) {
		t.Error("an expired token works")
	}
	first := issue(time.Hour)
	second := issue(time.Hour)
	if works(first) || !works(second) {
		t.Error("a new token should replace the old one")
	}
	if err := store.RevokePerson(ctx, s.DB, "test", "Dana@example.test"); err != nil || works(second) {
		t.Errorf("the token still works after revocation (%v)", err)
	}
	agent, err := store.CreateClient(ctx, s.DB, "test", "bot", []string{ScopeCheckPolicy}, -time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if code := (&caller{t: t, url: c.url, token: agent}).call("POST", "/v1/policy-checks", PolicyCheckRequest{}, nil); code != 401 {
		t.Errorf("an expired agent token: status %d, want 401", code)
	}
	// Agents and people hold separate kinds of token.
	if err := store.DeleteClient(ctx, s.DB, "test", "bot"); err != nil {
		t.Fatal(err)
	}
	var trail string
	s.DB.QueryRow(ctx, `SELECT string_agg(actor || ' ' || action, '; ' ORDER BY id) FROM audit_log WHERE subject = 'client:bot'`).Scan(&trail)
	if trail != "test client.token_issued; test client.revoked" {
		t.Fatalf("audit trail of the client: %q", trail)
	}
	live, err := store.CreateClient(ctx, s.DB, "test", "bot2", []string{ScopeCheckPolicy}, time.Hour)
	if err != nil || works(live) {
		t.Errorf("an agent token signed in to the UI (%v)", err)
	}
}
