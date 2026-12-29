package lifecycle_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/guilhermebr/gox/pkg/lifecycle"
)

// These tests run a small service on a Manager the way a main does: a shared
// resource, a worker and two servers. They run in a synctest bubble, which
// makes the clock deterministic and fails a test that returns while one of
// its goroutines is still blocked, so every test here also proves that
// shutdown left no goroutine behind.

// Stages of the fleet: lower starts first and stops last.
const (
	stageResources = iota
	stageWorkers
	stageServers
)

// trace is the fleet's shared event log.
type trace struct {
	mu     sync.Mutex
	events []string
}

func (tr *trace) add(format string, args ...any) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.events = append(tr.events, fmt.Sprintf(format, args...))
}

func (tr *trace) all() []string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return slices.Clone(tr.events)
}

// only returns the events that start with one of the prefixes, in order.
func (tr *trace) only(prefixes ...string) []string {
	var out []string
	for _, ev := range tr.all() {
		for _, p := range prefixes {
			if strings.HasPrefix(ev, p) {
				out = append(out, ev)
				break
			}
		}
	}
	return out
}

// sharedResource stands for a connection pool: opened first, closed last, and
// broken for whoever touches it after that.
type sharedResource struct {
	tr       *trace
	closeErr error

	mu     sync.Mutex
	open   bool
	misuse []string
}

func (r *sharedResource) Name() string { return "pool" }

func (r *sharedResource) Start(context.Context) error {
	r.mu.Lock()
	r.open = true
	r.mu.Unlock()
	r.tr.add("start pool")
	return nil
}

func (r *sharedResource) Stop(context.Context) error {
	r.mu.Lock()
	r.open = false
	r.mu.Unlock()
	r.tr.add("stop pool")
	return r.closeErr
}

// use is what a consumer calls to do its work.
func (r *sharedResource) use(who string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.open {
		r.misuse = append(r.misuse, who)
	}
}

func (r *sharedResource) usedWhileClosed() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.misuse)
}

// fakeServer behaves like an http.Server behind a listener. Run blocks until
// the listener fails or Stop begins. Stop waits for the requests in flight
// (drain), which still need the pool, then for Run.
type fakeServer struct {
	name     string
	tr       *trace
	pool     *sharedResource
	startErr error
	stopErr  error
	drain    time.Duration

	listenErr chan error // send to make the listener fail
	quit      chan struct{}
	quitOnce  sync.Once
	exited    chan struct{}
}

func newFakeServer(name string, tr *trace, pool *sharedResource) *fakeServer {
	return &fakeServer{
		name: name, tr: tr, pool: pool,
		listenErr: make(chan error, 1),
		quit:      make(chan struct{}),
		exited:    make(chan struct{}),
	}
}

func (s *fakeServer) Name() string { return s.name }

func (s *fakeServer) Start(context.Context) error {
	if s.startErr != nil {
		return s.startErr
	}
	s.tr.add("start %s", s.name)
	return nil
}

func (s *fakeServer) Run(context.Context) error {
	defer close(s.exited)
	select {
	case err := <-s.listenErr:
		s.tr.add("listener failed %s", s.name)
		return err
	case <-s.quit:
		return nil
	}
}

func (s *fakeServer) Stop(ctx context.Context) error {
	s.quitOnce.Do(func() { close(s.quit) })
	select {
	case <-time.After(s.drain):
		s.pool.use(s.name + " draining")
	case <-ctx.Done():
		s.tr.add("stop-timeout %s", s.name)
		return ctx.Err()
	}
	select {
	case <-s.exited:
	case <-ctx.Done():
		return ctx.Err()
	}
	s.tr.add("stop %s", s.name)
	return s.stopErr
}

// fakeWorker polls the pool until its Run context is canceled, then finishes
// the job it has in hand, which takes finish and one more use of the pool.
// Stop waits for Run, so the Manager does not move on to the pool before the
// worker is done with it.
type fakeWorker struct {
	tr     *trace
	pool   *sharedResource
	finish time.Duration
	exited chan struct{}
}

func newFakeWorker(tr *trace, pool *sharedResource) *fakeWorker {
	return &fakeWorker{tr: tr, pool: pool, exited: make(chan struct{})}
}

func (w *fakeWorker) Name() string { return "worker" }

func (w *fakeWorker) Start(context.Context) error {
	w.tr.add("start worker")
	return nil
}

func (w *fakeWorker) Run(ctx context.Context) error {
	defer close(w.exited)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			w.pool.use("worker polling")
		case <-ctx.Done():
			time.Sleep(w.finish)
			w.pool.use("worker finishing")
			w.tr.add("worker finished")
			return ctx.Err()
		}
	}
}

func (w *fakeWorker) Stop(ctx context.Context) error {
	select {
	case <-w.exited:
		w.tr.add("stop worker")
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// fleet is the service under test.
type fleet struct {
	tr      *trace
	pool    *sharedResource
	worker  *fakeWorker
	public  *fakeServer
	admin   *fakeServer
	manager *lifecycle.Manager
}

func newFleet(opts ...lifecycle.Option) *fleet {
	tr := &trace{}
	pool := &sharedResource{tr: tr}
	f := &fleet{
		tr:      tr,
		pool:    pool,
		worker:  newFakeWorker(tr, pool),
		public:  newFakeServer("public", tr, pool),
		admin:   newFakeServer("admin", tr, pool),
		manager: lifecycle.NewManager(append([]lifecycle.Option{lifecycle.WithLogger(quietLogger())}, opts...)...),
	}
	// Registered out of order on purpose: the stage decides, not the call.
	f.manager.Add(stageServers, f.public)
	f.manager.Add(stageWorkers, f.worker)
	f.manager.Add(stageServers, f.admin)
	f.manager.Add(stageResources, f.pool)
	return f
}

// serve is the whole of a main: start, wait for the signal or the first
// component to fail, stop, and report both.
func (f *fleet) serve(signal context.Context, stop context.Context) error {
	if err := f.manager.Start(signal); err != nil {
		return err
	}
	runErr := f.manager.Wait(signal)
	return errors.Join(runErr, f.manager.Stop(stop))
}

var stopOrder = []string{"stop admin", "stop public", "stop worker", "stop pool"}

func (f *fleet) assertAllExited(t *testing.T) {
	t.Helper()
	for name, exited := range map[string]chan struct{}{
		"public": f.public.exited, "admin": f.admin.exited, "worker": f.worker.exited,
	} {
		select {
		case <-exited:
		default:
			t.Errorf("%s: Run has not returned after shutdown", name)
		}
	}
	if misuse := f.pool.usedWhileClosed(); len(misuse) != 0 {
		t.Errorf("the pool was used while closed by: %v", misuse)
	}
}

func TestShutdownOnASignalStopsTheFleetInReverseOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet()
		f.public.drain = 2 * time.Second
		f.worker.finish = 3 * time.Second
		signal, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Minute, cancel)

		if err := f.serve(signal, t.Context()); err != nil {
			t.Fatalf("a signal is a clean exit, got: %v", err)
		}

		want := []string{"start pool", "start worker", "start public", "start admin"}
		if got := f.tr.only("start "); !slices.Equal(got, want) {
			t.Errorf("start order = %v; want %v", got, want)
		}
		if got := f.tr.only("stop"); !slices.Equal(got, stopOrder) {
			t.Errorf("stop order = %v; want %v", got, stopOrder)
		}
		// The worker began finishing when shutdown began, not when its turn
		// to stop came, and the pool outlived all of it.
		if got, want := f.tr.only("worker finished", "stop pool"), []string{"worker finished", "stop pool"}; !slices.Equal(got, want) {
			t.Errorf("got %v; want %v", got, want)
		}
		f.assertAllExited(t)
	})
}

func TestShutdownWhenOneListenerFailsStopsTheOthersAndKeepsItsError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet()
		errListen := errors.New("accept tcp :8080: too many open files")
		time.AfterFunc(5*time.Second, func() { f.public.listenErr <- errListen })
		began := time.Now()

		err := f.serve(t.Context(), t.Context())

		if !errors.Is(err, errListen) {
			t.Fatalf("serve returned %v; want the listener's error", err)
		}
		if want := "lifecycle: public: accept tcp :8080: too many open files"; err.Error() != want {
			t.Errorf("error = %q; want %q, naming the component and nothing else", err, want)
		}
		if waited := time.Since(began); waited != 5*time.Second {
			t.Errorf("serve returned after %v; want 5s, as soon as the listener failed", waited)
		}
		// The failed server is stopped like the others: its Stop must cope
		// with Run having returned already.
		if got := f.tr.only("stop"); !slices.Equal(got, stopOrder) {
			t.Errorf("stop order = %v; want %v", got, stopOrder)
		}
		f.assertAllExited(t)
	})
}

func TestShutdownGivesEachComponentItsOwnBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(lifecycle.WithStopTimeout(10 * time.Second))
		f.admin.drain = time.Hour        // never drains
		f.public.drain = 8 * time.Second // fits its own budget, not what admin left of a shared one
		f.worker.finish = 9 * time.Second
		signal, cancel := context.WithCancel(t.Context())
		cancel()
		began := time.Now()

		err := f.serve(signal, t.Context())

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("serve returned %v; want admin's deadline", err)
		}
		if want := "lifecycle: stop admin: context deadline exceeded"; err.Error() != want {
			t.Errorf("error = %q; want %q: only admin ran out of time", err, want)
		}
		want := []string{"stop-timeout admin", "stop public", "stop worker", "stop pool"}
		if got := f.tr.only("stop"); !slices.Equal(got, want) {
			t.Errorf("got %v; want %v", got, want)
		}
		// admin 10s, then public 8s; the worker has been finishing since
		// shutdown began, so it costs nothing more.
		if took := time.Since(began); took != 18*time.Second {
			t.Errorf("shutdown took %v; want 18s", took)
		}
		f.assertAllExited(t)
	})
}

func TestShutdownWithAnOverallDeadlineStillAsksEveryComponentToStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet(lifecycle.WithStopTimeout(10 * time.Second))
		f.admin.drain = time.Hour
		f.public.drain = 8 * time.Second
		signal, cancel := context.WithCancel(t.Context())
		cancel()
		stop, cancelStop := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancelStop()
		began := time.Now()

		err := f.serve(signal, stop)

		// admin used 10 of the 15 seconds; public needed 8 and had 5.
		for _, want := range []string{"lifecycle: stop admin: context deadline exceeded", "lifecycle: stop public: context deadline exceeded"} {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("error = %v; want it to contain %q", err, want)
			}
		}
		if took := time.Since(began); took != 15*time.Second {
			t.Errorf("shutdown took %v; want the 15s of the overall deadline", took)
		}
		// Out of time is not a reason to leave the pool open.
		if got := f.tr.only("stop pool"); len(got) != 1 {
			t.Errorf("the pool was stopped %d times; want once", len(got))
		}
		f.assertAllExited(t)
	})
}

func TestShutdownJoinsTheStopErrorsAfterTheOriginalOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet()
		errListen := errors.New("listener closed")
		errFlush := errors.New("flush access log")
		errClose := errors.New("close pool")
		f.admin.stopErr = errFlush
		f.pool.closeErr = errClose
		time.AfterFunc(time.Second, func() { f.public.listenErr <- errListen })

		err := f.serve(t.Context(), t.Context())

		for _, want := range []error{errListen, errFlush, errClose} {
			if !errors.Is(err, want) {
				t.Errorf("serve returned %v; errors.Is does not find %q", err, want)
			}
		}
		want := "lifecycle: public: listener closed\n" +
			"lifecycle: stop admin: flush access log\n" +
			"lifecycle: stop pool: close pool"
		if err.Error() != want {
			t.Errorf("error =\n%s\nwant the cause first, then the stop errors in stop order:\n%s", err, want)
		}
		// A component whose Stop failed does not keep the rest from stopping.
		if got, want := f.tr.only("stop"), stopOrder; !slices.Equal(got, want) {
			t.Errorf("stop order = %v; want %v", got, want)
		}
		f.assertAllExited(t)
	})
}

func TestShutdownWhenASecondServerFailsToStartUnwindsTheFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet()
		errBind := errors.New("listen tcp :9090: address already in use")
		f.admin.startErr = errBind

		err := f.serve(t.Context(), t.Context())

		if !errors.Is(err, errBind) {
			t.Fatalf("serve returned %v; want the bind error", err)
		}
		if want := "lifecycle: start admin: listen tcp :9090: address already in use"; err.Error() != want {
			t.Errorf("error = %q; want %q", err, want)
		}
		// public was already serving: it is stopped and its Run returns.
		// admin never started, so it is not stopped.
		want := []string{"stop public", "stop worker", "stop pool"}
		if got := f.tr.only("stop"); !slices.Equal(got, want) {
			t.Errorf("got %v; want %v", got, want)
		}
		for name, exited := range map[string]chan struct{}{"public": f.public.exited, "worker": f.worker.exited} {
			select {
			case <-exited:
			default:
				t.Errorf("%s: Run has not returned after the failed start", name)
			}
		}
		if misuse := f.pool.usedWhileClosed(); len(misuse) != 0 {
			t.Errorf("the pool was used while closed by: %v", misuse)
		}
	})
}

// detachedWorker is a fakeWorker whose Stop returns at once and leaves the
// winding down to Run, as a component does when canceling the Run context is
// all its shutdown needs.
type detachedWorker struct{ *fakeWorker }

func (w detachedWorker) Stop(context.Context) error {
	w.tr.add("stop worker")
	return nil
}

func TestShutdownWaitsForRunBeforeStoppingWhatItUses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tr := &trace{}
		pool := &sharedResource{tr: tr}
		worker := newFakeWorker(tr, pool)
		worker.finish = 3 * time.Second
		m := lifecycle.NewManager(lifecycle.WithLogger(quietLogger()))
		m.Add(stageResources, pool)
		m.Add(stageWorkers, detachedWorker{worker})
		if err := m.Start(t.Context()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		time.Sleep(time.Minute)
		began := time.Now()

		if err := m.Stop(t.Context()); err != nil {
			t.Fatalf("Stop: %v", err)
		}

		want := []string{"stop worker", "worker finished", "stop pool"}
		if got := tr.only("stop", "worker finished"); !slices.Equal(got, want) {
			t.Errorf("got %v; want %v: the pool must outlive the worker's Run", got, want)
		}
		if misuse := pool.usedWhileClosed(); len(misuse) != 0 {
			t.Errorf("the pool was used while closed by: %v", misuse)
		}
		if took := time.Since(began); took != 3*time.Second {
			t.Errorf("Stop took %v; want the 3s the worker needed to finish", took)
		}
	})
}

func TestShutdownDoesNotWaitForeverForARunThatIgnoresCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tr := &trace{}
		pool := &sharedResource{tr: tr}
		release := make(chan struct{})
		stubborn := &runner{recorder: (&harness{}).comp("stubborn")}
		stubborn.run = func(context.Context) error {
			<-release // never looks at its context
			return nil
		}
		m := lifecycle.NewManager(lifecycle.WithLogger(quietLogger()), lifecycle.WithStopTimeout(10*time.Second))
		m.Add(stageResources, pool)
		m.Add(stageWorkers, stubborn)
		if err := m.Start(t.Context()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		began := time.Now()

		err := m.Stop(t.Context())

		if want := "lifecycle: stubborn: Run did not return within 10s after Stop"; err == nil || err.Error() != want {
			t.Errorf("Stop returned %v; want %q", err, want)
		}
		if took := time.Since(began); took != 10*time.Second {
			t.Errorf("Stop took %v; want the 10s of the stop timeout", took)
		}
		// Giving up on the worker is not a reason to leave the pool open.
		if got := tr.only("stop pool"); len(got) != 1 {
			t.Errorf("the pool was stopped %d times; want once", len(got))
		}
		close(release)
	})
}

// failingOnExit is a fakeServer whose Run fails while it shuts down, as a
// server does when the last flush of what it buffered does not go through.
type failingOnExit struct {
	*fakeServer
	err error
}

func (s failingOnExit) Run(context.Context) error {
	defer close(s.exited)
	select {
	case err := <-s.listenErr:
		return err
	case <-s.quit:
		return s.err
	}
}

func TestShutdownReturnsARunErrorThatArrivesAfterItBegan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet()
		errFlush := errors.New("flush access log: disk full")
		m := lifecycle.NewManager(lifecycle.WithLogger(quietLogger()))
		m.Add(stageResources, f.pool)
		m.Add(stageWorkers, f.worker)
		m.Add(stageServers, failingOnExit{f.public, errFlush})
		signal, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Minute, cancel)

		if err := m.Start(signal); err != nil {
			t.Fatalf("Start: %v", err)
		}
		if err := m.Wait(signal); err != nil {
			t.Fatalf("Wait: %v; nothing failed before the signal", err)
		}
		err := m.Stop(t.Context())

		if !errors.Is(err, errFlush) {
			t.Fatalf("Stop returned %v; want the error Run returned while shutting down", err)
		}
		// The worker's Run returns its canceled context, which is how a Run
		// is supposed to end and not an error.
		if want := "lifecycle: public: flush access log: disk full"; err.Error() != want {
			t.Errorf("error = %q; want %q and nothing else", err, want)
		}
		if got, want := f.tr.only("stop"), []string{"stop public", "stop worker", "stop pool"}; !slices.Equal(got, want) {
			t.Errorf("stop order = %v; want %v: a failed Run does not keep the rest from stopping", got, want)
		}
	})
}

func TestShutdownDoesNotRepeatTheErrorWaitReturned(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet()
		errListen := errors.New("listener closed")
		time.AfterFunc(time.Second, func() { f.public.listenErr <- errListen })

		if err := f.manager.Start(t.Context()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		runErr := f.manager.Wait(t.Context())
		if !errors.Is(runErr, errListen) {
			t.Fatalf("Wait returned %v; want the listener's error", runErr)
		}
		if err := f.manager.Stop(t.Context()); err != nil {
			t.Errorf("Stop returned %v; the only error was already returned by Wait", err)
		}
		f.assertAllExited(t)
	})
}

func TestShutdownReturnsTheSecondOfTwoRunErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet()
		errPublic := errors.New("public listener closed")
		errAdmin := errors.New("admin listener closed")
		time.AfterFunc(time.Second, func() {
			f.public.listenErr <- errPublic
			f.admin.listenErr <- errAdmin
		})

		err := f.serve(t.Context(), t.Context())

		// Which of the two Wait returns is not fixed; neither may be lost,
		// and neither may appear twice.
		for _, want := range []error{errPublic, errAdmin} {
			if !errors.Is(err, want) {
				t.Errorf("serve returned %v; errors.Is does not find %q", err, want)
			}
		}
		if n := strings.Count(err.Error(), "\n") + 1; n != 2 {
			t.Errorf("serve returned %d errors, want 2:\n%v", n, err)
		}
		f.assertAllExited(t)
	})
}

func TestShutdownReturnsARunErrorNobodyWaitedFor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFleet()
		errListen := errors.New("listener closed")
		if err := f.manager.Start(t.Context()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		f.public.listenErr <- errListen
		time.Sleep(time.Second)

		// A program that stops on its own schedule, without calling Wait.
		err := f.manager.Stop(t.Context())

		if want := "lifecycle: public: listener closed"; err == nil || err.Error() != want {
			t.Errorf("Stop returned %v; want %q", err, want)
		}
		f.assertAllExited(t)
	})
}

func TestShutdownOutOfTimeStillReturnsTheErrorOfARunThatIsBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The Manager finds the Run returned and the overall deadline passed
		// at the same moment. Which one it sees must not be left to chance,
		// so the same shutdown is run many times.
		for range 50 {
			f := newFleet()
			f.public.drain = time.Hour // Stop uses up the whole deadline
			errFlush := errors.New("flush access log: disk full")
			m := lifecycle.NewManager(lifecycle.WithLogger(quietLogger()))
			m.Add(stageResources, f.pool)
			m.Add(stageServers, failingOnExit{f.public, errFlush})
			if err := m.Start(t.Context()); err != nil {
				t.Fatalf("Start: %v", err)
			}
			stop, cancel := context.WithTimeout(t.Context(), 5*time.Second)

			err := m.Stop(stop)
			cancel()

			if !errors.Is(err, errFlush) {
				t.Fatalf("Stop returned %v; want the error Run returned, which was back long before the deadline", err)
			}
			if late := "lifecycle: public: context deadline exceeded"; strings.Contains(err.Error(), late) {
				t.Fatalf("Stop returned %v; the Run had returned, so it is not late", err)
			}
			if stopErr := "lifecycle: stop public: context deadline exceeded"; !strings.Contains(err.Error(), stopErr) {
				t.Fatalf("Stop returned %v; want it to contain %q", err, stopErr)
			}
		}
	})
}
