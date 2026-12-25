package middleware_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/guilhermebr/gox/pkg/middleware"
)

// Every response a handler finishes within the request timeout reaches the
// client, even when the server's write deadline passed while it ran.
func TestTimeoutLeavesTimeToWriteAResponseFinishedAfterTheWriteDeadline(t *testing.T) {
	const write, work = 50 * time.Millisecond, 150 * time.Millisecond
	for name, tc := range map[string]struct {
		handler  http.HandlerFunc
		status   int
		body     string
		interims int
	}{
		"success": {
			handler: func(w http.ResponseWriter, _ *http.Request) {
				time.Sleep(work)
				_, _ = io.WriteString(w, "done")
			},
			status: http.StatusOK, body: "done",
		},
		"early hints": {
			handler: func(w http.ResponseWriter, _ *http.Request) {
				time.Sleep(work)
				w.WriteHeader(http.StatusEarlyHints)
				_, _ = io.WriteString(w, "done")
			},
			status: http.StatusOK, body: "done", interims: 1,
		},
		"panic": {
			handler: func(http.ResponseWriter, *http.Request) {
				time.Sleep(work)
				panic("boom")
			},
			status: http.StatusInternalServerError,
		},
	} {
		t.Run(name, func(t *testing.T) {
			chain := middleware.Chain(middleware.Recovery(slog.New(slog.DiscardHandler)), middleware.Timeout(10*time.Second))
			srv := httptest.NewUnstartedServer(chain(tc.handler))
			srv.Config.WriteTimeout = write
			srv.Start()
			defer srv.Close()

			resp, body, interims := get(t, srv.URL)
			if resp.StatusCode != tc.status || (tc.body != "" && body != tc.body) || len(interims) != tc.interims {
				t.Errorf("got %d %q and %d interim responses, want %d %q and %d", resp.StatusCode, body, len(interims), tc.status, tc.body, tc.interims)
			}
		})
	}
}

// deadlineWriter records the write deadlines set on it.
type deadlineWriter struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
}

func (w *deadlineWriter) SetWriteDeadline(t time.Time) error {
	w.deadlines = append(w.deadlines, t)
	return nil
}

// Timeout only ever extends a write deadline that is about to cut the
// response: it adds none to a server that has none, and shortens none.
func TestTimeoutExtendsOnlyAWriteDeadlineThatIsTooClose(t *testing.T) {
	const timeout = 20 * time.Millisecond
	for name, tc := range map[string]struct {
		server *http.Server
		want   time.Duration // from the answer; 0 leaves the deadline alone
	}{
		"no server in the context":   {server: nil},
		"no write timeout":           {server: &http.Server{}},
		"far write timeout":          {server: &http.Server{WriteTimeout: time.Minute}},
		"close write timeout":        {server: &http.Server{WriteTimeout: 5 * time.Second}, want: 5 * time.Second},
		"write timeout of a second":  {server: &http.Server{WriteTimeout: time.Second}, want: time.Second},
		"write timeout already past": {server: &http.Server{WriteTimeout: 10 * time.Millisecond}, want: 10 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			if tc.server != nil {
				r = r.WithContext(context.WithValue(r.Context(), http.ServerContextKey, tc.server))
			}
			w := &deadlineWriter{ResponseRecorder: httptest.NewRecorder()}
			release := make(chan struct{})
			defer close(release)
			start := time.Now()
			middleware.Timeout(timeout)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release })).ServeHTTP(w, r)
			end := time.Now()

			if w.Code != http.StatusGatewayTimeout {
				t.Fatalf("status = %d, want 504", w.Code)
			}
			if tc.want == 0 {
				if len(w.deadlines) != 0 {
					t.Fatalf("deadlines = %v, want the server's left alone", w.deadlines)
				}
				return
			}
			if len(w.deadlines) != 1 {
				t.Fatalf("deadlines = %v, want one", w.deadlines)
			}
			if got := w.deadlines[0]; got.Before(start.Add(timeout+tc.want)) || got.After(end.Add(tc.want)) {
				t.Errorf("deadline is %v after the request, want %v after the answer", got.Sub(start), tc.want)
			}
		})
	}
}
