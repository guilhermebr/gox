// Package ratelimit limits how often something happens per key, in memory,
// with a token bucket: each key may spend a burst at once and gets tokens
// back at a steady rate. It imports only the standard library and starts no
// goroutine, so it works in any program: per client address in a network
// server, per account in a worker, per recipient in a sender.
//
//	limiter, err := ratelimit.New(ratelimit.Per(30, time.Minute), 10)
//	...
//	if ok, wait := limiter.Allow(clientIP); !ok {
//		// refuse, and say to come back in wait
//	}
//
// State is per process: with N replicas a key gets up to N times the rate.
package ratelimit

import (
	"fmt"
	"math"
	"sync"
	"time"
)

// Option configures a Limiter.
type Option func(*Limiter)

// WithClock replaces time.Now as the limiter's time source, for tests.
func WithClock(now func() time.Time) Option {
	return func(l *Limiter) { l.now = now }
}

// Per is the rate of n events every d, in the tokens per second New takes:
// Per(30, time.Minute) is 0.5. A d of zero or less is 0, which New reads as
// no limit.
func Per(n int, d time.Duration) float64 {
	if d <= 0 {
		return 0
	}
	return float64(n) / d.Seconds()
}

// Limiter is a set of token buckets, one per key. It is safe for concurrent
// use.
//
// A key's bucket is dropped once it is full again, since a full bucket is
// what a new key starts with. Each call to Allow drops up to two, so memory
// follows the keys seen lately and no call pays for a pass over all of them.
type Limiter struct {
	rate  float64 // tokens per second; zero or less: no limit
	burst float64
	now   func() time.Time

	mu      sync.Mutex
	buckets map[string]*bucket
	idle    bucket // ring sentinel: idle.next is the bucket seen longest ago
}

type bucket struct {
	key        string
	tokens     float64
	seen       time.Time
	prev, next *bucket
}

// New returns a Limiter that lets each key spend burst tokens at once and
// gives them back at rate tokens per second (see Per). A rate of zero or
// less means no limit: Allow always says yes and keeps no state. A burst
// below 1 is an error, with or without a limit, and so is a rate that is
// NaN or +Inf.
func New(rate float64, burst int, opts ...Option) (*Limiter, error) {
	if math.IsNaN(rate) || math.IsInf(rate, 1) {
		return nil, fmt.Errorf("ratelimit: rate is %v; pass tokens per second or 0 for no limit", rate)
	}
	if burst < 1 {
		return nil, fmt.Errorf("ratelimit: burst is %d; it must be at least 1", burst)
	}
	l := &Limiter{rate: rate, burst: float64(burst), now: time.Now, buckets: map[string]*bucket{}}
	l.idle.prev, l.idle.next = &l.idle, &l.idle
	for _, opt := range opts {
		opt(l)
	}
	return l, nil
}

// Allow spends one token of key's bucket and reports true, or spends nothing
// and reports false with how long until a token is back. A key seen for the
// first time has a full bucket. A refusal always comes with a wait above
// zero, good for a Retry-After header or a backoff. The wait is rounded
// down to the nanosecond; a call that finds the token less than a nanosecond
// away passes without spending it. A wait longer than a time.Duration can
// hold, which takes a rate below one token in 292 years, is reported as the
// longest Duration.
//
// A clock that goes backwards gives no tokens and takes none; time counts
// again from where it landed.
func (l *Limiter) Allow(key string) (ok bool, retryAfter time.Duration) {
	if l.rate <= 0 {
		return true, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b, found := l.buckets[key]
	if found {
		b.prev.next, b.next.prev = b.next, b.prev
		b.tokens = l.refilled(b, now)
	} else {
		b = &bucket{key: key, tokens: l.burst}
		l.buckets[key] = b
	}
	b.seen = now
	last := l.idle.prev // the most recently seen goes last
	b.prev, b.next = last, &l.idle
	last.next, l.idle.prev = b, b
	l.dropFull(now, b)
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	nanos := (1 - b.tokens) / l.rate * float64(time.Second)
	if nanos >= math.MaxInt64 {
		// A rate so low that the next token is further away than a Duration
		// can say, about 292 years. Converting it would overflow, and the
		// result of that is not defined: the longest wait there is says
		// "not in your lifetime" well enough.
		return false, math.MaxInt64
	}
	wait := time.Duration(nanos)
	if wait <= 0 {
		// Less than a nanosecond short of a token. A refusal with nothing
		// to wait for would be no answer, so the call passes; the bucket
		// keeps its fraction and the next call, later by any measurable
		// time, finds the token and spends it.
		return true, 0
	}
	return false, wait
}

// Len reports how many keys have a bucket in memory: the keys seen since
// their bucket was last full, plus those Allow has not dropped yet.
func (l *Limiter) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.buckets)
}

// refilled is what b holds at now.
func (l *Limiter) refilled(b *bucket, now time.Time) float64 {
	elapsed := now.Sub(b.seen)
	if elapsed <= 0 {
		return b.tokens
	}
	return math.Min(l.burst, b.tokens+elapsed.Seconds()*l.rate)
}

// dropFull forgets up to two of the buckets seen longest ago, if they are
// full again; keep is the one the caller is using. Two per call is enough to
// shrink the set while new keys arrive one per call, and it bounds what a
// call costs: a pass over every key would stall all callers behind the lock
// for as long as it takes, which with a million keys is a long time. Doing
// it here instead of in a goroutine means a Limiter needs no Close.
func (l *Limiter) dropFull(now time.Time, keep *bucket) {
	for range 2 {
		b := l.idle.next
		if b == &l.idle || b == keep || l.refilled(b, now) < l.burst {
			return
		}
		b.prev.next, b.next.prev = b.next, b.prev
		delete(l.buckets, b.key)
	}
}
