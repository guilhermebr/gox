# Run several servers and stop them together

A program with more than one listener (a public API and an internal port
here), a background worker and something they all share has one hard part:
shutdown. `lifecycle.Manager` gives it an order. This recipe is a program
that owns its `main`; the last section says what changes under `gox.New`.

```go path=main.go
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/guilhermebr/gox/pkg/lifecycle"
)

// Lower stages start first and stop last: the store outlives the worker,
// and the worker outlives the servers.
const (
	stageStore = iota
	stageWorkers
	stageServers
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	st := &store{}

	public := http.NewServeMux()
	public.HandleFunc("GET /orders", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(w, st.count())
	})
	internal := http.NewServeMux()
	internal.HandleFunc("POST /orders", func(w http.ResponseWriter, _ *http.Request) {
		st.add(1)
		w.WriteHeader(http.StatusCreated)
	})

	// Each component gets 20 seconds to stop. A slow one does not take time
	// from the next.
	m := lifecycle.NewManager(lifecycle.WithLogger(logger), lifecycle.WithStopTimeout(20*time.Second))
	m.Add(stageStore, st)
	m.Add(stageWorkers, &importer{store: st, every: time.Minute})
	m.Add(stageServers, newServer("public", ":8080", public))
	m.Add(stageServers, newServer("internal", ":8081", internal))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// A component that fails to start (a port in use) stops the ones that
	// started before it, in reverse, before Start returns.
	if err := m.Start(ctx); err != nil {
		return err
	}

	// Wait returns nil on a signal, or the error of the first Run that
	// failed. The Manager stops nothing by itself: a listener that died
	// leaves the others serving until Stop is called, so call it either way.
	runErr := m.Wait(ctx)

	// The whole shutdown gets 45 seconds, whatever each component is allowed.
	// When they run out, the remaining components are still asked to stop,
	// with a context that is already done.
	stopCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	// Stop goes in reverse: internal, public, importer, store. One error
	// does not keep the rest from stopping. The result is the cause first,
	// then every stop error, and errors.Is finds each of them.
	return errors.Join(runErr, m.Stop(stopCtx))
}

// server is an http.Server as a component.
type server struct {
	name string
	srv  *http.Server
	ln   net.Listener
}

func newServer(name, addr string, h http.Handler) *server {
	return &server{name: name, srv: &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 5 * time.Second}}
}

func (s *server) Name() string { return s.name }

// Start binds the port, so a port in use is a start error and not a failure
// a moment after the program reported itself started.
func (s *server) Start(ctx context.Context) error {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", s.srv.Addr)
	if err != nil {
		return err
	}
	s.ln = ln
	return nil
}

// Run is called by the Manager in its own goroutine. An error from it ends
// the program through Wait; the clean return after Stop does not.
func (s *server) Run(context.Context) error {
	if err := s.srv.Serve(s.ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Stop returns when the requests in flight are done or the budget is spent.
// It is also called after Run failed, and Shutdown copes with that.
func (s *server) Stop(ctx context.Context) error {
	return s.srv.Shutdown(ctx)
}

// importer is a worker with a loop of its own.
type importer struct {
	store *store
	every time.Duration
	done  chan struct{}
}

func (i *importer) Name() string { return "importer" }

func (i *importer) Start(context.Context) error {
	i.done = make(chan struct{})
	return nil
}

// Run's context is canceled when shutdown begins, before any Stop is called:
// the importer starts winding down while the servers are still draining.
func (i *importer) Run(ctx context.Context) error {
	defer close(i.done)
	tick := time.NewTicker(i.every)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			i.store.add(1)
		case <-ctx.Done():
			return nil
		}
	}
}

// Stop waits for Run, within its budget. The Manager would wait for Run
// anyway before it stops the store, so a Stop that only returned nil would
// be correct too; waiting here puts the time under this component's name.
func (i *importer) Stop(ctx context.Context) error {
	select {
	case <-i.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// store is what the others share: started first, stopped last.
type store struct {
	mu     sync.Mutex
	orders int
}

func (s *store) Name() string { return "store" }

func (s *store) Start(context.Context) error { return nil }

func (s *store) Stop(context.Context) error { return nil }

func (s *store) add(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.orders += n
}

func (s *store) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.orders
}
```

What to rely on:

- **Order.** Start goes by stage, then by the order of `Add`. Stop is the
  exact reverse.
- **One failure stops everything, once you ask.** The first `Run` to return
  an error other than its canceled context makes `Wait` return it, wrapped
  with the component's name.
- **Budgets.** `WithStopTimeout` bounds each `Stop` separately. The context
  given to `Manager.Stop` bounds all of them together.
- **Nothing is stopped under a `Run` that uses it.** After a component's
  `Stop` returns, the Manager waits for its `Run` before it stops the next
  one, for as long as the stop timeout. A `Run` that still has not returned
  is reported in the error and left behind, so shutdown always ends.
- **No `Run` error is lost.** `Wait` returns the first. `Stop` returns the
  rest: a second listener that failed at the same moment, and a `Run` that
  failed while shutting down. A `Run` that returns its canceled context is
  not an error. `errors.Join(runErr, m.Stop(ctx))` has each of them once.

## With gox.New

The app already owns a Manager, the signal handling and the public and admin
servers. An extra listener is the same `server` type, passed as
`gox.Component(newServer("internal", ":8081", internal))` or added with
`a.Add`. It runs at `gox.StageUser`: it starts after the datastores and
clients of the feature packages and before the public server, and stops in
the reverse order.
