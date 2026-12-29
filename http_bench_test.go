package gox_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/guilhermebr/gox"
	"github.com/guilhermebr/gox/pkg/httpserver"
	"github.com/guilhermebr/gox/pkg/log"
)

// The benchmarks serve requests in process: they measure gox, not net/http's
// connection handling or the loopback. docs/benchmarks.md says how to run
// and compare them.

// benchWriter is a ResponseWriter that counts what it is given. It is reused
// between requests, so its own allocations stay out of the results.
type benchWriter struct {
	h      http.Header
	status int
	bytes  int
}

func (w *benchWriter) Header() http.Header { return w.h }

func (w *benchWriter) WriteHeader(code int) { w.status = code }

func (w *benchWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	w.bytes += len(p)
	return len(p), nil
}

// SetWriteDeadline is what middleware.Timeout reaches on a real connection.
func (w *benchWriter) SetWriteDeadline(time.Time) error { return nil }

func (w *benchWriter) reset() {
	clear(w.h)
	w.status, w.bytes = 0, 0
}

// benchTarget is a route table served bare and behind gox's chain.
type benchTarget struct {
	name    string
	handler http.Handler
}

// benchTargets registers handler for GET /bench on a plain ServeMux
// ("chain=off") and on an app with the default chain ("chain=on"): JSON
// access log to io.Discard, metrics collected, traces not exported, a 30s
// request timeout.
func benchTargets(b *testing.B, handler http.HandlerFunc) []benchTarget {
	b.Helper()
	a := benchApp(b)
	a.HandleFunc("GET /bench", handler)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /bench", handler)
	return []benchTarget{{"chain=off", mux}, {"chain=on", a.Handler()}}
}

// benchApp is an app with the default chain that logs to io.Discard.
func benchApp(b *testing.B) *gox.App {
	b.Helper()
	setArgs(b)
	logger, err := log.New(log.Config{Level: "info", Format: "json"}, log.WithWriter(io.Discard))
	if err != nil {
		b.Fatal(err)
	}
	a, err := gox.New("bench", gox.WithoutAdminServer(), gox.WithLogger(logger), gox.HTTP())
	if err != nil {
		b.Fatal(err)
	}
	return a
}

// benchRequest returns the request net/http would hand to the chain: the
// server is in its context, so Timeout tracks the write deadline.
func benchRequest() *http.Request {
	return benchRequestFor(http.MethodGet, "/bench")
}

func benchRequestFor(method, path string) *http.Request {
	srv := &http.Server{WriteTimeout: 30 * time.Second, ReadHeaderTimeout: 10 * time.Second}
	ctx := context.WithValue(context.Background(), http.ServerContextKey, srv)
	return httptest.NewRequest(method, path, nil).WithContext(ctx)
}

// serveParallel serves the request from GOMAXPROCS goroutines and fails if a
// response is not a 200 of want bytes.
func serveParallel(b *testing.B, h http.Handler, want int) {
	b.Helper()
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		r := benchRequest()
		w := &benchWriter{h: make(http.Header)}
		for pb.Next() {
			w.reset()
			h.ServeHTTP(w, r)
			if w.status != http.StatusOK || w.bytes != want {
				b.Errorf("response = %d with %d bytes, want 200 with %d", w.status, w.bytes, want)
				return
			}
		}
	})
}

// BenchmarkHTTPChain is the cost of the default middleware chain on the
// smallest responses, where it weighs most.
func BenchmarkHTTPChain(b *testing.B) {
	type invoice struct {
		ID     string `json:"id"`
		Status string `json:"status"`
		Cents  int64  `json:"cents"`
	}
	const invoiceJSON = `{"id":"inv_1","status":"paid","cents":1250}` + "\n"
	cases := []struct {
		name    string
		handler http.HandlerFunc
		want    int
	}{
		{"empty", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }, 0},
		{"json", func(w http.ResponseWriter, _ *http.Request) {
			_ = gox.JSON(w, http.StatusOK, invoice{ID: "inv_1", Status: "paid", Cents: 1250})
		}, len(invoiceJSON)},
	}
	for _, c := range cases {
		for _, target := range benchTargets(b, c.handler) {
			b.Run("handler="+c.name+"/"+target.name, func(b *testing.B) {
				serveParallel(b, target.handler, c.want)
			})
		}
	}
}

// BenchmarkHTTPUnmatched is the cost of a request no route answers, which is
// what a scanner sends: a 404 for an unknown path and a 405 for a known path
// with the wrong method. "mux" is a plain ServeMux, which answers in plain
// text and is the floor net/http sets; "envelope" adds httpserver.Handler,
// which renders the error envelope; "chain=on" is the default chain.
func BenchmarkHTTPUnmatched(b *testing.B) {
	routes := []string{
		"GET /inboxes", "POST /inboxes", "GET /inboxes/{id}", "DELETE /inboxes/{id}",
		"GET /inboxes/{id}/emails", "GET /inboxes/{id}/emails/{email}", "GET /webhooks", "POST /webhooks",
	}
	ok := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }
	a := benchApp(b)
	mux := http.NewServeMux()
	for _, route := range routes {
		a.HandleFunc(route, ok)
		mux.HandleFunc(route, ok)
	}
	targets := []benchTarget{{"mux", mux}, {"envelope", httpserver.Handler(mux)}, {"chain=on", a.Handler()}}
	requests := []struct {
		method, path string
		status       int
	}{
		{http.MethodGet, "/inboxes/42/attachments/7", http.StatusNotFound},
		{http.MethodPut, "/inboxes/42/emails/7", http.StatusMethodNotAllowed},
	}
	for _, req := range requests {
		for _, target := range targets {
			b.Run(fmt.Sprintf("status=%d/%s", req.status, target.name), func(b *testing.B) {
				b.ReportAllocs()
				b.RunParallel(func(pb *testing.PB) {
					r := benchRequestFor(req.method, req.path)
					w := &benchWriter{h: make(http.Header)}
					for pb.Next() {
						w.reset()
						target.handler.ServeHTTP(w, r)
						if w.status != req.status {
							b.Errorf("status = %d, want %d", w.status, req.status)
							return
						}
					}
				})
			})
		}
	}
}

// benchBodies are the response sizes measured with the request timeout on.
var benchBodies = []struct {
	name string
	size int
}{
	{"1KiB", 1 << 10},
	{"100KiB", 100 << 10},
	{"1MiB", 1 << 20},
}

// BenchmarkHTTPResponse is the cost of a response body with the request
// timeout on, which buffers the body until the handler returns. A handler
// writes it in one call, as gox.JSON does, or in 32 KiB pieces, as io.Copy
// does.
func BenchmarkHTTPResponse(b *testing.B) {
	const piece = 32 << 10
	for _, body := range benchBodies {
		data := bytes.Repeat([]byte("x"), body.size)
		writes := []struct {
			name    string
			handler http.HandlerFunc
		}{
			{"once", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(data) }},
			{"32KiB", func(w http.ResponseWriter, _ *http.Request) {
				for p := data; len(p) > 0; {
					n := min(piece, len(p))
					_, _ = w.Write(p[:n])
					p = p[n:]
				}
			}},
		}
		for _, wr := range writes {
			if wr.name != "once" && body.size <= piece {
				continue // a single write either way
			}
			for _, target := range benchTargets(b, wr.handler) {
				b.Run("body="+body.name+"/write="+wr.name+"/"+target.name, func(b *testing.B) {
					serveParallel(b, target.handler, body.size)
				})
			}
		}
	}
}

// BenchmarkHTTPBufferedMemory is the live heap held by 100 responses that
// are all written and not yet sent, the worst moment of a burst. Each
// iteration forces two collections, so ns/op is left out.
func BenchmarkHTTPBufferedMemory(b *testing.B) {
	const inFlight = 100
	for _, body := range benchBodies {
		data := bytes.Repeat([]byte("x"), body.size)
		var written sync.WaitGroup
		var release chan struct{}
		targets := benchTargets(b, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(data)
			written.Done()
			<-release
		})
		for _, target := range targets {
			b.Run(fmt.Sprintf("body=%s/inflight=%d/%s", body.name, inFlight, target.name), func(b *testing.B) {
				var held int64
				for b.Loop() {
					release = make(chan struct{})
					before := liveHeap()
					written.Add(inFlight)
					var served sync.WaitGroup
					for range inFlight {
						served.Go(func() {
							target.handler.ServeHTTP(&benchWriter{h: make(http.Header)}, benchRequest())
						})
					}
					written.Wait()
					held += liveHeap() - before
					close(release)
					served.Wait()
				}
				b.ReportMetric(float64(held)/float64(b.N)/inFlight, "heap-B/response")
				b.ReportMetric(0, "ns/op")
			})
		}
	}
}

// liveHeap returns the bytes still reachable after a collection.
func liveHeap() int64 {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}
