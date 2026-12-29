package health_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/guilhermebr/gox/pkg/health"
)

func ok(context.Context) error   { return nil }
func fail(context.Context) error { return errors.New("connection refused") }

func TestLivenessAggregatesChecks(t *testing.T) {
	r := health.NewRegistry()
	r.AddLiveness("db", ok)
	r.AddLiveness("cache", fail)

	rep := r.Healthy(context.Background())
	if rep.Status != health.StatusFail {
		t.Fatalf("Status = %q, want fail", rep.Status)
	}
	if rep.Checks["db"].Status != health.StatusOK {
		t.Fatalf("db = %+v", rep.Checks["db"])
	}
	if c := rep.Checks["cache"]; c.Status != health.StatusFail || c.Error != "connection refused" {
		t.Fatalf("cache = %+v", c)
	}
}

func TestEmptyRegistryIsHealthyAndReadyOnceMarked(t *testing.T) {
	r := health.NewRegistry()
	if rep := r.Healthy(context.Background()); rep.Status != health.StatusOK {
		t.Fatalf("Healthy = %+v", rep)
	}
	if rep := r.Ready(context.Background()); rep.Status != health.StatusFail {
		t.Fatalf("Ready before SetReady = %+v; readiness must be gated until the app has started", rep)
	}
	r.SetReady(true)
	if rep := r.Ready(context.Background()); rep.Status != health.StatusOK {
		t.Fatalf("Ready after SetReady = %+v", rep)
	}
	r.SetReady(false)
	if rep := r.Ready(context.Background()); rep.Status != health.StatusFail || rep.Checks["app"].Error != "not ready" {
		t.Fatalf("Ready after SetReady(false) = %+v", rep)
	}
}

func TestReadinessRunsChecksOnlyWhenGateIsOpen(t *testing.T) {
	r := health.NewRegistry()
	calls := 0
	r.AddReadiness("db", func(context.Context) error { calls++; return nil })

	r.Ready(context.Background())
	if calls != 0 {
		t.Fatal("readiness checks ran while the app was not ready")
	}
	r.SetReady(true)
	if rep := r.Ready(context.Background()); rep.Status != health.StatusOK || calls != 1 {
		t.Fatalf("Ready = %+v, calls = %d", rep, calls)
	}
}

func TestHandlersReturnJSONAndStatusCodes(t *testing.T) {
	r := health.NewRegistry()
	r.AddLiveness("db", ok)
	r.AddReadiness("db", fail)
	r.SetReady(true)

	t.Run("healthz 200", func(t *testing.T) {
		rec := httptest.NewRecorder()
		r.LivenessHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("code = %d body = %s", rec.Code, rec.Body)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
			t.Fatalf("content-type = %q", ct)
		}
		var rep health.Report
		if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
			t.Fatalf("body is not JSON: %v", err)
		}
		if rep.Status != health.StatusOK {
			t.Fatalf("report = %+v", rep)
		}
	})
	t.Run("readyz 503", func(t *testing.T) {
		rec := httptest.NewRecorder()
		r.ReadinessHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("code = %d body = %s", rec.Code, rec.Body)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("Cache-Control = %q", cc)
		}
	})
}

func TestChecksAreBoundedByTimeout(t *testing.T) {
	r := health.NewRegistry(health.WithTimeout(20 * time.Millisecond))
	r.AddLiveness("slow", func(ctx context.Context) error {
		select {
		case <-time.After(time.Second):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	started := time.Now()
	rep := r.Healthy(context.Background())
	if time.Since(started) > 500*time.Millisecond {
		t.Fatal("check was not bounded by the timeout")
	}
	if rep.Checks["slow"].Status != health.StatusFail {
		t.Fatalf("slow = %+v", rep.Checks["slow"])
	}
}

func TestDuplicateCheckNamePanics(t *testing.T) {
	r := health.NewRegistry()
	r.AddLiveness("db", ok)
	defer func() {
		if recover() == nil {
			t.Fatal("registering the same liveness name twice should panic")
		}
	}()
	r.AddLiveness("db", ok)
}

// secret stands for what a real dependency puts in its error: a host, a
// user, a database name.
const secret = "dial tcp 10.0.0.7:5432: user=billing database=billing_prod"

func leaky(context.Context) error { return errors.New(secret) }

func serve(h http.Handler) *httptest.ResponseRecorder {
	return serveContext(context.Background(), h)
}

func serveContext(ctx context.Context, h http.Handler) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx))
	return rec
}

func TestSummaryDropsErrorTextAndKeepsEveryStatus(t *testing.T) {
	r := health.NewRegistry()
	r.AddLiveness("db", ok)
	r.AddLiveness("cache", leaky)

	full := r.Healthy(context.Background())
	sum := full.Summary()
	if sum.Status != health.StatusFail {
		t.Fatalf("Status = %q, want fail", sum.Status)
	}
	if got := sum.Checks["db"]; got != (health.CheckResult{Status: health.StatusOK}) {
		t.Fatalf("db = %+v", got)
	}
	if got := sum.Checks["cache"]; got != (health.CheckResult{Status: health.StatusFail}) {
		t.Fatalf("cache = %+v; a summary carries the status and nothing else", got)
	}
	if full.Checks["cache"].Error != secret {
		t.Fatalf("Summary changed the report it was called on: %+v", full.Checks["cache"])
	}
	if empty := (health.Report{Status: health.StatusOK}).Summary(); empty.Checks != nil {
		t.Fatalf("summary of a report without checks = %+v", empty)
	}
}

func TestSummaryHandlersNeverCarryCheckErrors(t *testing.T) {
	r := health.NewRegistry()
	r.AddLiveness("db", leaky)
	r.AddReadiness("db", leaky)
	r.SetReady(true)

	for name, h := range map[string]http.Handler{
		"liveness":  r.LivenessSummaryHandler(),
		"readiness": r.ReadinessSummaryHandler(),
	} {
		t.Run(name, func(t *testing.T) {
			rec := serve(h)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("code = %d body = %s", rec.Code, rec.Body)
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
				t.Fatalf("content-type = %q", ct)
			}
			if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
				t.Fatalf("Cache-Control = %q", cc)
			}
			if got, want := strings.TrimSpace(rec.Body.String()), `{"status":"fail","checks":{"db":{"status":"fail"}}}`; got != want {
				t.Fatalf("body = %s, want %s", got, want)
			}
		})
	}

	// The full handlers are unchanged: they are what an operator reads.
	for name, h := range map[string]http.Handler{
		"liveness":  r.LivenessHandler(),
		"readiness": r.ReadinessHandler(),
	} {
		t.Run("full "+name, func(t *testing.T) {
			rec := serve(h)
			if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), secret) {
				t.Fatalf("code = %d body = %s; want 503 with the error text", rec.Code, rec.Body)
			}
		})
	}
}

func TestSummaryHandlersAnswer200WhenEveryCheckPasses(t *testing.T) {
	r := health.NewRegistry()
	r.AddLiveness("db", ok)
	r.AddReadiness("db", ok)
	r.SetReady(true)

	for name, h := range map[string]http.Handler{
		"liveness":  r.LivenessSummaryHandler(),
		"readiness": r.ReadinessSummaryHandler(),
	} {
		t.Run(name, func(t *testing.T) {
			rec := serve(h)
			if rec.Code != http.StatusOK {
				t.Fatalf("code = %d body = %s", rec.Code, rec.Body)
			}
			if got, want := strings.TrimSpace(rec.Body.String()), `{"status":"ok","checks":{"db":{"status":"ok"}}}`; got != want {
				t.Fatalf("body = %s, want %s", got, want)
			}
		})
	}
}

func TestReadinessSummaryWhileTheGateIsClosed(t *testing.T) {
	r := health.NewRegistry()
	calls := 0
	r.AddReadiness("db", func(context.Context) error { calls++; return nil })

	rec := serve(r.ReadinessSummaryHandler())
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code = %d body = %s", rec.Code, rec.Body)
	}
	if got, want := strings.TrimSpace(rec.Body.String()), `{"status":"fail","checks":{"app":{"status":"fail"}}}`; got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
	if calls != 0 {
		t.Fatal("readiness checks ran while the app was not ready")
	}
}

func TestSummaryHandlerReportsATimedOutCheckWithoutItsError(t *testing.T) {
	r := health.NewRegistry(health.WithTimeout(20 * time.Millisecond))
	r.AddReadiness("slow", func(ctx context.Context) error {
		select {
		case <-time.After(time.Second):
			return nil
		case <-ctx.Done():
			return fmt.Errorf("%s: %w", secret, ctx.Err())
		}
	})
	r.SetReady(true)

	started := time.Now()
	rec := serve(r.ReadinessSummaryHandler())
	if time.Since(started) > 500*time.Millisecond {
		t.Fatal("check was not bounded by the timeout")
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code = %d body = %s", rec.Code, rec.Body)
	}
	if got, want := strings.TrimSpace(rec.Body.String()), `{"status":"fail","checks":{"slow":{"status":"fail"}}}`; got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
}

func TestSummaryHandlerReportsACancelledRequestWithoutItsError(t *testing.T) {
	r := health.NewRegistry()
	r.AddReadiness("db", func(ctx context.Context) error {
		<-ctx.Done()
		return fmt.Errorf("%s: %w", secret, ctx.Err())
	})
	r.SetReady(true)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec := serveContext(ctx, r.ReadinessSummaryHandler())
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code = %d body = %s", rec.Code, rec.Body)
	}
	if got, want := strings.TrimSpace(rec.Body.String()), `{"status":"fail","checks":{"db":{"status":"fail"}}}`; got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
}
