//go:build integration

package api

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/QuangNg14/spend-guard/policy"
	"github.com/QuangNg14/spend-guard/receipt"
	"github.com/QuangNg14/spend-guard/store"
)

// postedExpense stores an expense whose extractor missed the tip, and posts it the way the workflow would.
func postedExpense(t *testing.T, s *Server, id string, extracted receipt.Fields) {
	ctx := context.Background()
	_, err := store.CreateExpense(ctx, s.DB, id, "dana@example.test", "SAFFRON TABLE\n...synthetic receipt...")
	steps := []error{err, store.SaveExtraction(ctx, s.DB, id, receipt.Extraction{Fields: extracted})}
	_, err = store.DecideExpense(ctx, s.DB, id, extracted.Spend())
	steps = append(steps, err)
	_, err = store.PostExpense(ctx, s.DB, id)
	for _, err := range append(steps, err) {
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestCorrectionReversesAndRepostsWithoutEditingTheLedger(t *testing.T) {
	c, s := newClient(t)
	missedTip := receipt.Fields{Merchant: "Saffron Table", Date: "2026-10-20", Currency: "USD", TotalCents: 5642}
	postedExpense(t, s, "exp-1", missedTip)

	fixed := missedTip
	fixed.TotalCents = 7052
	first := map[string]any{"id": "corr-1", "fields": fixed, "reason": "tip added on the card slip"}
	var e store.ExpenseDetail
	if code := c.call("POST", "/api/expenses/exp-1/corrections", first, &e); code != 200 {
		t.Fatalf("correction: status %d", code)
	}
	if e.Status != "posted" || e.Fields.TotalCents != 7052 || len(e.Ledger) != 3 {
		t.Fatalf("after correction: %+v", e)
	}
	want := []struct {
		amount   int64
		reverses *int64
	}{{5642, nil}, {-5642, &e.Ledger[0].ID}, {7052, nil}}
	for i, w := range want {
		l := e.Ledger[i]
		if l.AmountCents != w.amount || l.Account != "meals" || (w.reverses == nil) != (l.Reverses == nil) ||
			(w.reverses != nil && *l.Reverses != *w.reverses) {
			t.Fatalf("ledger[%d] = %+v, want amount %d reversing %v", i, l, w.amount, w.reverses)
		}
	}

	if code := c.call("POST", "/api/expenses/exp-1/corrections", first, &e); code != 200 || len(e.Ledger) != 3 {
		t.Fatalf("replaying corr-1: status %d, %d ledger rows", code, len(e.Ledger))
	}
	reused := map[string]any{"id": "corr-1", "fields": fixed, "reason": "a different reason"}
	if code := c.call("POST", "/api/expenses/exp-1/corrections", reused, nil); code != 409 {
		t.Fatalf("corr-1 reused with a different reason: status %d, want 409", code)
	}

	// Raising the live meals limit to $100 must not matter: corrections use the policy version of the original decision.
	if code := c.call("PUT", "/api/policy", policyEdit{BaseVersion: 1, Policy: policy.Policy{
		CategoryLimits: map[string]int64{"meals": 10000}, MonthlyBudgets: map[string]int64{}, ReceiptRequiredCents: 2500}}, nil); code != 200 {
		t.Fatalf("policy edit: status %d", code)
	}
	overLimit := fixed
	overLimit.TotalCents = 8000
	second := map[string]any{"id": "corr-2", "fields": overLimit, "reason": "second card slip"}
	if code := c.call("POST", "/api/expenses/exp-1/corrections", second, &e); code != 200 {
		t.Fatalf("second correction: status %d", code)
	}
	var sum int64
	for _, l := range e.Ledger {
		sum += l.AmountCents
	}
	if e.Status != "reversed" || len(e.Ledger) != 4 || *e.Ledger[3].Reverses != e.Ledger[2].ID || sum != 0 ||
		e.Decision.Reasons[0] != "$80.00 exceeds the meals limit of $75.00" {
		t.Fatalf("over-limit correction should only reverse: %+v (sum %d)", e, sum)
	}
	third := map[string]any{"id": "corr-3", "fields": missedTip, "reason": "undo"}
	if code := c.call("POST", "/api/expenses/exp-1/corrections", third, nil); code != 409 {
		t.Fatalf("correcting a reversed expense: status %d, want 409", code)
	}

	var actions []string
	for _, a := range e.Audit {
		var d struct {
			Before, After receipt.Fields
		}
		json.Unmarshal(a.Detail, &d)
		actions = append(actions, a.Actor+" "+a.Action)
		if d.Before.TotalCents == d.After.TotalCents {
			t.Fatalf("audit row without before/after: %s", a.Detail)
		}
	}
	if len(actions) != 2 || actions[0] != "admin@example.test expense.corrected" {
		t.Fatalf("audit: %q", actions)
	}
}

func TestCorrectionRejectsBadInput(t *testing.T) {
	c, s := newClient(t)
	f := receipt.Fields{Merchant: "Harbor Deli", Date: "2026-10-01", Currency: "USD", TotalCents: 1840}
	postedExpense(t, s, "exp-2", f)
	bad := map[string]map[string]any{
		"no change":     {"id": "a", "fields": f, "reason": "x"},
		"no reason":     {"id": "b", "fields": receipt.Fields{Merchant: "Harbor Deli", Currency: "USD", TotalCents: 1}},
		"zero total":    {"id": "c", "fields": receipt.Fields{Merchant: "Harbor Deli", Currency: "USD"}, "reason": "x"},
		"bad date":      {"id": "d", "fields": receipt.Fields{Merchant: "Harbor Deli", Date: "10/01/2026", Currency: "USD", TotalCents: 1}, "reason": "x"},
		"bad currency":  {"id": "e", "fields": receipt.Fields{Merchant: "Harbor Deli", Currency: "usd", TotalCents: 1}, "reason": "x"},
		"missing field": {"id": "f", "fields": map[string]any{"merchant": "Harbor Deli"}, "reason": "x"},
	}
	for name, body := range bad {
		if code := c.call("POST", "/api/expenses/exp-2/corrections", body, nil); code != 400 {
			t.Errorf("%s: status %d, want 400", name, code)
		}
	}
	if code := c.call("POST", "/api/expenses/nope/corrections", map[string]any{"id": "g", "fields": f, "reason": "x"}, nil); code != 404 {
		t.Errorf("unknown expense: status %d, want 404", code)
	}
}
