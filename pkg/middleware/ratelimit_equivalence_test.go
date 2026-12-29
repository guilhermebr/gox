package middleware_test

import (
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/guilhermebr/gox/pkg/errors"
	"github.com/guilhermebr/gox/pkg/httpx"
	"github.com/guilhermebr/gox/pkg/log"
	"github.com/guilhermebr/gox/pkg/middleware"
)

// referenceRateLimit is RateLimit as it was before it moved to
// pkg/ratelimit, kept here word for word as the definition of its behavior:
// which requests pass, the Retry-After of the ones that do not, and the 429
// envelope. The tests below drive both with the same requests and clock.
func referenceRateLimit(limit int, window time.Duration, key func(*http.Request) string, now func() time.Time) middleware.Middleware {
	l := &referenceLimiter{limit: float64(limit), refill: float64(limit) / window.Seconds(), window: window, now: now, buckets: map[string]*referenceBucket{}}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if wait := l.take(key(r)); wait > 0 {
				w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
				status, env := errors.ToEnvelope(errors.ResourceExhausted("too many requests; try again shortly"), log.RequestID(r.Context()))
				httpx.WriteError(w, r, status, env)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

type referenceBucket struct {
	tokens float64
	seen   time.Time
}

type referenceLimiter struct {
	limit, refill float64
	window        time.Duration
	now           func() time.Time
	buckets       map[string]*referenceBucket
	swept         time.Time
}

func (l *referenceLimiter) take(key string) time.Duration {
	now := l.now()
	if now.Sub(l.swept) > l.window {
		for k, b := range l.buckets {
			if now.Sub(b.seen) > l.window {
				delete(l.buckets, k)
			}
		}
		l.swept = now
	}
	b, ok := l.buckets[key]
	if !ok {
		b = &referenceBucket{tokens: l.limit, seen: now}
		l.buckets[key] = b
	}
	b.tokens = math.Min(l.limit, b.tokens+now.Sub(b.seen).Seconds()*l.refill)
	b.seen = now
	if b.tokens >= 1 {
		b.tokens--
		return 0
	}
	return time.Duration((1 - b.tokens) / l.refill * float64(time.Second))
}

// answer is everything a client can see of one response.
type answer struct {
	status      int
	retryAfter  string
	contentType string
	body        string
}

func (a answer) String() string {
	return fmt.Sprintf("%d Retry-After=%q Content-Type=%q %s", a.status, a.retryAfter, a.contentType, a.body)
}

func serve(h http.Handler, key string) answer {
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/login", nil)
	r.Header.Set("X-Key", key)
	h.ServeHTTP(rec, r)
	return answer{rec.Code, rec.Header().Get("Retry-After"), rec.Header().Get("Content-Type"), rec.Body.String()}
}

// pair builds the reference and RateLimit over one clock.
func pair(limit int, window time.Duration, now func() time.Time) (reference, current http.Handler) {
	key := func(r *http.Request) string { return r.Header.Get("X-Key") }
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	return referenceRateLimit(limit, window, key, now)(next),
		middleware.RateLimit(limit, window, key, middleware.WithClock(now))(next)
}

func TestRateLimitAnswersAsItAlwaysDid(t *testing.T) {
	limits := []struct {
		limit  int
		window time.Duration
	}{
		{1, time.Second},
		{1, time.Minute},
		{2, 3 * time.Second},
		{3, time.Minute},
		{5, time.Second},
		{7, time.Minute},
		{10, time.Minute},
		{10, 10 * time.Minute},
		{60, time.Hour},
		{100, time.Minute},
		{50, time.Second},
		{3, 7 * time.Millisecond},
	}
	// How the clock moves between two requests: bursts at one instant,
	// steps around the refill of one token, and pauses longer than the
	// window, after which the old limiter forgot a key.
	steps := func(rng *rand.Rand, limit int, window time.Duration) time.Duration {
		token := window / time.Duration(limit)
		switch n := rng.IntN(100); {
		case n < 55:
			return 0
		case n < 65:
			return time.Duration(rng.Int64N(int64(token) + 1))
		case n < 75:
			return token
		case n < 85:
			return token + time.Duration(rng.Int64N(1000))*time.Microsecond
		case n < 95:
			return time.Duration(rng.Int64N(int64(3*token) + 1))
		case rng.IntN(limit) > 0: // long pauses are rarer the larger the burst, or it is never spent
			return 0
		case n < 98:
			return time.Duration(rng.Int64N(int64(window) + 1))
		default:
			return window + time.Duration(rng.Int64N(int64(2*window)))
		}
	}
	keys := []string{"a", "b", "c", "d", ""}
	for _, tc := range limits {
		for seed := range uint64(10) {
			t.Run(fmt.Sprintf("%d per %v/seed=%d", tc.limit, tc.window, seed), func(t *testing.T) {
				rng := rand.New(rand.NewPCG(seed, uint64(tc.limit)))
				now := time.Unix(1_800_000_000, 0)
				reference, current := pair(tc.limit, tc.window, func() time.Time { return now })
				var passed, refused int
				for i := range 3000 {
					now = now.Add(steps(rng, tc.limit, tc.window))
					key := keys[rng.IntN(len(keys))]
					if rng.IntN(4) > 0 {
						key = "a" // one key takes most of the traffic, so it is often limited
					}
					want, got := serve(reference, key), serve(current, key)
					if got != want {
						t.Fatalf("request %d, key %q:\n got %v\nwant %v", i+1, key, got, want)
					}
					if got.status == http.StatusTooManyRequests {
						refused++
					} else {
						passed++
					}
				}
				if passed == 0 || refused == 0 {
					t.Fatalf("%d passed and %d were refused: the sequence must exercise both", passed, refused)
				}
			})
		}
	}
}

func TestRateLimitRefusalIsA429EnvelopeWithRetryAfter(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	_, h := pair(2, time.Minute, func() time.Time { return now })
	serve(h, "a")
	serve(h, "a")
	got := serve(h, "a")
	want := answer{
		status:      http.StatusTooManyRequests,
		retryAfter:  "30",
		contentType: "application/json",
		body:        `{"code":"resource_exhausted","message":"too many requests; try again shortly"}` + "\n",
	}
	if got != want {
		t.Fatalf("\n got %v\nwant %v", got, want)
	}
	now = now.Add(29500 * time.Millisecond)
	if got := serve(h, "a"); got.status != http.StatusTooManyRequests || got.retryAfter != "1" {
		t.Fatalf("half a second before the token: %v; want 429 with Retry-After 1", got)
	}
}

// A limit below 1 or a window of zero or less never described a limit. The
// old arithmetic let every request through on amd64 (and depended on how the
// platform converts an out-of-range float elsewhere); that is now the rule.
func TestRateLimitWithoutALimitLetsEverythingThrough(t *testing.T) {
	for _, tc := range []struct {
		limit  int
		window time.Duration
	}{
		{0, time.Minute},
		{-1, time.Minute},
		{10, 0},
		{10, -time.Second},
		{0, 0},
	} {
		t.Run(fmt.Sprintf("%d per %v", tc.limit, tc.window), func(t *testing.T) {
			now := time.Unix(1_800_000_000, 0)
			_, h := pair(tc.limit, tc.window, func() time.Time { return now })
			for i := range 50 {
				if got := serve(h, "a"); got.status != http.StatusNoContent {
					t.Fatalf("request %d: %v; want 204", i+1, got)
				}
				now = now.Add(time.Duration(i) * time.Millisecond)
			}
		})
	}
}
