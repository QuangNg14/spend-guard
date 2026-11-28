package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/QuangNg14/spend-guard/policy"
	"github.com/QuangNg14/spend-guard/receipt"
	"github.com/QuangNg14/spend-guard/store"
)

// The v1 API is the contract agents rely on. Every request needs a bearer token whose client holds the method's
// scope; errors carry a stable code alongside the HTTP status.

type PolicyCheckRequest struct {
	Merchant    string `json:"merchant" jsonschema:"merchant name as printed on the receipt"`
	Category    string `json:"category,omitempty" jsonschema:"spend category; looked up from the merchant directory when omitted"`
	AmountCents int64  `json:"amountCents" jsonschema:"amount in cents, greater than zero"`
	Currency    string `json:"currency" jsonschema:"ISO 4217 code such as USD"`
}

type PolicyCheckResponse struct {
	Category        string   `json:"category"`
	Outcome         string   `json:"outcome" jsonschema:"approved, needs_approval or declined"`
	ReceiptRequired bool     `json:"receiptRequired"`
	Reasons         []string `json:"reasons"`
	PolicyVersion   int64    `json:"policyVersion"`
}

type ExpenseRequest struct {
	ID          string `json:"id" jsonschema:"client-chosen expense id; resubmitting the same id and content returns the current state"`
	Employee    string `json:"employee" jsonschema:"employee the expense belongs to"`
	ReceiptText string `json:"receiptText" jsonschema:"full receipt text"`
}

type ExpenseResponse struct {
	ID      string   `json:"id"`
	Status  string   `json:"status" jsonschema:"submitted, needs_approval, escalated, approved, rejected, declined, posted or reversed"`
	Outcome string   `json:"outcome,omitempty"`
	Reasons []string `json:"reasons,omitempty"`
}

type ErrorResponse struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

const (
	ScopeCheckPolicy   = "check_policy"
	ScopeSubmitExpense = "submit_expense"
)

type statusWriter struct {
	http.ResponseWriter
	status  int
	failure string
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// v1 authenticates the caller, enforces the method's scope and logs the call without its body or token.
func (s *Server) v1(method string, h func(w http.ResponseWriter, r *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		clientID := "-"
		defer func() {
			line := fmt.Sprintf("v1 method=%s client=%s status=%d latency=%s", method, clientID, sw.status, time.Since(start).Round(time.Microsecond))
			if sw.failure != "" {
				line += " error=" + sw.failure
			}
			log.Print(line)
		}()
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || token == "" {
			v1Fail(sw, http.StatusUnauthorized, "unauthenticated", "a bearer token is required")
			return
		}
		c, err := store.ClientForToken(r.Context(), s.DB, token)
		if errors.Is(err, store.ErrNotFound) {
			v1Fail(sw, http.StatusUnauthorized, "unauthenticated", "unknown token")
			return
		}
		if err != nil {
			v1Reply(sw, 0, nil, err)
			return
		}
		clientID = c.ID
		if !slices.Contains(c.Scopes, method) {
			v1Fail(sw, http.StatusForbidden, "forbidden", fmt.Sprintf("client %s may not call %s", c.ID, method))
			return
		}
		h(sw, r)
	}
}

func (s *Server) v1CheckPolicy(w http.ResponseWriter, r *http.Request) {
	var req PolicyCheckRequest
	if !v1Decode(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Merchant) == "" || req.AmountCents <= 0 || !currencyCode.MatchString(req.Currency) {
		v1Fail(w, http.StatusBadRequest, "invalid_request", "merchant, a positive amountCents and a three-letter currency are required")
		return
	}
	spend := receipt.Fields{Merchant: req.Merchant, Currency: req.Currency, TotalCents: req.AmountCents}.Spend()
	if req.Category != "" {
		spend.Category = req.Category
	}
	p, err := store.CurrentPolicy(r.Context(), s.DB)
	if err != nil {
		v1Reply(w, 0, nil, err)
		return
	}
	d := policy.Evaluate(p, spend)
	v1Reply(w, http.StatusOK, PolicyCheckResponse{
		Category: spend.Category, Outcome: string(d.Outcome), ReceiptRequired: d.ReceiptRequired,
		Reasons: d.Reasons, PolicyVersion: d.PolicyVersion,
	}, nil)
}

// v1SubmitExpense answers 202 when the expense is new and 200 with its current state when it already exists.
func (s *Server) v1SubmitExpense(w http.ResponseWriter, r *http.Request) {
	var req ExpenseRequest
	if !v1Decode(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.ID) == "" || strings.TrimSpace(req.Employee) == "" || strings.TrimSpace(req.ReceiptText) == "" {
		v1Fail(w, http.StatusBadRequest, "invalid_request", "id, employee and receiptText are required")
		return
	}
	created, err := s.startExpense(r.Context(), expenseRequest(req))
	if err != nil {
		v1Reply(w, 0, nil, err)
		return
	}
	e, err := store.GetExpense(r.Context(), s.DB, req.ID)
	if err != nil {
		v1Reply(w, 0, nil, err)
		return
	}
	resp := ExpenseResponse{ID: e.ID, Status: e.Status}
	if e.Decision != nil {
		resp.Outcome, resp.Reasons = string(e.Decision.Outcome), e.Decision.Reasons
	}
	status := http.StatusOK
	if created {
		status = http.StatusAccepted
	}
	v1Reply(w, status, resp, nil)
}

func v1Decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		v1Fail(w, http.StatusBadRequest, "invalid_request", "body must be a JSON object with only the documented fields")
		return false
	}
	return true
}

func v1Reply(w http.ResponseWriter, status int, v any, err error) {
	switch {
	case err == nil:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(v)
	case errors.Is(err, store.ErrConflict):
		v1Fail(w, http.StatusConflict, "conflict", "this id was already used with different content")
	default:
		if sw, ok := w.(*statusWriter); ok {
			sw.failure = errorCategory(err)
		}
		v1Fail(w, http.StatusInternalServerError, "internal", "internal error")
	}
}

func v1Fail(w http.ResponseWriter, status int, code, msg string) {
	var e ErrorResponse
	e.Error.Code, e.Error.Message = code, msg
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(e)
}
