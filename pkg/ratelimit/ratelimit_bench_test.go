package ratelimit_test

import (
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/guilhermebr/gox/pkg/ratelimit"
)

// The benchmarks use the wall clock, as a service does. Rates are high
// enough that a key is never refused unless the benchmark is about refusals.

func benchLimiter(b *testing.B, rate float64, burst int) *ratelimit.Limiter {
	b.Helper()
	l, err := ratelimit.New(rate, burst)
	if err != nil {
		b.Fatal(err)
	}
	return l
}

func benchKeys(n int) []string {
	keys := make([]string, n)
	for i := range keys {
		keys[i] = "203.0.113." + strconv.Itoa(i)
	}
	return keys
}

// BenchmarkAllow is one goroutine calling Allow: on one key, and going round
// 100,000 keys that all stay in memory.
func BenchmarkAllow(b *testing.B) {
	b.Run("keys=1", func(b *testing.B) {
		l := benchLimiter(b, 1e9, 1_000_000)
		b.ReportAllocs()
		for b.Loop() {
			l.Allow("203.0.113.7")
		}
	})
	b.Run("keys=100000", func(b *testing.B) {
		l := benchLimiter(b, 1, 1_000_000) // a bucket takes days to fill: none is dropped
		keys := benchKeys(100_000)
		for _, k := range keys {
			l.Allow(k)
		}
		b.ReportAllocs()
		i := 0
		for b.Loop() {
			l.Allow(keys[i%len(keys)])
			i++
		}
	})
}

// BenchmarkAllowParallel is GOMAXPROCS goroutines calling Allow at once, all
// on one key or spread over 100,000: what the single lock costs.
func BenchmarkAllowParallel(b *testing.B) {
	for _, n := range []int{1, 100_000} {
		b.Run("keys="+strconv.Itoa(n), func(b *testing.B) {
			l := benchLimiter(b, 1, 1_000_000_000)
			keys := benchKeys(n)
			for _, k := range keys {
				l.Allow(k)
			}
			var next atomic.Uint64
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				i := int(next.Add(1)) * 7919
				for pb.Next() {
					l.Allow(keys[i%len(keys)])
					i++
				}
			})
		})
	}
}

// BenchmarkAllowLimited is a key that is always refused: the path a client
// that ignores the limit keeps hitting.
func BenchmarkAllowLimited(b *testing.B) {
	l := benchLimiter(b, ratelimit.Per(1, time.Hour), 1)
	l.Allow("203.0.113.7")
	b.ReportAllocs()
	for b.Loop() {
		if ok, _ := l.Allow("203.0.113.7"); ok {
			b.Fatal("the key must stay limited")
		}
	}
}

// BenchmarkAllowNewKeys is a key never seen before on every call, with a
// fill time of 10ms: buckets are created, go idle and are dropped all the
// time, so this is the cost of a call including its share of the clean-up.
// live-keys is how many buckets are in memory when the run ends.
func BenchmarkAllowNewKeys(b *testing.B) {
	l := benchLimiter(b, 100, 1)
	var buf []byte
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		buf = strconv.AppendInt(buf[:0], int64(i), 10)
		l.Allow(string(buf))
		i++
	}
	b.ReportMetric(float64(l.Len()), "live-keys")
}

// BenchmarkAllowIdleKeys is Allow on one busy key while a million keys that
// went idle together are dropped, two per call.
func BenchmarkAllowIdleKeys(b *testing.B) {
	keys := benchKeys(1_000_000)
	now := time.Unix(1_800_000_000, 0)
	l, err := ratelimit.New(1, 1_000_000_000, ratelimit.WithClock(func() time.Time { return now }))
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if l.Len() <= 1 {
			b.StopTimer()
			for _, k := range keys {
				l.Allow(k)
			}
			now = now.Add(time.Second)
			b.StartTimer()
		}
		l.Allow("busy")
	}
}
