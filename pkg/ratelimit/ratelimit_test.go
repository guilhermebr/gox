package ratelimit_test

import (
	"fmt"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/guilhermebr/gox/pkg/ratelimit"
)

// clock is a hand-moved time source.
type clock struct{ now time.Time }

func newClock() *clock { return &clock{now: time.Unix(1_800_000_000, 0)} }

func (c *clock) Now() time.Time          { return c.now }
func (c *clock) Advance(d time.Duration) { c.now = c.now.Add(d) }

func mustNew(t *testing.T, rate float64, burst int, opts ...ratelimit.Option) *ratelimit.Limiter {
	t.Helper()
	l, err := ratelimit.New(rate, burst, opts...)
	if err != nil {
		t.Fatalf("New(%v, %d) = %v", rate, burst, err)
	}
	return l
}

func allow(t *testing.T, l *ratelimit.Limiter, key string) {
	t.Helper()
	if ok, wait := l.Allow(key); !ok || wait != 0 {
		t.Fatalf("Allow(%q) = %v, %v; want true, 0", key, ok, wait)
	}
}

func deny(t *testing.T, l *ratelimit.Limiter, key string, want time.Duration) {
	t.Helper()
	ok, wait := l.Allow(key)
	if ok {
		t.Fatalf("Allow(%q) = true; want it limited", key)
	}
	if diff := wait - want; diff < -time.Microsecond || diff > time.Microsecond {
		t.Fatalf("Allow(%q) wait = %v; want %v", key, wait, want)
	}
}

func TestFirstCallForAKeyIsAllowed(t *testing.T) {
	l := mustNew(t, 1, 1, ratelimit.WithClock(newClock().Now))
	allow(t, l, "a")
}

func TestBurstIsSpentThenCallsWaitForTheNextToken(t *testing.T) {
	c := newClock()
	l := mustNew(t, 2, 3, ratelimit.WithClock(c.Now)) // one token every 500ms
	for range 3 {
		allow(t, l, "a")
	}
	deny(t, l, "a", 500*time.Millisecond)
	c.Advance(200 * time.Millisecond)
	deny(t, l, "a", 300*time.Millisecond)
}

func TestADeniedCallSpendsNothing(t *testing.T) {
	c := newClock()
	l := mustNew(t, 1, 1, ratelimit.WithClock(c.Now))
	allow(t, l, "a")
	for range 10 {
		deny(t, l, "a", time.Second)
	}
	c.Advance(time.Second)
	allow(t, l, "a")
}

func TestTokensReturnAtTheRate(t *testing.T) {
	c := newClock()
	l := mustNew(t, 2, 4, ratelimit.WithClock(c.Now))
	for range 4 {
		allow(t, l, "a")
	}
	c.Advance(time.Second) // two of the four are back
	allow(t, l, "a")
	allow(t, l, "a")
	deny(t, l, "a", 500*time.Millisecond)
}

func TestAnIdleKeyNeverHoldsMoreThanTheBurst(t *testing.T) {
	c := newClock()
	l := mustNew(t, 2, 4, ratelimit.WithClock(c.Now))
	for range 4 {
		allow(t, l, "a")
	}
	c.Advance(time.Hour)
	for range 4 {
		allow(t, l, "a")
	}
	deny(t, l, "a", 500*time.Millisecond)
}

func TestAWaitTooShortToMeasureIsNotARefusal(t *testing.T) {
	c := newClock()
	l := mustNew(t, 3, 1, ratelimit.WithClock(c.Now))
	allow(t, l, "a")
	c.Advance(333_333_333 * time.Nanosecond) // a third of a nanosecond short of a token
	allow(t, l, "a")
	c.Advance(time.Nanosecond) // the token is there now, and this call spends it
	allow(t, l, "a")
	deny(t, l, "a", time.Second/3)
}

func TestAWaitTooLongForADurationIsStillARefusal(t *testing.T) {
	const longest = time.Duration(math.MaxInt64)
	for _, tc := range []struct {
		name string
		rate float64
	}{
		{"one token in three centuries", 1e-10},
		{"one token in thirty thousand years", 1e-12},
		{"one token in the longest duration", ratelimit.Per(1, longest)},
		{"the smallest rate there is", math.SmallestNonzeroFloat64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newClock()
			l := mustNew(t, tc.rate, 1, ratelimit.WithClock(c.Now))
			allow(t, l, "a")
			deny(t, l, "a", longest)
			deny(t, l, "a", longest)
			c.Advance(time.Hour) // a sliver of a token, and still centuries to go
			if ok, wait := l.Allow("a"); ok || wait <= 0 {
				t.Fatalf("an hour later Allow = %v, %v; want it limited with a wait above zero", ok, wait)
			}
		})
	}
}

func TestRateAndBurstAreIndependent(t *testing.T) {
	for _, tc := range []struct {
		rate  float64
		burst int
		wait  time.Duration
	}{
		{rate: 0.5, burst: 1, wait: 2 * time.Second},
		{rate: 0.5, burst: 10, wait: 2 * time.Second},
		{rate: 100, burst: 1, wait: 10 * time.Millisecond},
		{rate: 100, burst: 50, wait: 10 * time.Millisecond},
		{rate: ratelimit.Per(3, time.Minute), burst: 3, wait: 20 * time.Second},
	} {
		t.Run(fmt.Sprintf("rate=%v/burst=%d", tc.rate, tc.burst), func(t *testing.T) {
			l := mustNew(t, tc.rate, tc.burst, ratelimit.WithClock(newClock().Now))
			for range tc.burst {
				allow(t, l, "a")
			}
			deny(t, l, "a", tc.wait)
		})
	}
}

func TestPerIsEventsPerSecond(t *testing.T) {
	if got := ratelimit.Per(30, time.Minute); got != 0.5 {
		t.Fatalf("Per(30, time.Minute) = %v; want 0.5", got)
	}
	if got := ratelimit.Per(10, 0); got != 0 {
		t.Fatalf("Per(10, 0) = %v; want 0 (no limit)", got)
	}
	if got := ratelimit.Per(10, -time.Second); got != 0 {
		t.Fatalf("Per(10, -1s) = %v; want 0 (no limit)", got)
	}
}

func TestEachKeyHasItsOwnBucket(t *testing.T) {
	c := newClock()
	l := mustNew(t, 1, 2, ratelimit.WithClock(c.Now))
	allow(t, l, "a")
	allow(t, l, "a")
	deny(t, l, "a", time.Second)
	allow(t, l, "b")
	allow(t, l, "")
	allow(t, l, "b")
	deny(t, l, "b", time.Second)
}

func TestFullBucketsAreForgottenAFewPerCall(t *testing.T) {
	c := newClock()
	l := mustNew(t, 1, 2, ratelimit.WithClock(c.Now)) // a bucket is full again after 2s
	for i := range 100 {
		allow(t, l, fmt.Sprintf("key-%d", i))
	}
	if got := l.Len(); got != 100 {
		t.Fatalf("Len() = %d; want 100", got)
	}
	c.Advance(500 * time.Millisecond)
	allow(t, l, "busy")
	allow(t, l, "busy")
	if got := l.Len(); got != 101 {
		t.Fatalf("Len() = %d; no bucket is full yet, want 101", got)
	}
	c.Advance(1500 * time.Millisecond) // the hundred are full, "busy" is not
	allow(t, l, "busy")
	if got := l.Len(); got != 99 {
		t.Fatalf("Len() after one call = %d; want 99: a call drops two, not all", got)
	}
	for range 60 {
		l.Allow("busy")
	}
	if got := l.Len(); got != 1 {
		t.Fatalf("Len() once the idle keys were dropped = %d; want 1", got)
	}
	deny(t, l, "busy", 500*time.Millisecond)
	// Forgetting a key changes nothing for it: it starts from a full bucket.
	allow(t, l, "key-0")
	allow(t, l, "key-0")
	deny(t, l, "key-0", time.Second)
}

func TestNewKeysDoNotPileUp(t *testing.T) {
	c := newClock()
	l := mustNew(t, 10, 1, ratelimit.WithClock(c.Now)) // a bucket is full again after 100ms
	for i := range 100_000 {
		c.Advance(time.Millisecond)
		allow(t, l, fmt.Sprintf("key-%d", i))
	}
	if got := l.Len(); got > 101 {
		t.Fatalf("Len() = %d with 100 keys seen in the last fill time", got)
	}
}

func TestAKeyThatIsStillRefillingIsKept(t *testing.T) {
	c := newClock()
	l := mustNew(t, 1, 3, ratelimit.WithClock(c.Now)) // a bucket is full again after 3s
	for range 3 {
		allow(t, l, "a")
	}
	c.Advance(2900 * time.Millisecond)
	allow(t, l, "a")
	allow(t, l, "a") // 0.9 left
	c.Advance(600 * time.Millisecond)
	for i := range 10 {
		allow(t, l, fmt.Sprintf("other-%d", i))
	}
	allow(t, l, "a") // 1.5 before, 0.5 after
	deny(t, l, "a", 500*time.Millisecond)
}

func TestTheOnlyKeyIsNotDroppedWhileInUse(t *testing.T) {
	c := newClock()
	l := mustNew(t, 1, 1, ratelimit.WithClock(c.Now))
	allow(t, l, "a")
	c.Advance(time.Hour)
	allow(t, l, "a")
	deny(t, l, "a", time.Second)
	if got := l.Len(); got != 1 {
		t.Fatalf("Len() = %d; want 1", got)
	}
}

func TestAClockThatGoesBackGivesNoTokensAndTakesNone(t *testing.T) {
	c := newClock()
	l := mustNew(t, 1, 2, ratelimit.WithClock(c.Now))
	allow(t, l, "a")
	allow(t, l, "a")
	c.Advance(-time.Hour)
	deny(t, l, "a", time.Second)
	if got := l.Len(); got != 1 {
		t.Fatalf("Len() = %d; the bucket must survive the jump", got)
	}
	// Time counts again from where the clock landed.
	c.Advance(time.Second)
	allow(t, l, "a")
	deny(t, l, "a", time.Second)
	// A full bucket stays at the burst.
	c.Advance(time.Hour)
	allow(t, l, "b")
	c.Advance(-time.Minute)
	allow(t, l, "b")
	deny(t, l, "b", time.Second)
}

func TestZeroOrNegativeRateDisablesTheLimit(t *testing.T) {
	for _, rate := range []float64{0, -1, math.Inf(-1)} {
		l := mustNew(t, rate, 1, ratelimit.WithClock(func() time.Time {
			t.Fatal("a disabled limiter must not read the clock")
			return time.Time{}
		}))
		for range 1000 {
			allow(t, l, "a")
		}
		if got := l.Len(); got != 0 {
			t.Fatalf("rate %v: Len() = %d; a disabled limiter keeps no state", rate, got)
		}
	}
}

func TestNewRejectsWhatCannotBeALimit(t *testing.T) {
	for _, tc := range []struct {
		name  string
		rate  float64
		burst int
		want  string
	}{
		{"burst zero", 1, 0, "ratelimit: burst is 0; it must be at least 1"},
		{"burst negative", 1, -3, "ratelimit: burst is -3; it must be at least 1"},
		{"burst zero with the limit off", 0, 0, "ratelimit: burst is 0; it must be at least 1"},
		{"rate NaN", math.NaN(), 1, "ratelimit: rate is NaN; pass tokens per second or 0 for no limit"},
		{"rate +Inf", math.Inf(1), 1, "ratelimit: rate is +Inf; pass tokens per second or 0 for no limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, err := ratelimit.New(tc.rate, tc.burst)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("New(%v, %d) error = %v; want %q", tc.rate, tc.burst, err, tc.want)
			}
			if l != nil {
				t.Fatal("New returned a limiter with an error")
			}
		})
	}
}

func TestConcurrentCallsNeverAllowMoreThanTheBudget(t *testing.T) {
	const (
		burst      = 50
		goroutines = 16
		calls      = 200
	)
	c := newClock() // frozen: no token comes back
	l := mustNew(t, 1, burst, ratelimit.WithClock(c.Now))
	var shared, own atomic.Int64
	var wg sync.WaitGroup
	for g := range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			mine := fmt.Sprintf("own-%d", g)
			for range calls {
				if ok, _ := l.Allow("shared"); ok {
					shared.Add(1)
				}
				if ok, _ := l.Allow(mine); ok {
					own.Add(1)
				}
				_ = l.Len()
			}
		}()
	}
	wg.Wait()
	if got := shared.Load(); got != burst {
		t.Fatalf("shared key allowed %d calls; want exactly %d", got, burst)
	}
	if got := own.Load(); got != goroutines*burst {
		t.Fatalf("per-goroutine keys allowed %d calls; want %d", got, goroutines*burst)
	}
}

func TestTheWallClockIsTheDefault(t *testing.T) {
	l := mustNew(t, 1000, 1)
	allow(t, l, "a")
	ok, wait := l.Allow("a")
	if ok {
		t.Skip("more than a millisecond passed between two calls")
	}
	if wait <= 0 || wait > time.Millisecond {
		t.Fatalf("wait = %v; want within a millisecond", wait)
	}
}
