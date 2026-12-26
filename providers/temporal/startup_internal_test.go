package temporal

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"
)

type fakeClient struct {
	client.Client
	calls     *[]string
	healthErr error
}

func (c *fakeClient) CheckHealth(context.Context, *client.CheckHealthRequest) (*client.CheckHealthResponse, error) {
	return &client.CheckHealthResponse{}, c.healthErr
}

func (c *fakeClient) Close() { *c.calls = append(*c.calls, "close client") }

type fakeWorker struct {
	worker.Worker
	calls    *[]string
	queue    string
	startErr error
	onStop   func()
}

func (w *fakeWorker) Start() error {
	*w.calls = append(*w.calls, "start "+w.queue)
	return w.startErr
}

func (w *fakeWorker) Stop() {
	if w.onStop != nil {
		w.onStop()
	}
	*w.calls = append(*w.calls, "stop "+w.queue)
}

// newFakeComponent has one worker for each of the queues a, b, c and d; the
// one for failing, if any, does not start.
func newFakeComponent(work bool, healthErr error, failing string, startErr error) (*component, *[]string) {
	calls := &[]string{}
	f := &feature{
		cfg:     &Config{Address: "temporal.example:7233", ConnectTimeout: time.Second, Work: work},
		client:  &fakeClient{calls: calls, healthErr: healthErr},
		workers: map[string]worker.Worker{},
	}
	for _, queue := range []string{"a", "b", "c", "d"} {
		w := &fakeWorker{calls: calls, queue: queue}
		if queue == failing {
			w.startErr = startErr
		}
		f.workers[queue] = w
		f.order = append(f.order, queue)
	}
	return &component{f: f}, calls
}

func assertCalls(t *testing.T, got *[]string, want ...string) {
	t.Helper()
	if !slices.Equal(*got, want) {
		t.Errorf("calls = %q, want %q", *got, want)
	}
}

func TestFailedHealthCheckClosesTheClient(t *testing.T) {
	cause := errors.New("connection refused")
	for _, work := range []bool{true, false} {
		c, calls := newFakeComponent(work, cause, "", nil)
		err := c.Start(t.Context())
		if !errors.Is(err, cause) || !strings.Contains(err.Error(), "temporal.example:7233 is not reachable") {
			t.Errorf("Start = %v", err)
		}
		assertCalls(t, calls, "close client")
	}
}

// A worker whose Start fails can already be polling: the SDK starts its
// workflow and activity pollers before the steps that can still fail.
func TestFailedWorkerStopsTheOnesBeforeItAndClosesTheClient(t *testing.T) {
	cause := errors.New("no such namespace")
	c, calls := newFakeComponent(true, nil, "c", cause)
	err := c.Start(t.Context())
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), `start worker "c"`) {
		t.Errorf("Start = %v, want the cause and the task queue", err)
	}
	assertCalls(t, calls, "start a", "start b", "start c", "stop c", "stop b", "stop a", "close client")
}

// An activity that is draining may still call Worker, which takes the lock.
func TestFailedStartDrainsWorkersWithoutHoldingTheLock(t *testing.T) {
	c, _ := newFakeComponent(true, nil, "b", errors.New("boom"))
	free := false
	c.f.workers["a"].(*fakeWorker).onStop = func() {
		if free = c.f.mu.TryLock(); free {
			c.f.mu.Unlock()
		}
	}
	if err := c.Start(t.Context()); err == nil {
		t.Fatal("Start must fail")
	}
	if !free {
		t.Error("the feature lock was held, or the worker was never stopped")
	}
}

func TestStopStopsWorkersInReverseAndThenClosesTheClient(t *testing.T) {
	c, calls := newFakeComponent(true, nil, "", nil)
	if err := c.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, calls, "start a", "start b", "start c", "start d")
	*calls = nil
	if err := c.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, calls, "stop d", "stop c", "stop b", "stop a", "close client")
}

func TestWithoutWorkNoWorkerIsStartedOrStopped(t *testing.T) {
	c, calls := newFakeComponent(false, nil, "", nil)
	if err := c.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := c.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, calls, "close client")
}
