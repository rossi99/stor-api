package api

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"rossi99/stor/internal/store"
)

// limiter allows burst requests at once per key, then one more every interval.
// It counts in Postgres, so limits hold across processes and restarts.
type limiter struct {
	q     *store.Queries
	name  string
	burst int
	every time.Duration
}

func (l *limiter) allow(ctx context.Context, key string) (bool, error) {
	n, err := l.q.TakeAttempt(ctx, store.TakeAttemptParams{
		Key: l.name + ":" + key, EverySecs: l.every.Seconds(), BurstSecs: float64(l.burst) * l.every.Seconds(),
	})
	return n == 1, err
}

// limited caps password-checking endpoints per client address, which also bounds the PBKDF2 work
// one client can cause. Keying by address rather than email means nobody can lock someone else out.
func (s *Server) limited(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ok, err := s.attempts.allow(r.Context(), s.clientAddress(r))
		if err != nil {
			internal(w, r, err)
			return
		}
		if !ok {
			fail(w, http.StatusTooManyRequests, "too many attempts, try again shortly")
			return
		}
		next(w, r)
	}
}

// clientAddress is the caller's address, read from clientIPHeader when a trusted proxy sets it.
// IPv6 callers are grouped by /64, the block one connection is normally given.
func (s *Server) clientAddress(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if s.clientIPHeader != "" {
		if forwarded := strings.TrimSpace(r.Header.Get(s.clientIPHeader)); forwarded != "" {
			host = forwarded
		}
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return "unknown"
	}
	addr = addr.Unmap().WithZone("")
	if addr.Is6() {
		if block, err := addr.Prefix(64); err == nil {
			return block.String()
		}
	}
	return addr.String()
}
