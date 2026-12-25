//go:build integration

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/QuangNg14/spend-guard/internal/pgtest"
	"github.com/QuangNg14/spend-guard/store"
)

// A caller that sends too fast is told to wait. Other callers, and the same name as a person and as a client, are
// counted apart, and unknown tokens leave nothing behind.
func TestRateLimitIsPerCaller(t *testing.T) {
	db, _ := pgtest.New(t)
	s := &Server{DB: db, RateLimit: 0.5} // two requests at once would take four seconds to earn back
	srv := httptest.NewServer(s.Routes())
	t.Cleanup(srv.Close)
	c := &caller{t: t, url: srv.URL}
	dana, eve := c.as(s, "dana@example.test"), c.as(s, "eve@example.test")
	bot, err := store.CreateClient(context.Background(), db, "test", "dana@example.test", []string{ScopeCheckPolicy}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	send := func(method, path, token, body string) (*http.Response, string) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var e ErrorResponse
		json.NewDecoder(resp.Body).Decode(&e)
		return resp, e.Error.Code
	}
	const check = `{"merchant":"Harbor Deli","amountCents":100,"currency":"USD"}`

	if resp, _ := send("GET", "/api/me", dana.token, ""); resp.StatusCode != 200 {
		t.Fatalf("first request: status %d", resp.StatusCode)
	}
	if resp, _ := send("GET", "/api/me", dana.token, ""); resp.StatusCode != 429 || resp.Header.Get("Retry-After") != "1" {
		t.Fatalf("second request: status %d, Retry-After %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	if resp, _ := send("GET", "/api/me", eve.token, ""); resp.StatusCode != 200 {
		t.Fatalf("someone else: status %d", resp.StatusCode)
	}
	if resp, _ := send("POST", "/v1/policy-checks", bot, check); resp.StatusCode != 200 {
		t.Fatalf("a client: status %d", resp.StatusCode)
	}
	if resp, code := send("POST", "/v1/policy-checks", bot, check); resp.StatusCode != 429 || code != "rate_limited" || resp.Header.Get("Retry-After") != "1" {
		t.Fatalf("a client's second call: status %d, code %q", resp.StatusCode, code)
	}
	for _, token := range []string{"wrong", "guess"} {
		if resp, _ := send("GET", "/api/me", token, ""); resp.StatusCode != 401 {
			t.Fatalf("unknown token: status %d", resp.StatusCode)
		}
	}
	if len(s.limits.callers) != 3 {
		t.Fatalf("%d callers are tracked, want 3", len(s.limits.callers))
	}
}
