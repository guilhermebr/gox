package lifecycle_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/guilhermebr/gox/pkg/lifecycle"
)

// runRecorder collects what a run hook receives.
type runRecorder struct {
	mu   sync.Mutex
	runs []lifecycle.PeriodicRun
}

func (r *runRecorder) hook(run lifecycle.PeriodicRun) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runs = append(r.runs, run)
}

func (r *runRecorder) all() []lifecycle.PeriodicRun {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]lifecycle.PeriodicRun(nil), r.runs...)
}

// bufferLogger returns a logger and the buffer it writes to. The buffer is
// only read after the component has stopped.
func bufferLogger() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return slog.New(slog.NewTextHandler(&buf, nil)), &buf
}

func TestPeriodicRunHookReceivesEveryRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var rec runRecorder
		log, logged := bufferLogger()
		began := time.Now()
		p := lifecycle.Periodic("tick", time.Minute, func(ctx context.Context) error {
			return sleep(ctx, 2*time.Second)
		}, lifecycle.WithPeriodicLogger(log), lifecycle.WithInitialDelay(0), lifecycle.WithRunHook(rec.hook))

		if err := p.Start(t.Context()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		time.Sleep(2*time.Minute + 30*time.Second)
		if err := p.Stop(t.Context()); err != nil {
			t.Fatalf("Stop: %v", err)
		}

		runs := rec.all()
		if len(runs) != 3 {
			t.Fatalf("hook saw %d runs in 2m30s at a 1m interval with no initial delay; want 3", len(runs))
		}
		for i, run := range runs {
			if run.Name != "tick" {
				t.Errorf("run %d: Name = %q; want tick", i, run.Name)
			}
			if want := began.Add(time.Duration(i) * time.Minute); !run.Started.Equal(want) {
				t.Errorf("run %d: Started = %v; want %v", i, run.Started, want)
			}
			if run.Duration != 2*time.Second {
				t.Errorf("run %d: Duration = %v; want 2s", i, run.Duration)
			}
			if run.Err != nil || run.Panic != nil || run.Stack != nil || run.Overran {
				t.Errorf("run %d: a clean run reported %+v", i, run)
			}
		}
		if logged.Len() != 0 {
			t.Errorf("clean runs logged: %s", logged)
		}
	})
}

func TestPeriodicRunHookReceivesTheErrorInsteadOfTheLog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var rec runRecorder
		log, logged := bufferLogger()
		errTransient := errors.New("transient")
		p := lifecycle.Periodic("flaky", time.Minute, func(context.Context) error {
			return errTransient
		}, lifecycle.WithPeriodicLogger(log), lifecycle.WithInitialDelay(0), lifecycle.WithRunHook(rec.hook))

		if err := p.Start(t.Context()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		time.Sleep(time.Second)
		if err := p.Stop(t.Context()); err != nil {
			t.Fatalf("Stop: %v", err)
		}

		runs := rec.all()
		if len(runs) != 1 {
			t.Fatalf("hook saw %d runs; want 1", len(runs))
		}
		if !errors.Is(runs[0].Err, errTransient) {
			t.Errorf("Err = %v; want the error the job returned", runs[0].Err)
		}
		if runs[0].Panic != nil || runs[0].Stack != nil {
			t.Errorf("an error is not a panic: %+v", runs[0])
		}
		if logged.Len() != 0 {
			t.Errorf("with a hook the caller decides what is logged, but Periodic logged: %s", logged)
		}
	})
}

func TestPeriodicRunHookReceivesARecoveredPanicAndTheLoopGoesOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var rec runRecorder
		log, logged := bufferLogger()
		calls := 0
		p := lifecycle.Periodic("crashy", time.Minute, func(context.Context) error {
			calls++
			if calls == 1 {
				panic("boom")
			}
			return nil
		}, lifecycle.WithPeriodicLogger(log), lifecycle.WithInitialDelay(0), lifecycle.WithRunHook(rec.hook))

		if err := p.Start(t.Context()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		time.Sleep(time.Minute + time.Second)
		if err := p.Stop(t.Context()); err != nil {
			t.Fatalf("Stop: %v", err)
		}

		runs := rec.all()
		if len(runs) != 2 {
			t.Fatalf("hook saw %d runs; a panic must not end the loop, want 2", len(runs))
		}
		first := runs[0]
		if first.Panic != "boom" {
			t.Errorf("Panic = %v; want the recovered value", first.Panic)
		}
		if first.Err == nil || !strings.Contains(first.Err.Error(), "boom") {
			t.Errorf("Err = %v; a panicked run must report an error that carries the value", first.Err)
		}
		if !strings.Contains(string(first.Stack), "periodic_hook_test.go") {
			t.Errorf("Stack does not show where the job panicked:\n%s", first.Stack)
		}
		if runs[1].Err != nil || runs[1].Panic != nil {
			t.Errorf("the run after the panic reported %+v", runs[1])
		}
		if logged.Len() != 0 {
			t.Errorf("with a hook the caller decides what is logged, but Periodic logged: %s", logged)
		}
	})
}

func TestPeriodicRunHookReportsARunLongerThanTheInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var rec runRecorder
		calls := 0
		p := lifecycle.Periodic("slow", time.Minute, func(ctx context.Context) error {
			calls++
			if calls == 1 {
				return sleep(ctx, 150*time.Second)
			}
			return sleep(ctx, time.Minute) // exactly the interval is not over it
		}, lifecycle.WithPeriodicLogger(quietLogger()), lifecycle.WithInitialDelay(0), lifecycle.WithRunHook(rec.hook))

		if err := p.Start(t.Context()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		time.Sleep(4 * time.Minute)
		if err := p.Stop(t.Context()); err != nil {
			t.Fatalf("Stop: %v", err)
		}

		runs := rec.all()
		if len(runs) < 2 {
			t.Fatalf("hook saw %d runs; want at least 2", len(runs))
		}
		if !runs[0].Overran || runs[0].Duration != 150*time.Second {
			t.Errorf("a 150s run at a 1m interval: Overran = %v, Duration = %v", runs[0].Overran, runs[0].Duration)
		}
		if runs[0].Err != nil {
			t.Errorf("running long is not an error: %v", runs[0].Err)
		}
		if runs[1].Overran {
			t.Errorf("a run as long as the interval reported Overran")
		}
		// Runs never overlap: the second starts only after the first returned.
		if end := runs[0].Started.Add(runs[0].Duration); runs[1].Started.Before(end) {
			t.Errorf("second run started at %v, before the first ended at %v", runs[1].Started, end)
		}
	})
}

func TestPeriodicRunHookSeesTheRunStopInterrupted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var rec runRecorder
		p := lifecycle.Periodic("held", time.Hour, func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}, lifecycle.WithPeriodicLogger(quietLogger()), lifecycle.WithInitialDelay(0), lifecycle.WithRunHook(rec.hook))

		if err := p.Start(t.Context()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		time.Sleep(3 * time.Second)
		if err := p.Stop(t.Context()); err != nil {
			t.Fatalf("Stop: %v", err)
		}

		// Stop waits for the run, so the hook has been called by now.
		runs := rec.all()
		if len(runs) != 1 {
			t.Fatalf("hook saw %d runs; want the one Stop interrupted", len(runs))
		}
		if !errors.Is(runs[0].Err, context.Canceled) {
			t.Errorf("Err = %v; want context.Canceled, so the caller can tell a shutdown from a failure", runs[0].Err)
		}
		if runs[0].Duration != 3*time.Second {
			t.Errorf("Duration = %v; want 3s", runs[0].Duration)
		}
	})
}

func TestPeriodicRunHookIsNotCalledWhenStoppedBeforeTheFirstRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var rec runRecorder
		p := lifecycle.Periodic("late", time.Hour, func(context.Context) error {
			t.Error("the job ran although Stop came during the initial delay")
			return nil
		}, lifecycle.WithPeriodicLogger(quietLogger()), lifecycle.WithInitialDelay(time.Minute), lifecycle.WithRunHook(rec.hook))

		if err := p.Start(t.Context()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		time.Sleep(time.Second)
		if err := p.Stop(t.Context()); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if n := len(rec.all()); n != 0 {
			t.Errorf("hook saw %d runs; want none", n)
		}
	})
}

func TestPeriodicRunHookAcrossRepeatedStartAndStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var rec runRecorder
		p := lifecycle.Periodic("again", time.Hour, func(context.Context) error { return nil },
			lifecycle.WithPeriodicLogger(quietLogger()), lifecycle.WithInitialDelay(0), lifecycle.WithRunHook(rec.hook))

		for round := 1; round <= 2; round++ {
			if err := p.Start(t.Context()); err != nil {
				t.Fatalf("round %d: Start: %v", round, err)
			}
			if err := p.Start(t.Context()); err == nil {
				t.Fatalf("round %d: a second Start while running returned nil", round)
			}
			time.Sleep(time.Second)
			if err := p.Stop(t.Context()); err != nil {
				t.Fatalf("round %d: Stop: %v", round, err)
			}
			if err := p.Stop(t.Context()); err != nil {
				t.Fatalf("round %d: second Stop: %v", round, err)
			}
			if n := len(rec.all()); n != round {
				t.Fatalf("round %d: hook saw %d runs in total; want %d", round, n, round)
			}
		}
	})
}

func TestPeriodicRunHookThatPanicsDoesNotEndTheLoop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		log, logged := bufferLogger()
		calls := 0
		p := lifecycle.Periodic("tick", time.Minute, func(context.Context) error { return nil },
			lifecycle.WithPeriodicLogger(log), lifecycle.WithInitialDelay(0),
			lifecycle.WithRunHook(func(lifecycle.PeriodicRun) {
				calls++
				panic("hook bug")
			}))

		if err := p.Start(t.Context()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		time.Sleep(time.Minute + time.Second)
		if err := p.Stop(t.Context()); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if calls != 2 {
			t.Fatalf("hook called %d times; its panic must not end the loop, want 2", calls)
		}
		if !strings.Contains(logged.String(), "periodic run hook panicked") || !strings.Contains(logged.String(), "hook bug") {
			t.Errorf("a panicking hook must be logged; got: %s", logged)
		}
	})
}

func TestPeriodicWithoutARunHookLogsAsBefore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		log, logged := bufferLogger()
		calls := 0
		p := lifecycle.Periodic("flaky", time.Minute, func(ctx context.Context) error {
			calls++
			switch calls {
			case 1:
				return errors.New("transient")
			case 2:
				panic("boom")
			case 3:
				return sleep(ctx, 90*time.Second) // long, but not a failure
			}
			<-ctx.Done()
			return ctx.Err()
		}, lifecycle.WithPeriodicLogger(log), lifecycle.WithInitialDelay(0))

		if err := p.Start(t.Context()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		time.Sleep(5 * time.Minute)
		if err := p.Stop(t.Context()); err != nil {
			t.Fatalf("Stop: %v", err)
		}

		lines := strings.Split(strings.TrimSpace(logged.String()), "\n")
		if len(lines) != 2 {
			t.Fatalf("want two log lines (the error and the panic), got %d:\n%s", len(lines), logged)
		}
		for _, want := range []string{`level=ERROR msg="periodic job failed" component=flaky error=transient`} {
			if !strings.Contains(lines[0], want) {
				t.Errorf("first line = %s\nwant it to contain %s", lines[0], want)
			}
		}
		for _, want := range []string{`level=ERROR msg="periodic job panicked" component=flaky panic=boom stack=`} {
			if !strings.Contains(lines[1], want) {
				t.Errorf("second line = %s\nwant it to contain %s", lines[1], want)
			}
		}
	})
}

// sleep waits for d or for ctx, whichever comes first.
func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
