// Package api exposes the policy service and the expense workflow over HTTP.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.temporal.io/sdk/client"
	"golang.org/x/time/rate"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/QuangNg14/spend-guard/internal/telemetry"
	"github.com/QuangNg14/spend-guard/policy"
	"github.com/QuangNg14/spend-guard/store"
)

type Server struct {
	DB                *pgxpool.Pool
	Temporal          client.Client
	TaskQueue         string
	ApprovalTimeout   time.Duration
	EscalationTimeout time.Duration
	RateLimit         float64 // requests per second for each caller; zero means no limit

	limits limiter
}

func (s *Server) Routes() http.Handler {
	s.limits = limiter{perSecond: s.RateLimit, callers: map[string]*rate.Limiter{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/me", s.signedIn(s.me))
	mux.HandleFunc("GET /api/policy", s.signedIn(s.getPolicy))
	mux.HandleFunc("PUT /api/policy", s.signedIn(s.putPolicy, store.RoleAdmin))
	mux.HandleFunc("GET /api/budgets", s.signedIn(s.listBudgets, store.RoleAdmin, store.RoleFinance))
	mux.HandleFunc("POST /api/transactions", s.signedIn(s.postTransaction, store.RoleAdmin))
	mux.HandleFunc("GET /api/transactions", s.signedIn(s.listTransactions, store.RoleAdmin, store.RoleFinance))
	mux.HandleFunc("POST /api/expenses", s.signedIn(s.postExpense))
	mux.HandleFunc("GET /api/expenses", s.signedIn(s.listExpenses))
	mux.HandleFunc("GET /api/expenses/{id}", s.signedIn(s.getExpense))
	mux.HandleFunc("POST /api/expenses/{id}/approval", s.signedIn(s.approveExpense, store.RoleApprover, store.RoleFinance))
	mux.HandleFunc("POST /api/expenses/{id}/corrections", s.signedIn(s.correctExpense, store.RoleOperator))
	mux.HandleFunc("GET /api/ledger", s.signedIn(s.listLedger, store.RoleAdmin, store.RoleFinance))
	mux.HandleFunc("GET /api/audit", s.signedIn(s.listAudit, store.RoleAdmin, store.RoleFinance))
	mux.HandleFunc("POST /v1/policy-checks", s.v1(ScopeCheckPolicy, s.v1CheckPolicy))
	mux.HandleFunc("POST /v1/expenses", s.v1(ScopeSubmitExpense, s.v1SubmitExpense))
	mux.Handle("GET /", page(http.FileServer(http.Dir("web/dist"))))
	return mux
}

// page adds the headers that keep another site from running script in the UI, where the sign-in token lives, or
// from framing it to trick someone into approving an expense.
func page(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if r.TLS != nil {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		}
		h.ServeHTTP(w, r)
	})
}

func (s *Server) getPolicy(w http.ResponseWriter, r *http.Request, _ store.Person) {
	p, err := store.CurrentPolicy(r.Context(), s.DB)
	reply(w, http.StatusOK, p, err)
}

func (s *Server) listBudgets(w http.ResponseWriter, r *http.Request, _ store.Person) {
	uses, err := store.Budgets(r.Context(), s.DB)
	reply(w, http.StatusOK, uses, err)
}

type policyEdit struct {
	BaseVersion int64 `json:"baseVersion"`
	policy.Policy
}

func (s *Server) putPolicy(w http.ResponseWriter, r *http.Request, p store.Person) {
	var edit policyEdit
	if !decode(w, r, &edit) {
		return
	}
	saved, err := store.SavePolicy(r.Context(), s.DB, p.ID, edit.BaseVersion, edit.Policy)
	reply(w, http.StatusOK, saved, err)
}

type transactionRequest struct {
	ID string `json:"id"`
	policy.Spend
}

var currencyCode = regexp.MustCompile(`^[A-Z]{3}$`)

func (s *Server) postTransaction(w http.ResponseWriter, r *http.Request, _ store.Person) {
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
		} else if err == nil {
			telemetry.Decision(r.Context(), "card", string(t.Decision.Outcome))
		}
		reply(w, status, t, err)
	}
}

func (s *Server) listTransactions(w http.ResponseWriter, r *http.Request, _ store.Person) {
	ts, err := store.RecentTransactions(r.Context(), s.DB, 20)
	reply(w, http.StatusOK, ts, err)
}

func (s *Server) listLedger(w http.ResponseWriter, r *http.Request, _ store.Person) {
	es, err := store.RecentLedger(r.Context(), s.DB, 50)
	reply(w, http.StatusOK, es, err)
}

func (s *Server) listAudit(w http.ResponseWriter, r *http.Request, _ store.Person) {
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
		slog.Error("request failed", "error", errorCategory(err))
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
