//go:build integration

package expense_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/QuangNg14/spend-guard/api"
	"github.com/QuangNg14/spend-guard/store"
)

// mcpSession starts the stdio MCP server as a child process with the given token and connects a real MCP client.
func (h *harness) mcpSession(token string, stderr *output) *mcp.ClientSession {
	h.t.Helper()
	bin := os.Getenv("MCP_BIN")
	if bin == "" {
		h.t.Fatal("MCP_BIN is required (run through scripts/local.py)")
	}
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), "SPEND_GUARD_URL="+h.api, "SPEND_GUARD_TOKEN="+token)
	cmd.Stderr = stderr
	c := mcp.NewClient(&mcp.Implementation{Name: "spend-guard-e2e", Version: "1.0.0"}, nil)
	session, err := c.Connect(context.Background(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { session.Close() })
	return session
}

// call invokes a tool and decodes its structured result; it returns the error text for a tool error.
func call[Out any](t *testing.T, s *mcp.ClientSession, tool string, args any) (Out, string) {
	t.Helper()
	var out Out
	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s: protocol error %v", tool, err)
	}
	if res.IsError {
		return out, res.Content[0].(*mcp.TextContent).Text
	}
	b, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out, ""
}

func TestAgentSubmitsOverMCPAndAHumanApproves(t *testing.T) {
	h := newHarness(t, time.Hour)
	h.startWorker()
	ctx := context.Background()
	full, err := store.CreateClient(ctx, h.db, "test", "expense-bot", []string{api.ScopeCheckPolicy, api.ScopeSubmitExpense}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	checkOnly, err := store.CreateClient(ctx, h.db, "test", "policy-bot", []string{api.ScopeCheckPolicy}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var adapterLog output
	agent := h.mcpSession(full, &adapterLog)

	tools, err := agent.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"check_policy", "submit_expense"}) {
		t.Fatalf("tools: %v", names)
	}

	check, errText := call[api.PolicyCheckResponse](t, agent, "check_policy",
		map[string]any{"merchant": "Skyline Air", "amountCents": 60000, "currency": "USD"})
	if errText != "" || check.Outcome != "needs_approval" || check.Category != "travel" {
		t.Fatalf("check_policy: %+v %s", check, errText)
	}

	submit := map[string]any{"id": "exp-mcp-1", "employee": "dana@example.test", "receiptText": travelReceipt}
	waitFor := func(status string) api.ExpenseResponse {
		deadline := time.Now().Add(45 * time.Second)
		for {
			e, errText := call[api.ExpenseResponse](t, agent, "submit_expense", submit)
			if errText != "" {
				t.Fatalf("submit_expense: %s", errText)
			}
			if e.Status == status {
				return e
			}
			if time.Now().After(deadline) {
				t.Fatalf("expense is %q after 45s, want %q", e.Status, status)
			}
			time.Sleep(300 * time.Millisecond)
		}
	}
	waiting := waitFor("needs_approval")
	if waiting.Outcome != "needs_approval" || waiting.Reasons[0] != "$600.00 exceeds the travel limit of $500.00" {
		t.Fatalf("waiting expense: %+v", waiting)
	}
	if code := h.post("/api/expenses/exp-mcp-1/approval", map[string]any{"approved": true}, "manager@example.test"); code != 202 {
		t.Fatalf("human approval: status %d", code)
	}
	waitFor("posted")
	if rows := h.ledger("exp-mcp-1"); len(rows) != 1 || rows[0].amount != 60000 {
		t.Fatalf("ledger: %+v", rows)
	}

	limited := h.mcpSession(checkOnly, &output{})
	_, errText = call[api.ExpenseResponse](t, limited, "submit_expense",
		map[string]any{"id": "exp-mcp-2", "employee": "dana@example.test", "receiptText": lunchReceipt})
	if errText != "forbidden: client policy-bot may not call submit_expense" {
		t.Fatalf("out-of-scope call: %q", errText)
	}
	var exists bool
	h.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM expenses WHERE id = 'exp-mcp-2')`).Scan(&exists)
	if exists {
		t.Fatal("an out-of-scope call created an expense")
	}
	stranger := h.mcpSession("sg_not-a-token", &output{})
	if _, errText = call[api.PolicyCheckResponse](t, stranger, "check_policy",
		map[string]any{"merchant": "Skyline Air", "amountCents": 100, "currency": "USD"}); !strings.HasPrefix(errText, "unauthenticated:") {
		t.Fatalf("unknown token: %q", errText)
	}

	logged := adapterLog.String()
	if !strings.Contains(logged, "tool=submit_expense status=202") || strings.Contains(logged, full) || strings.Contains(logged, "SKYLINE AIR") {
		t.Fatalf("adapter log should hold tool, status and latency only:\n%s", logged)
	}
}
