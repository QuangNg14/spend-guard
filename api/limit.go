package api

import (
	"math"
	"net/http"
	"sync"

	"golang.org/x/time/rate"
)

// limiter caps how fast each signed-in caller may send requests, so a looping agent cannot crowd out everyone else.
// It counts within one process: two servers together allow twice the rate. It holds one small entry per caller that
// exists in the database, so an unknown token cannot make it grow.
type limiter struct {
	perSecond float64 // zero means no limit
	mu        sync.Mutex
	callers   map[string]*rate.Limiter
}

// allow reports whether the caller may go on. Up to two seconds' worth of requests may arrive at once.
func (l *limiter) allow(w http.ResponseWriter, caller string) bool {
	if l.perSecond == 0 {
		return true
	}
	l.mu.Lock()
	c, ok := l.callers[caller]
	if !ok {
		c = rate.NewLimiter(rate.Limit(l.perSecond), int(math.Ceil(2*l.perSecond)))
		l.callers[caller] = c
	}
	l.mu.Unlock()
	if !c.Allow() {
		w.Header().Set("Retry-After", "1")
		return false
	}
	return true
}
