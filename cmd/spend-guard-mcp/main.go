// Command spend-guard-mcp is a stdio MCP server that exposes the Spend Guard v1 API to agents as two tools.
// It forwards each call with the client's own token; the API decides what the client may do.
package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/QuangNg14/spend-guard/api"
)

type v1Client struct {
	baseURL, token string
}

// post calls one v1 method; a non-2xx answer becomes a tool error carrying the contract's error code.
func (c v1Client) post(ctx context.Context, method, path string, in, out any) error {
	start := time.Now()
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("spend guard unreachable: %w", err)
	}
	defer resp.Body.Close()
	log.Printf("tool=%s status=%d latency=%s", method, resp.StatusCode, time.Since(start).Round(time.Microsecond))
	if resp.StatusCode >= 300 {
		var e api.ErrorResponse
		json.NewDecoder(resp.Body).Decode(&e)
		return fmt.Errorf("%s: %s", e.Error.Code, e.Error.Message)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func main() {
	c := v1Client{baseURL: cmp.Or(os.Getenv("SPEND_GUARD_URL"), "http://127.0.0.1:8080"), token: os.Getenv("SPEND_GUARD_TOKEN")}
	if c.token == "" {
		log.Fatal("SPEND_GUARD_TOKEN is required")
	}

	s := mcp.NewServer(&mcp.Implementation{Name: "spend-guard", Version: "1.0.0"}, nil)
	mcp.AddTool(s, &mcp.Tool{
		Name:        api.ScopeCheckPolicy,
		Description: "Check a spend against the current company spend policy before submitting it. Returns the outcome (approved, needs_approval or declined) and the reasons.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in api.PolicyCheckRequest) (*mcp.CallToolResult, api.PolicyCheckResponse, error) {
		var out api.PolicyCheckResponse
		return nil, out, c.post(ctx, api.ScopeCheckPolicy, "/v1/policy-checks", in, &out)
	})
	mcp.AddTool(s, &mcp.Tool{
		Name: api.ScopeSubmitExpense,
		Description: "Submit a receipt as an expense. Over-limit expenses wait for a human approver. " +
			"Calling again with the same id and content changes nothing and returns the expense's current status.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in api.ExpenseRequest) (*mcp.CallToolResult, api.ExpenseResponse, error) {
		var out api.ExpenseResponse
		return nil, out, c.post(ctx, api.ScopeSubmitExpense, "/v1/expenses", in, &out)
	})
	if err := s.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		log.Fatal(err)
	}
}
