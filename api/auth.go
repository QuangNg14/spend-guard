package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/QuangNg14/spend-guard/store"
)

// signedIn wraps a UI handler that needs a person holding one of roles, or anyone who can sign in when roles is
// empty. It is the only place that decides who a request comes from, so replacing tokens with an identity
// provider's changes nothing else.
func (s *Server) signedIn(h func(http.ResponseWriter, *http.Request, store.Person), roles ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || token == "" {
			fail(w, http.StatusUnauthorized, "sign in first")
			return
		}
		p, err := store.PersonForToken(r.Context(), s.DB, token)
		if errors.Is(err, store.ErrNotFound) {
			fail(w, http.StatusUnauthorized, "unknown or expired token")
			return
		}
		if err != nil {
			reply(w, 0, nil, err)
			return
		}
		if !s.limits.allow(w, "person:"+p.ID) {
			fail(w, http.StatusTooManyRequests, "too many requests; slow down")
			return
		}
		if len(roles) > 0 && !p.Has(roles...) {
			fail(w, http.StatusForbidden, "this needs the role "+strings.Join(roles, " or "))
			return
		}
		h(w, r, p)
	}
}

// reviewers may see every expense; everyone else sees their own.
var reviewers = []string{store.RoleApprover, store.RoleFinance, store.RoleOperator, store.RoleAdmin}

func (s *Server) me(w http.ResponseWriter, r *http.Request, p store.Person) {
	reply(w, http.StatusOK, p, nil)
}
