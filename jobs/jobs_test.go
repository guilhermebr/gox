package jobs_test

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/guilhermebr/gox"
	"github.com/guilhermebr/gox/jobs"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func setArgs(t *testing.T) {
	t.Helper()
	old := os.Args
	os.Args = []string{"svc"}
	t.Cleanup(func() { os.Args = old })
}

func noPool(*gox.App) *pgxpool.Pool { return nil }

func TestFromPanicsWithoutEnable(t *testing.T) {
	setArgs(t)
	a, _ := gox.New("shop", gox.WithoutAdminServer(), gox.WithLogger(quiet()))
	defer func() {
		if r := recover(); r != "gox: jobs.From called but jobs.Enable() was not passed to gox.New" {
			t.Fatalf("panic = %v", r)
		}
	}()
	jobs.From(a)
}

func TestConfigIsValidated(t *testing.T) {
	setArgs(t)
	t.Setenv("SHOP_JOBS_MAX_WORKERS", "0")
	_, err := gox.New("shop", gox.WithoutAdminServer(), gox.WithLogger(quiet()), jobs.Enable(noPool))
	if err == nil || !strings.Contains(err.Error(), "JOBS_MAX_WORKERS") {
		t.Fatalf("err = %v", err)
	}
}

func TestANilPoolNamesTheFix(t *testing.T) {
	setArgs(t)
	_, err := gox.New("shop", gox.WithoutAdminServer(), gox.WithLogger(quiet()), jobs.Enable(noPool))
	if err == nil || !strings.Contains(err.Error(), "pass postgres.From") {
		t.Fatalf("err = %v", err)
	}
}

// deadPool never connects, which is enough for tests that stay off the
// database.
func deadPool(t *testing.T) func(*gox.App) *pgxpool.Pool {
	t.Helper()
	p, err := pgxpool.New(t.Context(), "postgres://u:p@127.0.0.1:1/db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return func(*gox.App) *pgxpool.Pool { return p }
}

func TestScheduleChecksTheCronWhetherOrNotTheProcessWorksJobs(t *testing.T) {
	for _, work := range []string{"true", "false"} {
		t.Run("JOBS_WORK="+work, func(t *testing.T) {
			setArgs(t)
			t.Setenv("SHOP_JOBS_WORK", work)
			a, err := gox.New("shop", gox.WithoutAdminServer(), gox.WithLogger(quiet()), jobs.Enable(deadPool(t)))
			if err != nil {
				t.Fatal(err)
			}
			jobs.Register(a, &greetWorker{})
			for _, spec := range []string{"0 3 * * *", "CRON_TZ=America/New_York 0 0 * * *", "@every 5m"} {
				if err := jobs.Schedule(a, spec, greet{}); err != nil {
					t.Errorf("Schedule(%q) = %v", spec, err)
				}
			}
			if err := jobs.Schedule(a, "every tuesday", greet{}); err == nil || !strings.Contains(err.Error(), "every tuesday") {
				t.Errorf("err = %v", err)
			}
		})
	}
}

// A process that works no jobs enqueues no schedules either, and its log
// must say so.
func TestAProcessThatWorksNoJobsSaysItsSchedulesDoNotRunHere(t *testing.T) {
	for name, tc := range map[string]struct {
		work, want string
		register   bool
	}{
		"insert-only":           {work: "false", register: true, want: "level=INFO msg=\"JOBS_WORK=false: this process only inserts jobs\""},
		"no workers registered": {work: "true", want: "level=WARN msg=\"no job workers registered: this process only inserts jobs\""},
	} {
		t.Run(name, func(t *testing.T) {
			setArgs(t)
			t.Setenv("SHOP_JOBS_WORK", tc.work)
			t.Setenv("SHOP_JOBS_MIGRATE", "false") // nothing left that needs the database
			var out strings.Builder
			a, err := gox.New("shop", gox.WithoutAdminServer(), gox.WithLogger(slog.New(slog.NewTextHandler(&out, nil))), jobs.Enable(deadPool(t)))
			if err != nil {
				t.Fatal(err)
			}
			if tc.register {
				jobs.Register(a, &greetWorker{})
			}
			if err := jobs.Schedule(a, "@every 5m", greet{}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- a.RunContext(ctx) }()
			deadline := time.After(10 * time.Second)
			for !a.Health().IsReady() {
				select {
				case err := <-done:
					t.Fatalf("RunContext: %v", err)
				case <-deadline:
					t.Fatal("the app never became ready")
				case <-time.After(5 * time.Millisecond):
				}
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatalf("RunContext = %v", err)
			}
			if !strings.Contains(out.String(), tc.want) || !strings.Contains(out.String(), "schedules_not_run=1") {
				t.Fatalf("log lacks %q with schedules_not_run=1:\n%s", tc.want, out.String())
			}
		})
	}
}

type greetWorker struct{ river.WorkerDefaults[greet] }

func (*greetWorker) Work(context.Context, *river.Job[greet]) error { return nil }

type greet struct {
	Name string `json:"name"`
}

func (greet) Kind() string { return "greet" }
