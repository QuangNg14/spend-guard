package expense

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"

	"github.com/QuangNg14/spend-guard/policy"
	"github.com/QuangNg14/spend-guard/receipt"
	"github.com/QuangNg14/spend-guard/store"
)

var fields = receipt.Fields{Merchant: "Skyline Air", Date: "2026-10-14", Currency: "USD", TotalCents: 64000}

type run struct {
	result      Result
	elapsed     time.Duration
	escalatedAt time.Duration
	recorded    []Approval
	posts       int
}

// execute runs the workflow with stubbed activities; signals are sent at the given offsets from the start.
func execute(t *testing.T, outcome policy.Outcome, signals map[time.Duration]Approval) run {
	t.Helper()
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterActivity(&Activities{})
	start := env.Now()
	var r run
	var a *Activities
	env.OnActivity(a.Extract, mock.Anything, "exp-1").Return(fields, nil)
	env.OnActivity(a.Evaluate, mock.Anything, "exp-1", fields).Return(policy.Decision{Outcome: outcome}, nil)
	env.OnActivity(a.Escalate, mock.Anything, "exp-1").Return(func(context.Context, string) error {
		r.escalatedAt = env.Now().Sub(start)
		return nil
	})
	env.OnActivity(a.RecordApproval, mock.Anything, "exp-1", mock.Anything).Return(func(_ context.Context, _ string, ap Approval) error {
		r.recorded = append(r.recorded, ap)
		return nil
	})
	env.OnActivity(a.Post, mock.Anything, "exp-1").Return(func(context.Context, string) (int64, error) {
		r.posts++
		return 41, nil
	})
	for at, ap := range signals {
		env.RegisterDelayedCallback(func() { env.SignalWorkflow(ApprovalSignal, ap) }, at)
	}
	env.ExecuteWorkflow(Workflow, Input{ExpenseID: "exp-1", ApprovalTimeout: 48 * time.Hour, EscalationTimeout: 24 * time.Hour})
	if !env.IsWorkflowCompleted() || env.GetWorkflowError() != nil {
		t.Fatalf("workflow did not complete: %v", env.GetWorkflowError())
	}
	if err := env.GetWorkflowResult(&r.result); err != nil {
		t.Fatal(err)
	}
	r.elapsed = env.Now().Sub(start)
	return r
}

func TestApprovedSpendPostsWithoutWaiting(t *testing.T) {
	r := execute(t, policy.Approved, nil)
	if r.result != (Result{Status: "posted", LedgerEntryID: 41}) || r.posts != 1 || r.escalatedAt != 0 || len(r.recorded) != 0 || r.elapsed != 0 {
		t.Fatalf("%+v", r)
	}
}

func TestDeclinedSpendNeverPosts(t *testing.T) {
	r := execute(t, policy.Declined, nil)
	if r.result.Status != "declined" || r.posts != 0 || len(r.recorded) != 0 {
		t.Fatalf("%+v", r)
	}
}

func TestManagerApprovalBeforeTheTimeoutPosts(t *testing.T) {
	ap := Approval{Approved: true, Approver: "manager@example.test", Note: "client visit"}
	r := execute(t, policy.NeedsApproval, map[time.Duration]Approval{3 * time.Hour: ap})
	if r.result.Status != "posted" || r.posts != 1 || r.escalatedAt != 0 || len(r.recorded) != 1 || r.recorded[0] != ap {
		t.Fatalf("%+v", r)
	}
	if r.elapsed != 3*time.Hour {
		t.Fatalf("posted after %v, want right after the 3h approval", r.elapsed)
	}
}

func TestManagerRejectionNeverPosts(t *testing.T) {
	ap := Approval{Approved: false, Approver: "manager@example.test", Note: "personal travel"}
	r := execute(t, policy.NeedsApproval, map[time.Duration]Approval{time.Hour: ap})
	if r.result.Status != "rejected" || r.posts != 0 || len(r.recorded) != 1 || r.recorded[0] != ap {
		t.Fatalf("%+v", r)
	}
}

func TestSilenceEscalatesThenFinanceApproves(t *testing.T) {
	ap := Approval{Approved: true, Approver: "finance@example.test"}
	r := execute(t, policy.NeedsApproval, map[time.Duration]Approval{50 * time.Hour: ap})
	if r.escalatedAt != 48*time.Hour || r.result.Status != "posted" || r.posts != 1 || r.recorded[0] != ap {
		t.Fatalf("%+v", r)
	}
}

func TestSilenceAfterEscalationRejects(t *testing.T) {
	r := execute(t, policy.NeedsApproval, nil)
	want := Approval{Approved: false, Approver: "system", Note: "no decision after escalation"}
	if r.escalatedAt != 48*time.Hour || r.elapsed != 72*time.Hour || r.result.Status != "rejected" || r.posts != 0 ||
		len(r.recorded) != 1 || r.recorded[0] != want {
		t.Fatalf("%+v", r)
	}
}

func TestUnreadableReceiptNeverPosts(t *testing.T) {
	r := execute(t, policy.NeedsReceipt, nil)
	if r.result.Status != "needs_receipt" || r.posts != 0 || len(r.recorded) != 0 {
		t.Fatalf("%+v", r)
	}
}

func TestExtractionGivesUpAfterThreeAttempts(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterActivity(&Activities{})
	var a *Activities
	attempts := 0
	env.OnActivity(a.Extract, mock.Anything, "exp-1").Return(func(context.Context, string) (receipt.Fields, error) {
		attempts++
		return receipt.Fields{}, errors.New("model answer has no JSON object")
	})
	env.OnActivity(a.Evaluate, mock.Anything, "exp-1", receipt.Fields{}).
		Return(policy.Decision{Outcome: policy.NeedsReceipt, Reasons: []string{"no positive total was found"}}, nil)
	env.ExecuteWorkflow(Workflow, Input{ExpenseID: "exp-1", ApprovalTimeout: time.Hour, EscalationTimeout: time.Hour})
	var res Result
	if err := env.GetWorkflowResult(&res); err != nil || res.Status != "needs_receipt" || attempts != 3 {
		t.Fatalf("result %+v, err %v, extraction attempts %d; want needs_receipt after 3", res, err, attempts)
	}
}

func TestPermanentStoreErrorsAreNotRetried(t *testing.T) {
	var app *temporal.ApplicationError
	if err := permanent(fmt.Errorf("%w: expense e is submitted, not approved", store.ErrInvalid)); !errors.As(err, &app) || !app.NonRetryable() {
		t.Fatalf("refused state change: %v", err)
	}
	if err := permanent(&pgconn.PgError{Code: "23514"}); !errors.As(err, &app) || !app.NonRetryable() {
		t.Fatalf("check violation: %v", err)
	}
	transient := errors.New("connection reset by peer")
	if err := permanent(transient); err != transient {
		t.Fatalf("a transient error must stay retryable: %v", err)
	}
}
