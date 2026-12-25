package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"

	"github.com/QuangNg14/spend-guard/expense"
	"github.com/QuangNg14/spend-guard/receipt"
	"github.com/QuangNg14/spend-guard/store"
)

type expenseRequest struct {
	ID          string `json:"id"`
	ReceiptText string `json:"receiptText"`
}

// postExpense submits an expense of the signed-in person's own.
func (s *Server) postExpense(w http.ResponseWriter, r *http.Request, p store.Person) {
	var req expenseRequest
	if !decode(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.ID) == "" || strings.TrimSpace(req.ReceiptText) == "" {
		fail(w, http.StatusBadRequest, "id and receiptText are required")
		return
	}
	if _, err := s.startExpense(r.Context(), req.ID, p.ID, req.ReceiptText); err != nil {
		reply(w, 0, nil, err)
		return
	}
	e, err := store.GetExpense(r.Context(), s.DB, req.ID)
	reply(w, http.StatusAccepted, e, err)
}

// startExpense stores the receipt, then starts the workflow under the expense id, so a retry neither duplicates the
// expense nor starts a second workflow.
func (s *Server) startExpense(ctx context.Context, id, employee, receiptText string) (bool, error) {
	created, err := store.CreateExpense(ctx, s.DB, id, employee, receiptText)
	if err != nil {
		return false, err
	}
	_, err = s.startWorkflow(ctx, id)
	return created, err
}

// startWorkflow reports whether the expense had no workflow yet.
func (s *Server) startWorkflow(ctx context.Context, id string) (bool, error) {
	_, err := s.Temporal.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                                       id,
		TaskQueue:                                s.TaskQueue,
		WorkflowIDReusePolicy:                    enums.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE,
		WorkflowExecutionErrorWhenAlreadyStarted: true,
	}, expense.Workflow, expense.Input{
		ExpenseID:         id,
		ApprovalTimeout:   s.ApprovalTimeout,
		EscalationTimeout: s.EscalationTimeout,
	})
	var started *serviceerror.WorkflowExecutionAlreadyStarted
	if errors.As(err, &started) {
		return false, nil
	}
	return err == nil, err
}

// Resume starts a workflow for every expense in the given statuses that has none and has not changed for longer than
// age, and returns how many it started. The receipt goes to PostgreSQL and the workflow to Temporal, so a server that
// stops in between, or a Temporal that lost its data, leaves an expense nobody is working on. A new workflow
// continues from the recorded status; starting one that exists changes nothing.
func (s *Server) Resume(ctx context.Context, statuses []string, age time.Duration) (int, error) {
	ids, err := store.Untouched(ctx, s.DB, statuses, age)
	if err != nil {
		return 0, err
	}
	resumed := 0
	for _, id := range ids {
		started, err := s.startWorkflow(ctx, id)
		if err != nil {
			return resumed, err
		}
		if started {
			resumed++
		}
	}
	return resumed, nil
}

func (s *Server) listExpenses(w http.ResponseWriter, r *http.Request, p store.Person) {
	employee := p.ID
	if p.Has(reviewers...) {
		employee = ""
	}
	es, err := store.RecentExpenses(r.Context(), s.DB, employee, 20)
	reply(w, http.StatusOK, es, err)
}

func (s *Server) getExpense(w http.ResponseWriter, r *http.Request, p store.Person) {
	e, err := store.GetExpense(r.Context(), s.DB, r.PathValue("id"))
	if err == nil && !p.Is(e.Employee) && !p.Has(reviewers...) {
		err = store.ErrNotFound // do not confirm that someone else's expense exists
	}
	reply(w, http.StatusOK, e, err)
}

type approvalRequest struct {
	Approved bool   `json:"approved"`
	Note     string `json:"note"`
}

type correctionRequest struct {
	ID     string         `json:"id"`
	Fields receipt.Fields `json:"fields"`
	Reason string         `json:"reason"`
}

func (s *Server) correctExpense(w http.ResponseWriter, r *http.Request, p store.Person) {
	var req correctionRequest
	if !decode(w, r, &req) {
		return
	}
	f := req.Fields
	_, dateErr := time.Parse(time.DateOnly, f.Date)
	switch {
	case strings.TrimSpace(req.ID) == "" || strings.TrimSpace(req.Reason) == "":
		fail(w, http.StatusBadRequest, "id and reason are required")
	case strings.TrimSpace(f.Merchant) == "" || f.TotalCents <= 0 || !currencyCode.MatchString(f.Currency):
		fail(w, http.StatusBadRequest, "merchant, a positive totalCents and a three-letter currency are required")
	case f.Date != "" && dateErr != nil:
		fail(w, http.StatusBadRequest, "date must be YYYY-MM-DD or empty")
	default:
		id := r.PathValue("id")
		e, err := store.GetExpense(r.Context(), s.DB, id)
		if err != nil {
			reply(w, 0, nil, err)
			return
		}
		if p.Is(e.Employee) {
			fail(w, http.StatusForbidden, "someone else must correct your expense")
			return
		}
		if err := store.CorrectExpense(r.Context(), s.DB, id, req.ID, p.ID, req.Reason, f); err != nil {
			reply(w, 0, nil, err)
			return
		}
		e, err = store.GetExpense(r.Context(), s.DB, id)
		reply(w, http.StatusOK, e, err)
	}
}

// approveExpense passes a decision to the waiting workflow. A manager decides first and finance after escalation,
// and nobody decides on their own expense, whatever roles they hold.
func (s *Server) approveExpense(w http.ResponseWriter, r *http.Request, p store.Person) {
	var req approvalRequest
	if !decode(w, r, &req) {
		return
	}
	id := r.PathValue("id")
	e, err := store.GetExpense(r.Context(), s.DB, id)
	if err != nil {
		reply(w, 0, nil, err)
		return
	}
	role := map[string]string{"needs_approval": store.RoleApprover, "escalated": store.RoleFinance}[e.Status]
	switch {
	case role == "":
		fail(w, http.StatusConflict, "expense is "+e.Status+", not waiting for approval")
	case p.Is(e.Employee):
		fail(w, http.StatusForbidden, "someone else must decide on your expense")
	case !p.Has(role):
		fail(w, http.StatusForbidden, "this expense now needs the role "+role)
	default:
		err = s.Temporal.SignalWorkflow(r.Context(), id, "", expense.ApprovalSignal,
			expense.Approval{Approved: req.Approved, Approver: p.ID, Note: req.Note})
		reply(w, http.StatusAccepted, map[string]string{"status": "signalled"}, err)
	}
}
