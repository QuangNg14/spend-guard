package api

import (
	"errors"
	"net/http"
	"strings"

	"go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"

	"github.com/QuangNg14/spend-guard/expense"
	"github.com/QuangNg14/spend-guard/store"
)

type expenseRequest struct {
	ID          string `json:"id"`
	Employee    string `json:"employee"`
	ReceiptText string `json:"receiptText"`
}

// postExpense stores the receipt, then starts the workflow under the expense id, so a retry neither duplicates the
// expense nor starts a second workflow.
func (s *Server) postExpense(w http.ResponseWriter, r *http.Request) {
	var req expenseRequest
	if !decode(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.ID) == "" || strings.TrimSpace(req.Employee) == "" || strings.TrimSpace(req.ReceiptText) == "" {
		fail(w, http.StatusBadRequest, "id, employee and receiptText are required")
		return
	}
	ctx := r.Context()
	if err := store.CreateExpense(ctx, s.DB, req.ID, req.Employee, req.ReceiptText); err != nil {
		reply(w, 0, nil, err)
		return
	}
	_, err := s.Temporal.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                    req.ID,
		TaskQueue:             s.TaskQueue,
		WorkflowIDReusePolicy: enums.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE,
	}, expense.Workflow, expense.Input{
		ExpenseID:         req.ID,
		ApprovalTimeout:   s.ApprovalTimeout,
		EscalationTimeout: s.EscalationTimeout,
	})
	var started *serviceerror.WorkflowExecutionAlreadyStarted
	if errors.As(err, &started) {
		err = nil
	}
	if err != nil {
		reply(w, 0, nil, err)
		return
	}
	e, err := store.GetExpense(ctx, s.DB, req.ID)
	reply(w, http.StatusAccepted, e, err)
}

func (s *Server) listExpenses(w http.ResponseWriter, r *http.Request) {
	es, err := store.RecentExpenses(r.Context(), s.DB, 20)
	reply(w, http.StatusOK, es, err)
}

func (s *Server) getExpense(w http.ResponseWriter, r *http.Request) {
	e, err := store.GetExpense(r.Context(), s.DB, r.PathValue("id"))
	reply(w, http.StatusOK, e, err)
}

type approvalRequest struct {
	Approved bool   `json:"approved"`
	Note     string `json:"note"`
}

func (s *Server) approveExpense(w http.ResponseWriter, r *http.Request) {
	actor := strings.TrimSpace(r.Header.Get("X-Actor"))
	if actor == "" {
		fail(w, http.StatusBadRequest, "X-Actor header is required")
		return
	}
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
	if e.Status != "needs_approval" && e.Status != "escalated" {
		fail(w, http.StatusConflict, "expense is "+e.Status+", not waiting for approval")
		return
	}
	err = s.Temporal.SignalWorkflow(r.Context(), id, "", expense.ApprovalSignal,
		expense.Approval{Approved: req.Approved, Approver: actor, Note: req.Note})
	reply(w, http.StatusAccepted, map[string]string{"status": "signalled"}, err)
}
