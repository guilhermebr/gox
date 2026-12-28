package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"runtime/debug"
	"sync"
	"time"
)

// PeriodicOption configures a Periodic component.
type PeriodicOption func(*periodic)

// WithPeriodicLogger sets the logger used to report job failures.
func WithPeriodicLogger(l *slog.Logger) PeriodicOption {
	return func(p *periodic) { p.log = l }
}

// WithInitialDelay fixes the delay before the first run. By default the first
// run is staggered by a random delay of up to min(interval, 5s) so that
// several replicas started together do not fire in lockstep.
// WithInitialDelay(0) makes the first run immediate: it begins as soon as
// Start has returned.
func WithInitialDelay(d time.Duration) PeriodicOption {
	return func(p *periodic) { p.initial = &d }
}

// PeriodicRun is the outcome of one run of a Periodic job, as WithRunHook
// reports it.
type PeriodicRun struct {
	// Name is the component's name.
	Name string
	// Started is when the run began.
	Started time.Time
	// Duration is how long the job took to return or to panic.
	Duration time.Duration
	// Err is what the job returned, unchanged: nil for a clean run and
	// context.Canceled, when the job returns it, for a run that Stop
	// interrupted. For a run that panicked it is an error made from the
	// recovered value.
	Err error
	// Panic is the recovered value when the job panicked, nil otherwise.
	Panic any
	// Stack is the stack of the panic, nil when the job did not panic.
	Stack []byte
	// Overran reports that the run took longer than the interval. Runs never
	// overlap, so the ticks that fell inside it were skipped and the next run
	// begins as soon as this one is reported.
	Overran bool
}

// WithRunHook calls fn after every run of the job, with its outcome. With a
// hook, Periodic logs nothing about the job: the caller decides what a
// failure, a panic or a long run is worth, in logs or metrics. Without one,
// errors and panics are logged at error level and nothing else is.
//
// fn runs on the job's goroutine, between two runs, so it delays the next run
// and Stop waits for it. A panic in fn is recovered and logged, like one in
// the job. A nil fn is the same as no hook.
func WithRunHook(fn func(PeriodicRun)) PeriodicOption {
	return func(p *periodic) { p.hook = fn }
}

// Periodic returns a Component that calls fn every interval until stopped.
// Errors and panics are logged, or handed to the WithRunHook function, and
// the loop continues; a job cannot take the service down. Stop cancels the
// job's context and waits for an in-flight run to return.
func Periodic(name string, interval time.Duration, fn func(context.Context) error, opts ...PeriodicOption) Component {
	if interval <= 0 {
		panic(fmt.Sprintf("lifecycle: Periodic(%q): interval must be > 0", name))
	}
	p := &periodic{name: name, interval: interval, fn: fn, log: slog.Default()}
	for _, o := range opts {
		o(p)
	}
	return p
}

type periodic struct {
	name     string
	interval time.Duration
	initial  *time.Duration
	fn       func(context.Context) error
	log      *slog.Logger
	hook     func(PeriodicRun)

	mu     sync.Mutex
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func (p *periodic) Name() string { return p.name }

func (p *periodic) Start(context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cancel != nil {
		return fmt.Errorf("lifecycle: periodic %s: already started", p.name)
	}
	ctx, cancel := context.WithCancel(context.Background())
	p.cancel = cancel
	p.wg.Go(func() { p.loop(ctx) })
	return nil
}

func (p *periodic) Stop(ctx context.Context) error {
	p.mu.Lock()
	cancel := p.cancel
	p.cancel = nil
	p.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	done := make(chan struct{})
	go func() {
		p.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("lifecycle: periodic %s: %w", p.name, ctx.Err())
	}
}

func (p *periodic) firstDelay() time.Duration {
	if p.initial != nil {
		return *p.initial
	}
	limit := min(p.interval, 5*time.Second)
	return rand.N(limit + 1) //nolint:gosec // jitter, not security
}

func (p *periodic) loop(ctx context.Context) {
	timer := time.NewTimer(p.firstDelay())
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-timer.C:
	}
	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()
	for {
		p.runOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (p *periodic) runOnce(ctx context.Context) {
	run := PeriodicRun{Name: p.name, Started: time.Now()}
	run.Panic, run.Stack, run.Err = p.call(ctx)
	run.Duration = time.Since(run.Started)
	run.Overran = run.Duration > p.interval
	if p.hook != nil {
		p.report(run)
		return
	}
	switch {
	case run.Stack != nil:
		p.log.Error("periodic job panicked",
			slog.String("component", p.name),
			slog.Any("panic", run.Panic),
			slog.String("stack", string(run.Stack)))
	case run.Err != nil && !errors.Is(run.Err, context.Canceled):
		p.log.Error("periodic job failed",
			slog.String("component", p.name),
			slog.String("error", run.Err.Error()))
	}
}

// call runs the job once and turns a panic into values. stack is non-nil
// exactly when the job panicked, whatever it panicked with.
func (p *periodic) call(ctx context.Context) (panicked any, stack []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("lifecycle: periodic %s: panic: %v", p.name, r)
			panicked, stack = r, debug.Stack()
		}
	}()
	return nil, nil, p.fn(ctx)
}

// report hands a run to the hook. The hook is the caller's code running on
// the job's goroutine, so a panic in it is contained like one in the job.
func (p *periodic) report(run PeriodicRun) {
	defer func() {
		if r := recover(); r != nil {
			p.log.Error("periodic run hook panicked",
				slog.String("component", p.name),
				slog.Any("panic", r),
				slog.String("stack", string(debug.Stack())))
		}
	}()
	p.hook(run)
}
