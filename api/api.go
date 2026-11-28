// Package api exposes the policy service and the expense workflow over HTTP.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.temporal.io/sdk/client"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/QuangNg14/spend-guard/policy"
	"github.com/QuangNg14/spend-guard/store"
)

type Server struct {
	DB                *pgxpool.Pool
	Temporal          client.Client
	TaskQueue         string
	ApprovalTimeout   time.Duration
	EscalationTimeout time.Duration
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/policy", s.getPolicy)
	mux.HandleFunc("PUT /api/policy", s.putPolicy)
	mux.HandleFunc("POST /api/transactions", s.postTransaction)
	mux.HandleFunc("GET /api/transactions", s.listTransactions)
	mux.HandleFunc("POST /api/expenses", s.postExpense)
	mux.HandleFunc("GET /api/expenses", s.listExpenses)
	mux.HandleFunc("GET /api/expenses/{id}", s.getExpense)
	mux.HandleFunc("POST /api/expenses/{id}/approval", s.approveExpense)
	mux.HandleFunc("POST /api/expenses/{id}/corrections", s.correctExpense)
	mux.HandleFunc("GET /api/ledger", s.listLedger)
	mux.HandleFunc("GET /api/audit", s.listAudit)
	mux.HandleFunc("POST /v1/policy-checks", s.v1(ScopeCheckPolicy, s.v1CheckPolicy))
	mux.HandleFunc("POST /v1/expenses", s.v1(ScopeSubmitExpense, s.v1SubmitExpense))
	mux.Handle("GET /", http.FileServer(http.Dir("web/dist")))
	return mux
}

func (s *Server) getPolicy(w http.ResponseWriter, r *http.Request) {
	p, err := store.CurrentPolicy(r.Context(), s.DB)
	reply(w, http.StatusOK, p, err)
}

type policyEdit struct {
	BaseVersion int64 `json:"baseVersion"`
	policy.Policy
}

func (s *Server) putPolicy(w http.ResponseWriter, r *http.Request) {
	actor := strings.TrimSpace(r.Header.Get("X-Actor"))
	if actor == "" {
		fail(w, http.StatusBadRequest, "X-Actor header is required")
		return
	}
	var edit policyEdit
	if !decode(w, r, &edit) {
		return
	}
	p, err := store.SavePolicy(r.Context(), s.DB, actor, edit.BaseVersion, edit.Policy)
	reply(w, http.StatusOK, p, err)
}

type transactionRequest struct {
	ID string `json:"id"`
	policy.Spend
}

var currencyCode = regexp.MustCompile(`^[A-Z]{3}$`)

func (s *Server) postTransaction(w http.ResponseWriter, r *http.Request) {
	var req transactionRequest
	if !decode(w, r, &req) {
		return
	}
	switch {
	case strings.TrimSpace(req.ID) == "":
		fail(w, http.StatusBadRequest, "id is required and doubles as the idempotency key")
	case strings.TrimSpace(req.Merchant) == "" || strings.TrimSpace(req.Category) == "":
		fail(w, http.StatusBadRequest, "merchant and category are required")
	case req.AmountCents <= 0:
		fail(w, http.StatusBadRequest, "amountCents must be positive")
	case !currencyCode.MatchString(req.Currency):
		fail(w, http.StatusBadRequest, "currency must be a three-letter code such as USD")
	default:
		t, replayed, err := store.DecideTransaction(r.Context(), s.DB, req.ID, req.Spend)
		status := http.StatusCreated
		if replayed {
			status = http.StatusOK
		}
		reply(w, status, t, err)
	}
}

func (s *Server) listTransactions(w http.ResponseWriter, r *http.Request) {
	ts, err := store.RecentTransactions(r.Context(), s.DB, 20)
	reply(w, http.StatusOK, ts, err)
}

func (s *Server) listLedger(w http.ResponseWriter, r *http.Request) {
	es, err := store.RecentLedger(r.Context(), s.DB, 50)
	reply(w, http.StatusOK, es, err)
}

func (s *Server) listAudit(w http.ResponseWriter, r *http.Request) {
	es, err := store.RecentAudit(r.Context(), s.DB, 50)
	reply(w, http.StatusOK, es, err)
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		fail(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return false
	}
	return true
}

func reply(w http.ResponseWriter, status int, v any, err error) {
	switch {
	case err == nil:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(v)
	case errors.Is(err, store.ErrInvalid):
		fail(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, store.ErrNotFound):
		fail(w, http.StatusNotFound, err.Error())
	case errors.Is(err, store.ErrStale), errors.Is(err, store.ErrConflict):
		fail(w, http.StatusConflict, err.Error())
	default:
		log.Printf("request failed: %s", errorCategory(err))
		fail(w, http.StatusInternalServerError, "internal error")
	}
}

// errorCategory names the kind of failure without its message, which can carry request data.
func errorCategory(err error) string {
	var pg *pgconn.PgError
	switch {
	case errors.As(err, &pg):
		return "database " + pg.Code
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "canceled"
	}
	if s, ok := status.FromError(err); ok && s.Code() != codes.Unknown {
		return "temporal " + s.Code().String()
	}
	return "other"
}

func fail(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
