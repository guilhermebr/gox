package pgpool

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

// hangingServer accepts in the backlog and never answers.
func hangingServer(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l.Addr().String()
}

// refusedAddr returns a local address nothing listens on.
func refusedAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}

func assertClosed(t *testing.T, o *opened) {
	t.Helper()
	if o.pool == nil {
		t.Fatal("no pool was built")
	}
	// Closed, not merely unreachable: a pool left open would dial again.
	if err := o.pool.Ping(context.Background()); err == nil || !strings.Contains(err.Error(), "closed pool") {
		t.Errorf("Ping after a failed Open = %v, want a closed pool", err)
	}
}

func TestAFailedPingClosesThePool(t *testing.T) {
	cfg, err := ParseConfig("postgres://u:p@" + refusedAddr(t) + "/db?pool_min_conns=2")
	if err != nil {
		t.Fatal(err)
	}
	o := open(t.Context(), cfg, nil)
	var op *net.OpError
	if !errors.As(o.err, &op) || !strings.Contains(o.err.Error(), "postgres: ping") {
		t.Fatalf("err = %v, want the dial error of the ping", o.err)
	}
	assertClosed(t, &o)
}

// The pool dials its idle connections in the background, and closing it
// waits for them. A canceled Open must not wait out the connect timeout.
func TestACanceledPingClosesThePoolWithoutWaitingForPendingDials(t *testing.T) {
	cfg, err := ParseConfig("postgres://u:p@" + hangingServer(t) + "/db?sslmode=disable&connect_timeout=8&pool_min_conns=2")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(200*time.Millisecond, cancel)
	began := time.Now()
	o := open(ctx, cfg, nil)
	if !errors.Is(o.err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", o.err)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("Open returned after %v", took)
	}
	assertClosed(t, &o)
}

func TestThePingTimeoutBoundsOpen(t *testing.T) {
	cfg, err := ParseConfig("postgres://u:p@" + hangingServer(t) + "/db?sslmode=disable&connect_timeout=8")
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	o := open(t.Context(), cfg, []Option{WithPingTimeout(200 * time.Millisecond)})
	if !errors.Is(o.err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", o.err)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("Open returned after %v", took)
	}
	assertClosed(t, &o)
}
