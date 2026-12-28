package middleware

import (
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/guilhermebr/gox/pkg/errors"
	"github.com/guilhermebr/gox/pkg/httpx"
	"github.com/guilhermebr/gox/pkg/log"
	"github.com/guilhermebr/gox/pkg/ratelimit"
)

// RateLimitOption configures RateLimit.
type RateLimitOption func(*rateLimit)

type rateLimit struct {
	now func() time.Time
}

// WithClock replaces time.Now, for tests.
func WithClock(now func() time.Time) RateLimitOption {
	return func(l *rateLimit) { l.now = now }
}

// RateLimit allows limit requests per window for each key (a token bucket:
// a burst of limit, refilled evenly), and answers the rest with a 429
// envelope and a Retry-After header. State is in memory, per process: with
// N replicas the effective limit is up to N times higher, which is the right
// trade for protecting a login or a signup form without another datastore.
// A limit below 1 or a window of zero or less is no limit: every request
// passes.
//
// The buckets are a ratelimit.Limiter; use pkg/ratelimit directly for a
// burst that differs from the limit or for anything that is not an HTTP
// request.
func RateLimit(limit int, window time.Duration, key func(*http.Request) string, opts ...RateLimitOption) Middleware {
	cfg := rateLimit{now: time.Now}
	for _, opt := range opts {
		opt(&cfg)
	}
	if limit < 1 || window <= 0 {
		return func(next http.Handler) http.Handler { return next }
	}
	// The rate is written as it always was, not with ratelimit.Per, so the
	// arithmetic and with it every answer stays the same.
	limiter, err := ratelimit.New(float64(limit)/window.Seconds(), limit, ratelimit.WithClock(cfg.now))
	if err != nil {
		// Unreachable: the burst is at least 1 and the rate is a positive
		// finite number.
		panic("gox: middleware.RateLimit: " + err.Error())
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if ok, wait := limiter.Allow(key(r)); !ok {
				w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
				status, env := errors.ToEnvelope(errors.ResourceExhausted("too many requests; try again shortly"), log.RequestID(r.Context()))
				httpx.WriteError(w, r, status, env)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
