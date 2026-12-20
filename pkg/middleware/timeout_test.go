package middleware_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/guilhermebr/gox/pkg/middleware"
)

// A handler below Timeout may replace the request it was given in place
// (`*r = *r.WithContext(...)`), as a request validator does to attach the
// route it matched. Timeout answers for the handler while it is still
// running, so it must not read the request the handler writes to: run with
// -race, this fails when the two share one.
func TestTimeoutAnswersWithoutReadingTheRequestTheHandlerOwns(t *testing.T) {
	type key struct{}

	cases := []struct {
		name    string
		timeout time.Duration
		// gone cancels the client's context once the handler is running.
		gone       bool
		wantStatus int
		wantCode   string
	}{
		{name: "the deadline passes", timeout: 20 * time.Millisecond, wantStatus: http.StatusGatewayTimeout, wantCode: "deadline_exceeded"},
		{name: "the client goes away", timeout: time.Minute, gone: true, wantStatus: 499, wantCode: "canceled"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			started := make(chan struct{})
			release := make(chan struct{})
			exited := make(chan struct{})
			h := middleware.Timeout(tc.timeout)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				defer close(exited)
				base := r.Context()
				close(started)
				// Keeps writing after the context is done: a handler notices
				// cancellation only at its next check.
				for i := 0; ; i++ {
					select {
					case <-release:
						return
					default:
						*r = *r.WithContext(context.WithValue(base, key{}, i))
					}
				}
			}))

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.gone {
				go func() {
					<-started
					cancel()
				}()
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/slow", nil).WithContext(ctx))
			close(release)
			<-exited

			if rec.Code != tc.wantStatus {
				t.Fatalf("code = %d, want %d; body = %s", rec.Code, tc.wantStatus, rec.Body)
			}
			if env := envelope(t, rec); env.Code != tc.wantCode {
				t.Fatalf("envelope code = %q, want %q", env.Code, tc.wantCode)
			}
		})
	}
}
