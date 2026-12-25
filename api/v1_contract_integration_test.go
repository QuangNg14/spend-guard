//go:build integration

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/client"

	"github.com/QuangNg14/spend-guard/internal/pgtest"
	"github.com/QuangNg14/spend-guard/store"
)

type v1Env struct {
	url             string
	full, checkOnly string
	temporal        client.Client
}

func newV1(t *testing.T) v1Env {
	db, _ := pgtest.New(t)
	tc, err := client.Dial(client.Options{HostPort: os.Getenv("TEMPORAL_ADDRESS")})
	if err != nil {
		t.Fatalf("Temporal: %v (run through scripts/local.py)", err)
	}
	t.Cleanup(tc.Close)
	// No worker polls this queue, so submitted expenses stay "submitted"; the contract is about the API itself.
	s := &Server{DB: db, Temporal: tc, TaskQueue: fmt.Sprintf("contract-%d", rand.Uint64()), ApprovalTimeout: time.Hour, EscalationTimeout: time.Hour}
	srv := httptest.NewServer(s.Routes())
	t.Cleanup(srv.Close)
	ctx := context.Background()
	full, err := store.CreateClient(ctx, db, "test", "agent-full", []string{ScopeCheckPolicy, ScopeSubmitExpense}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	checkOnly, err := store.CreateClient(ctx, db, "test", "agent-check", []string{ScopeCheckPolicy}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return v1Env{srv.URL, full, checkOnly, tc}
}

// post sends a raw JSON body and returns the status and the decoded JSON object.
func (e v1Env) post(t *testing.T, path, authorization, body string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest("POST", e.url+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("%s: Content-Type %q", path, ct)
	}
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("%s: body is not a JSON object: %v", path, err)
	}
	return resp.StatusCode, out
}

func keys(m map[string]any) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	slices.Sort(ks)
	return ks
}

func errorCode(t *testing.T, body map[string]any) string {
	t.Helper()
	e, ok := body["error"].(map[string]any)
	if !ok || !slices.Equal(keys(body), []string{"error"}) || !slices.Equal(keys(e), []string{"code", "message"}) {
		t.Fatalf("error body %v does not match {error: {code, message}}", body)
	}
	return e["code"].(string)
}

func TestV1CheckPolicyContract(t *testing.T) {
	e := newV1(t)
	status, body := e.post(t, "/v1/policy-checks", "Bearer "+e.checkOnly, `{"merchant":"Blue Fern Cafe","amountCents":4000,"currency":"USD"}`)
	want := map[string]any{"category": "meals", "outcome": "approved", "receiptRequired": true,
		"reasons": []any{"within the meals limit of $75.00", "receipt required at or above $25.00"}, "policyVersion": float64(1)}
	if status != 200 || fmt.Sprint(body) != fmt.Sprint(want) {
		t.Fatalf("status %d, body %v; want 200 %v", status, body, want)
	}
	status, body = e.post(t, "/v1/policy-checks", "Bearer "+e.full, `{"merchant":"Harbor Deli","category":"travel","amountCents":60000,"currency":"USD"}`)
	if status != 200 || body["outcome"] != "needs_approval" || body["reasons"].([]any)[0] != "$600.00 exceeds the travel limit of $500.00" {
		t.Fatalf("explicit category: status %d, body %v", status, body)
	}
}

func TestV1SubmitExpenseContract(t *testing.T) {
	e := newV1(t)
	submit := `{"id":"agent-exp-1","employee":"dana@example.test","receiptText":"SKYLINE AIR\nTOTAL 600.00"}`
	status, body := e.post(t, "/v1/expenses", "Bearer "+e.full, submit)
	if status != 202 || !slices.Equal(keys(body), []string{"id", "status"}) || body["id"] != "agent-exp-1" || body["status"] != "submitted" {
		t.Fatalf("first submission: status %d, body %v; want 202 {id, status: submitted}", status, body)
	}
	if status, body = e.post(t, "/v1/expenses", "Bearer "+e.full, submit); status != 200 || body["id"] != "agent-exp-1" {
		t.Fatalf("resubmission: status %d, body %v; want 200 with the current state", status, body)
	}
	status, body = e.post(t, "/v1/expenses", "Bearer "+e.full, strings.Replace(submit, "600.00", "6.00", 1))
	if status != 409 || errorCode(t, body) != "conflict" {
		t.Fatalf("same id, different receipt: status %d, body %v; want 409 conflict", status, body)
	}
}

func TestV1RejectsUnauthenticatedOutOfScopeAndMalformedCalls(t *testing.T) {
	e := newV1(t)
	check := `{"merchant":"Blue Fern Cafe","amountCents":4000,"currency":"USD"}`
	submit := `{"id":"x","employee":"dana@example.test","receiptText":"r"}`
	cases := []struct {
		name, path, auth, body string
		status                 int
		code                   string
	}{
		{"no token", "/v1/policy-checks", "", check, 401, "unauthenticated"},
		{"unknown token", "/v1/policy-checks", "Bearer sg_not-a-token", check, 401, "unauthenticated"},
		{"wrong scheme", "/v1/expenses", "Basic " + e.full, submit, 401, "unauthenticated"},
		{"out of scope", "/v1/expenses", "Bearer " + e.checkOnly, submit, 403, "forbidden"},
		{"scope is checked before the body", "/v1/expenses", "Bearer " + e.checkOnly, `{"bogus":1}`, 403, "forbidden"},
		{"unknown field", "/v1/policy-checks", "Bearer " + e.full, `{"merchant":"A","amountCents":1,"currency":"USD","tip":1}`, 400, "invalid_request"},
		{"not JSON", "/v1/policy-checks", "Bearer " + e.full, `merchant=A`, 400, "invalid_request"},
		{"zero amount", "/v1/policy-checks", "Bearer " + e.full, `{"merchant":"A","amountCents":0,"currency":"USD"}`, 400, "invalid_request"},
		{"lowercase currency", "/v1/policy-checks", "Bearer " + e.full, `{"merchant":"A","amountCents":1,"currency":"usd"}`, 400, "invalid_request"},
		{"missing receipt", "/v1/expenses", "Bearer " + e.full, `{"id":"y","employee":"dana@example.test"}`, 400, "invalid_request"},
	}
	for _, c := range cases {
		status, body := e.post(t, c.path, c.auth, c.body)
		if status != c.status || errorCode(t, body) != c.code {
			t.Errorf("%s: status %d, body %v; want %d %s", c.name, status, body, c.status, c.code)
		}
	}
}

func TestV1LogsOnlyMethodClientStatusAndLatency(t *testing.T) {
	e := newV1(t)
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	const receipt = "CONFIDENTIAL-RECEIPT-BODY 123.45"
	e.post(t, "/v1/expenses", "Bearer "+e.full, `{"id":"log-1","employee":"dana@example.test","receiptText":"`+receipt+`"}`)
	e.post(t, "/v1/expenses", "Bearer "+e.checkOnly, `{"id":"log-2","employee":"dana@example.test","receiptText":"`+receipt+`"}`)
	e.post(t, "/v1/policy-checks", "Bearer sg_wrong-token", `{}`)
	// Closing the Temporal client makes the next submission fail inside the service.
	e.temporal.Close()
	status, _ := e.post(t, "/v1/expenses", "Bearer "+e.full, `{"id":"log-3","employee":"dana@example.test","receiptText":"`+receipt+`"}`)
	out := buf.String()
	if status != 500 || !regexp.MustCompile(`v1 method=submit_expense client=agent-full status=500 latency=\S+ error=("temporal \w+"|canceled|other)\n`).MatchString(out) {
		t.Errorf("failure line missing or not categorised (status %d):\n%s", status, out)
	}
	for _, want := range []string{
		"v1 method=submit_expense client=agent-full status=202 latency=",
		"v1 method=submit_expense client=agent-check status=403 latency=",
		"v1 method=check_policy client=- status=401 latency=",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q:\n%s", want, out)
		}
	}
	for _, secret := range []string{receipt, e.full, e.checkOnly, "sg_wrong-token", "dana@example.test"} {
		if strings.Contains(out, secret) {
			t.Errorf("log contains %q:\n%s", secret, out)
		}
	}
}
