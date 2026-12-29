# Run periodic workers without the framework

`lifecycle.Periodic` turns a function into a component that runs on an
interval, survives errors and panics, and stops cleanly. A program that owns
its `main` puts a few of them on a `lifecycle.Manager`, and
`lifecycle.WithRunHook` tells it how every run went.

```go path=main.go
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/guilhermebr/gox/pkg/lifecycle"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	report := reporter(logger)

	m := lifecycle.NewManager(lifecycle.WithLogger(logger), lifecycle.WithStopTimeout(30*time.Second))

	// The first run is staggered by a random delay of up to five seconds
	// (less for a shorter interval), so replicas started together do not
	// fire together.
	m.Add(0, lifecycle.Periodic("expire-sessions", time.Minute, expireSessions,
		lifecycle.WithRunHook(report)))

	// WithInitialDelay(0) runs the job as soon as the program starts, then
	// every interval.
	m.Add(0, lifecycle.Periodic("refresh-rates", 15*time.Minute, refreshRates,
		lifecycle.WithInitialDelay(0),
		lifecycle.WithRunHook(report)))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := m.Start(ctx); err != nil {
		return err
	}
	<-ctx.Done()

	// Stop cancels the context each job received and waits for the runs in
	// flight, up to the stop timeout for each worker.
	return m.Stop(context.Background())
}

// reporter decides what a run is worth. With a hook, Periodic logs nothing
// itself. Without one, it logs errors and panics at error level and nothing
// else.
func reporter(logger *slog.Logger) func(lifecycle.PeriodicRun) {
	return func(run lifecycle.PeriodicRun) {
		attrs := []any{
			slog.String("worker", run.Name),
			slog.Duration("duration", run.Duration),
		}
		switch {
		case run.Panic != nil:
			// The loop goes on after a panic. Err is set too, so the case
			// order matters.
			logger.Error("worker panicked", append(attrs, slog.Any("panic", run.Panic), slog.String("stack", string(run.Stack)))...)
		case errors.Is(run.Err, context.Canceled):
			// The run that shutdown interrupted, when the job returns the
			// context's error. Not a failure.
			logger.Info("worker interrupted", attrs...)
		case run.Err != nil:
			logger.Error("worker failed", append(attrs, slog.String("error", run.Err.Error()))...)
		case run.Overran:
			// The run took longer than the interval. Runs never overlap:
			// the ticks it covered were skipped and the next run starts
			// right after this hook returns.
			logger.Warn("worker is slower than its interval", attrs...)
		default:
			logger.Debug("worker ran", attrs...)
		}
		// This is also the place for a counter and a duration histogram.
		// The hook runs between two runs of the job, so keep it short.
	}
}

func expireSessions(ctx context.Context) error {
	// Pass ctx to everything that can block, so Stop is not kept waiting.
	select {
	case <-time.After(200 * time.Millisecond):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func refreshRates(context.Context) error {
	return errors.New("rates: upstream answered 503") // reported, and tried again next tick
}
```

What `Periodic` does not do: cron expressions, runs that overlap, retries
with backoff, or a queue shared between replicas. Every replica runs every
job. For work that must run once across replicas, or survive a restart, use
a job queue (`docs/recipes/add-background-job.md`).

In a service built with `gox.New`, `gox.Periodic` covers the common case and
logs failures itself (`docs/recipes/add-periodic-job.md`). To get the hook
there, pass the component:
`gox.Component(lifecycle.Periodic(name, every, fn, lifecycle.WithRunHook(report)))`.
