// Package expense runs one expense from submission to a ledger posting as a Temporal workflow.
package expense

import (
	"context"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/QuangNg14/spend-guard/internal/telemetry"
	"github.com/QuangNg14/spend-guard/policy"
	"github.com/QuangNg14/spend-guard/receipt"
	"github.com/QuangNg14/spend-guard/store"
)

const (
	TaskQueue      = "expenses"
	ApprovalSignal = "approval"
)

// Input carries only the expense id; the receipt text stays in PostgreSQL, out of workflow history.
type Input struct {
	ExpenseID         string
	ApprovalTimeout   time.Duration
	EscalationTimeout time.Duration
}

type Approval struct {
	Approved bool   `json:"approved"`
	Approver string `json:"approver"`
	Note     string `json:"note"`
}

type Result struct {
	Status        string `json:"status"`
	LedgerEntryID int64  `json:"ledgerEntryId"`
}

func Workflow(ctx workflow.Context, in Input) (Result, error) {
	var a *Activities
	retry := &temporal.RetryPolicy{InitialInterval: time.Second, MaximumInterval: 30 * time.Second}
	quick := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: 10 * time.Second, RetryPolicy: retry})
	extract := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: 15 * time.Minute,
		RetryPolicy: &temporal.RetryPolicy{InitialInterval: time.Second, MaximumInterval: 30 * time.Second, MaximumAttempts: 3}})

	// A receipt that cannot be read after three attempts is evaluated with no fields, which routes it to needs_receipt.
	var fields receipt.Fields
	if err := workflow.ExecuteActivity(extract, a.Extract, in.ExpenseID).Get(ctx, &fields); err != nil {
		fields = receipt.Fields{}
	}
	var d policy.Decision
	if err := workflow.ExecuteActivity(quick, a.Evaluate, in.ExpenseID, fields).Get(ctx, &d); err != nil {
		return Result{}, err
	}
	switch d.Outcome {
	case policy.Declined, policy.NeedsReceipt:
		return Result{Status: string(d.Outcome)}, nil
	case policy.NeedsApproval:
		ap, err := awaitApproval(ctx, quick, in)
		if err != nil {
			return Result{}, err
		}
		if err := workflow.ExecuteActivity(quick, a.RecordApproval, in.ExpenseID, ap).Get(ctx, nil); err != nil {
			return Result{}, err
		}
		if !ap.Approved {
			return Result{Status: "rejected"}, nil
		}
	}
	var entry int64
	if err := workflow.ExecuteActivity(quick, a.Post, in.ExpenseID).Get(ctx, &entry); err != nil {
		return Result{}, err
	}
	return Result{Status: "posted", LedgerEntryID: entry}, nil
}

// awaitApproval waits for the manager, escalates to finance after ApprovalTimeout,
// and rejects if nobody decides within EscalationTimeout after that.
func awaitApproval(ctx, actx workflow.Context, in Input) (Approval, error) {
	var a *Activities
	ch := workflow.GetSignalChannel(ctx, ApprovalSignal)
	var ap Approval
	if ok, _ := ch.ReceiveWithTimeout(ctx, in.ApprovalTimeout, &ap); ok {
		return ap, nil
	}
	if err := workflow.ExecuteActivity(actx, a.Escalate, in.ExpenseID).Get(ctx, nil); err != nil {
		return ap, err
	}
	if ok, _ := ch.ReceiveWithTimeout(ctx, in.EscalationTimeout, &ap); ok {
		return ap, nil
	}
	return Approval{Approved: false, Approver: "system", Note: "no decision after escalation"}, nil
}

type Activities struct {
	DB        *pgxpool.Pool
	Extractor receipt.Extractor
	// CrashAfterLedgerInsert exits the process after the ledger commit but before Temporal hears about it.
	CrashAfterLedgerInsert bool
}

func (a *Activities) Extract(ctx context.Context, expenseID string) (receipt.Fields, error) {
	text, err := store.ReceiptText(ctx, a.DB, expenseID)
	if err != nil {
		return receipt.Fields{}, permanent(err)
	}
	x, err := a.Extractor.Extract(ctx, text)
	if err != nil {
		return receipt.Fields{}, err
	}
	return x.Fields, permanent(store.SaveExtraction(ctx, a.DB, expenseID, x))
}

func (a *Activities) Evaluate(ctx context.Context, expenseID string, f receipt.Fields) (policy.Decision, error) {
	d, err := store.DecideExpense(ctx, a.DB, expenseID, f.Spend())
	if err == nil {
		telemetry.Decision(ctx, "expense", string(d.Outcome))
	}
	return d, permanent(err)
}

func (a *Activities) Escalate(ctx context.Context, expenseID string) error {
	return permanent(store.EscalateExpense(ctx, a.DB, expenseID))
}

func (a *Activities) RecordApproval(ctx context.Context, expenseID string, ap Approval) error {
	return permanent(store.RecordApproval(ctx, a.DB, expenseID, ap.Approved, ap.Approver, ap.Note))
}

func (a *Activities) Post(ctx context.Context, expenseID string) (int64, error) {
	entry, err := store.PostExpense(ctx, a.DB, expenseID)
	if err == nil && a.CrashAfterLedgerInsert {
		os.Exit(3)
	}
	return entry, permanent(err)
}

// permanent stops Temporal from retrying an error that a retry cannot fix, such as a violated constraint.
func permanent(err error) error {
	if store.IsPermanent(err) {
		return temporal.NewNonRetryableApplicationError(err.Error(), "permanent", err)
	}
	return err
}
