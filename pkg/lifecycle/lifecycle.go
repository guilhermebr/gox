// Package lifecycle defines the Component contract every gox-managed piece of
// a service implements, and a Manager that starts components in stage order,
// stops them in reverse with a per-component budget, and surfaces the first
// fatal error from any long-running component.
//
// In a service built with gox.New, the root gox package owns the only Manager
// there is. Feature packages contribute components; they never drive the
// Manager directly. A program that does not use gox.New builds its own with
// NewManager and calls Start, Wait and Stop itself.
package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"sync"
	"time"
)

// Component is something with a start and a stop. Start must return quickly
// and leave long work to goroutines or to Run (see Runner). Stop must be
// idempotent and respect the context deadline.
type Component interface {
	Name() string
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
}

// HealthChecker is implemented by components that can report liveness.
type HealthChecker interface {
	Healthy(ctx context.Context) error
}

// ReadyChecker is implemented by components that can report readiness.
type ReadyChecker interface {
	Ready(ctx context.Context) error
}

// Runner is implemented by components whose work is a blocking loop: an HTTP
// listener, an SMTP server, a worker pool. The Manager calls Run in its own
// goroutine after Start succeeds. Run returning a non-nil error other than the
// cancellation of its context is fatal for the whole service: Wait returns
// it. One that comes when Wait is no longer listening, because another Run
// failed first or shutdown has begun, is returned by Stop.
type Runner interface {
	Run(ctx context.Context) error
}

// Discarder is implemented by components that hold something from the moment
// they are built, such as a connection pool: Discard releases it when the
// component will never start, because gox.New failed after building it or
// because a component before it failed to start. Start and Discard are never
// both called: a component whose own Start fails cleans up inside
// Start, and one that started gets Stop. Discard must respect the context
// deadline.
type Discarder interface {
	Discard(ctx context.Context) error
}

// DefaultStopTimeout bounds each component's Stop when no other value is set.
const DefaultStopTimeout = 30 * time.Second

// Option configures a Manager.
type Option func(*Manager)

// WithLogger sets the logger used for phase logging.
func WithLogger(l *slog.Logger) Option {
	return func(m *Manager) { m.log = l }
}

// WithStopTimeout bounds each component's Stop call. Every component gets a
// fresh budget; a slow one does not eat into the next one's time.
func WithStopTimeout(d time.Duration) Option {
	return func(m *Manager) { m.stopTimeout = d }
}

type entry struct {
	stage int
	seq   int
	comp  Component
}

// Manager owns an ordered set of components.
type Manager struct {
	log         *slog.Logger
	stopTimeout time.Duration

	mu      sync.Mutex
	entries []entry
	started []entry
	state   state

	runCtx    context.Context
	runCancel context.CancelFunc
	fatal     chan error
	runners   map[int]*runnerHandle // by entry.seq
	waited    error                 // the Run error Wait returned, so Stop does not repeat it
}

// runnerHandle tracks one Run goroutine. err is the error Run failed with,
// wrapped with the component's name; it is written before done is closed.
type runnerHandle struct {
	done chan struct{}
	err  error
}

type state int

const (
	stateNew state = iota
	stateStarted
	stateStopped
)

// NewManager creates an empty Manager.
func NewManager(opts ...Option) *Manager {
	m := &Manager{
		log:         slog.Default(),
		stopTimeout: DefaultStopTimeout,
		fatal:       make(chan error, 1),
	}
	for _, o := range opts {
		o(m)
	}
	return m
}

// Add registers a component at a stage. Lower stages start first; within a
// stage, registration order is kept. Adding after Start is a programming
// error and panics.
func (m *Manager) Add(stage int, c Component) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state != stateNew {
		panic(fmt.Sprintf("lifecycle: Add(%q) after Start", c.Name()))
	}
	m.entries = append(m.entries, entry{stage: stage, seq: len(m.entries), comp: c})
}

// Components returns the registered components in start order.
func (m *Manager) Components() []Component {
	m.mu.Lock()
	defer m.mu.Unlock()
	ordered := m.ordered()
	out := make([]Component, len(ordered))
	for i, e := range ordered {
		out[i] = e.comp
	}
	return out
}

func (m *Manager) ordered() []entry {
	out := append([]entry(nil), m.entries...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].stage != out[j].stage {
			return out[i].stage < out[j].stage
		}
		return out[i].seq < out[j].seq
	})
	return out
}

// Start starts every component in stage order. If one fails, the components
// after it are discarded (see Discarder), the ones already started are
// stopped, both in reverse, and the error is returned, wrapped with the
// failing component's name.
func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	if m.state != stateNew {
		m.mu.Unlock()
		return errors.New("lifecycle: Start called twice")
	}
	m.state = stateStarted
	m.runCtx, m.runCancel = context.WithCancel(context.Background())
	ordered := m.ordered()
	m.mu.Unlock()

	for i, e := range ordered {
		began := time.Now()
		if err := e.comp.Start(ctx); err != nil {
			m.log.Error("component failed to start",
				slog.String("component", e.comp.Name()),
				slog.String("error", err.Error()))
			err = fmt.Errorf("lifecycle: start %s: %w", e.comp.Name(), err)
			// What never started can depend on what did, so it goes first.
			cleanupErr := errors.Join(m.discard(ctx, ordered[i+1:]), m.Stop(ctx))
			if cleanupErr != nil {
				err = errors.Join(err, cleanupErr)
			}
			return err
		}
		m.mu.Lock()
		m.started = append(m.started, e)
		m.mu.Unlock()
		m.log.Info("component started",
			slog.String("component", e.comp.Name()),
			slog.Duration("duration", time.Since(began)))
		if r, ok := e.comp.(Runner); ok {
			m.launch(e, r)
		}
	}
	return nil
}

// Discard releases the components of a Manager that will never start: it
// calls Discard, in reverse order, on every one that implements Discarder.
// Each call gets its own timeout; errors are collected and joined. After
// Start it does nothing, and after it Start fails.
func (m *Manager) Discard(ctx context.Context) error {
	m.mu.Lock()
	if m.state != stateNew {
		m.mu.Unlock()
		return nil
	}
	m.state = stateStopped
	ordered := m.ordered()
	m.mu.Unlock()
	return m.discard(ctx, ordered)
}

func (m *Manager) discard(ctx context.Context, entries []entry) error {
	// A start canceled by a signal must not cost the cleanup its budget.
	ctx = context.WithoutCancel(ctx)
	var errs []error
	for _, e := range slices.Backward(entries) {
		d, ok := e.comp.(Discarder)
		if !ok {
			continue
		}
		name := e.comp.Name()
		discardCtx, cancel := context.WithTimeout(ctx, m.stopTimeout)
		err := d.Discard(discardCtx)
		cancel()
		if err != nil {
			m.log.Error("component failed to discard",
				slog.String("component", name),
				slog.String("error", err.Error()))
			errs = append(errs, fmt.Errorf("lifecycle: discard %s: %w", name, err))
			continue
		}
		m.log.Debug("component discarded", slog.String("component", name))
	}
	return errors.Join(errs...)
}

func (m *Manager) launch(e entry, r Runner) {
	name := e.comp.Name()
	h := &runnerHandle{done: make(chan struct{})}
	m.mu.Lock()
	if m.runners == nil {
		m.runners = make(map[int]*runnerHandle)
	}
	m.runners[e.seq] = h
	m.mu.Unlock()
	go func() {
		defer close(h.done)
		err := r.Run(m.runCtx)
		if err == nil || (m.runCtx.Err() != nil && errors.Is(err, context.Canceled)) {
			return
		}
		m.log.Error("component exited with error",
			slog.String("component", name),
			slog.String("error", err.Error()))
		h.err = fmt.Errorf("lifecycle: %s: %w", name, err)
		select {
		case m.fatal <- h.err:
		default: // Wait takes the first one; Stop returns the others
		}
	}()
}

// Wait blocks until ctx is done or a Runner fails. It returns the runner's
// error in the second case and nil in the first. Stop returns every other
// error a Run fails with, so between them no failure is lost and none is
// returned twice.
func (m *Manager) Wait(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return nil
	case err := <-m.fatal:
		m.mu.Lock()
		m.waited = err
		m.mu.Unlock()
		return err
	}
}

// Stop stops the started components in reverse order. Each Stop call gets its
// own timeout; errors are collected and joined. Stop is idempotent.
//
// The context every Run received is canceled first, so all of them begin to
// wind down at once. Then, one component at a time, Stop is called and the
// Manager waits for that component's Run to return before it moves on, so a
// component is never stopped while a Run started after it is still going. A
// Run that does not return within the stop timeout is reported and left
// behind.
//
// The errors include the one a Run failed with, at any time, unless Wait
// already returned it. A Run that returns its canceled context has ended the
// way it should and is not an error.
func (m *Manager) Stop(ctx context.Context) error {
	m.mu.Lock()
	if m.state == stateStopped {
		m.mu.Unlock()
		return nil
	}
	m.state = stateStopped
	started := m.started
	m.started = nil
	runners := m.runners
	m.runners = nil
	cancel := m.runCancel
	waited := m.waited
	m.mu.Unlock()

	if cancel != nil {
		cancel()
	}

	var errs []error
	for _, e := range slices.Backward(started) {
		c := e.comp
		began := time.Now()
		stopCtx, cancelStop := context.WithTimeout(ctx, m.stopTimeout)
		err := c.Stop(stopCtx)
		cancelStop()
		if err != nil {
			m.log.Error("component failed to stop",
				slog.String("component", c.Name()),
				slog.String("error", err.Error()),
				slog.Duration("duration", time.Since(began)))
			errs = append(errs, fmt.Errorf("lifecycle: stop %s: %w", c.Name(), err))
		} else {
			m.log.Info("component stopped",
				slog.String("component", c.Name()),
				slog.Duration("duration", time.Since(began)))
		}
		// A Runner must return once its component is stopped (an http.Server's
		// Serve returns after Shutdown, for example). What started before this
		// component may be in use until then, so wait here and not after the
		// last Stop, but never forever: a Run that ignores cancellation is
		// reported, not waited on.
		h, ok := runners[e.seq]
		if !ok {
			continue
		}
		var late error
		wait := time.NewTimer(m.stopTimeout)
		select {
		case <-h.done:
		case <-wait.C:
			late = fmt.Errorf("lifecycle: %s: Run did not return within %v after Stop", c.Name(), m.stopTimeout)
		case <-ctx.Done():
			late = fmt.Errorf("lifecycle: %s: %w", c.Name(), ctx.Err())
		}
		wait.Stop()
		// Asked again, because a select with more than one case ready picks
		// at random: with ctx already done, a Run that had returned would be
		// reported as late half of the time, and its own error dropped.
		select {
		case <-h.done:
			// Compared by identity: it is the same value Wait was given.
			if h.err != nil && h.err != waited {
				errs = append(errs, h.err)
			}
		default:
			errs = append(errs, late)
		}
	}
	return errors.Join(errs...)
}
