package middleware_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"github.com/guilhermebr/gox/pkg/errors"
	"github.com/guilhermebr/gox/pkg/log"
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

// interim is a 1xx response the client received before the final one.
type interim struct {
	code   int
	header http.Header
}

// get requests url from a real server, because httptest.ResponseRecorder
// takes a 1xx for the final status, and returns the 1xx responses received
// on the way to the final one.
func get(t *testing.T, url string) (resp *http.Response, body string, interims []interim) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		Got1xxResponse: func(code int, header textproto.MIMEHeader) error {
			interims = append(interims, interim{code: code, header: http.Header(header).Clone()})
			return nil
		},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusSwitchingProtocols {
		return resp, "", interims // the body is the open connection
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp, string(b), interims
}

const preload = "</app.css>; rel=preload; as=style"

// A 1xx precedes the final response, it never is one: Timeout forwards it at
// once and still answers with the status that follows.
func TestTimeoutForwardsInformationalResponses(t *testing.T) {
	earlyHints := func(w http.ResponseWriter) {
		w.Header().Set("Link", preload)
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Del("Link")
	}
	cases := []struct {
		name       string
		timeout    time.Duration
		handler    http.HandlerFunc
		wantStatus int
		wantBody   string
		want1xx    []int
	}{
		{
			name:    "103 then 422",
			timeout: time.Minute,
			handler: func(w http.ResponseWriter, _ *http.Request) {
				earlyHints(w)
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte("no"))
			},
			wantStatus: http.StatusUnprocessableEntity,
			wantBody:   "no",
			want1xx:    []int{103},
		},
		{
			name:    "103 then a body with no explicit status",
			timeout: time.Minute,
			handler: func(w http.ResponseWriter, _ *http.Request) {
				earlyHints(w)
				_, _ = w.Write([]byte("hello"))
			},
			wantStatus: http.StatusOK,
			wantBody:   "hello",
			want1xx:    []int{103},
		},
		{
			name:    "103 then nothing",
			timeout: time.Minute,
			handler: func(w http.ResponseWriter, _ *http.Request) {
				earlyHints(w)
			},
			wantStatus: http.StatusOK,
			want1xx:    []int{103},
		},
		{
			name:    "103 then the deadline",
			timeout: 50 * time.Millisecond,
			handler: func(w http.ResponseWriter, r *http.Request) {
				earlyHints(w)
				<-r.Context().Done()
			},
			wantStatus: http.StatusGatewayTimeout,
			wantBody:   `"code":"deadline_exceeded"`,
			want1xx:    []int{103},
		},
		{
			name:    "several 1xx then 201",
			timeout: time.Minute,
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusProcessing)
				earlyHints(w)
				w.WriteHeader(http.StatusCreated)
			},
			wantStatus: http.StatusCreated,
			want1xx:    []int{102, 103},
		},
		{
			name:    "103 after the final status is ignored",
			timeout: time.Minute,
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusAccepted)
				earlyHints(w)
			},
			wantStatus: http.StatusAccepted,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(middleware.Chain(middleware.RequestID(), middleware.Timeout(tc.timeout))(tc.handler))
			defer srv.Close()

			resp, body, interims := get(t, srv.URL)
			if resp.StatusCode != tc.wantStatus || !strings.Contains(body, tc.wantBody) {
				t.Errorf("final response = %d %q, want %d with %q", resp.StatusCode, body, tc.wantStatus, tc.wantBody)
			}
			if link := resp.Header.Get("Link"); link != "" {
				t.Errorf("the final response carries a header only the 103 had: Link = %q", link)
			}
			if resp.Header.Get(middleware.HeaderRequestID) == "" {
				t.Error("the final response lost a header set outside Timeout")
			}
			if len(interims) != len(tc.want1xx) {
				t.Fatalf("1xx responses = %+v, want %v", interims, tc.want1xx)
			}
			for i, got := range interims {
				if got.code != tc.want1xx[i] {
					t.Errorf("1xx response %d = %d, want %d", i, got.code, tc.want1xx[i])
				}
				if got.code == http.StatusEarlyHints && got.header.Get("Link") != preload {
					t.Errorf("103 Link = %q, want %q", got.header.Get("Link"), preload)
				}
			}
		})
	}
}

// Forwarding a 1xx buys nothing if it waits for the buffered response.
func TestTimeoutForwardsInformationalResponsesBeforeTheHandlerReturns(t *testing.T) {
	received := make(chan struct{})
	srv := httptest.NewServer(middleware.Timeout(2 * time.Second)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		select {
		case <-received:
		case <-r.Context().Done():
		}
	})))
	defer srv.Close()

	ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
		Got1xxResponse: func(int, textproto.MIMEHeader) error {
			close(received)
			return nil
		},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200: the 103 did not arrive while the handler ran", resp.StatusCode)
	}
}

// Once the deadline is answered the underlying writer belongs to net/http
// again, so a handler still running must not reach it with a 1xx. The race
// detector sees it if it does.
func TestTimeoutDropsAnInformationalResponseAfterTheDeadline(t *testing.T) {
	answered := make(chan struct{})
	exited := make(chan struct{})
	h := middleware.Timeout(20 * time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		defer close(exited)
		<-answered
		w.Header().Set("Link", preload)
		w.WriteHeader(http.StatusEarlyHints)
	}))
	w := &countingWriter{ResponseRecorder: httptest.NewRecorder()}
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/slow", nil))
	close(answered)
	<-exited

	if len(w.codes) != 1 || w.codes[0] != http.StatusGatewayTimeout {
		t.Fatalf("statuses written = %v, want only 504", w.codes)
	}
	if link := w.Header().Get("Link"); link != "" {
		t.Fatalf("a late 103 changed the header of the answered response: Link = %q", link)
	}
}

// countingWriter records every status written to it.
type countingWriter struct {
	*httptest.ResponseRecorder
	codes []int
}

func (w *countingWriter) WriteHeader(code int) {
	w.codes = append(w.codes, code)
	w.ResponseRecorder.WriteHeader(code)
}

// 101 hands the connection over, which a buffered response cannot do. The
// client gets a plain 500 and the log names the fix.
func TestTimeoutAnswersASwitchOfProtocolsWith500(t *testing.T) {
	var logs bytes.Buffer
	withLogger := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(log.WithContext(r.Context(), slog.New(slog.NewJSONHandler(&logs, nil)))))
		})
	}
	h := middleware.Chain(withLogger, middleware.Timeout(time.Minute))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Upgrade", "websocket")
		w.Header().Set("Connection", "Upgrade")
		w.WriteHeader(http.StatusSwitchingProtocols)
		_, _ = w.Write([]byte("frames"))
	}))
	srv := httptest.NewServer(h)
	defer srv.Close()
	resp, body, _ := get(t, srv.URL)
	srv.Close() // waits for the handler, so logs is safe to read

	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d body = %q, want 500", resp.StatusCode, body)
	}
	var env errors.Envelope
	if err := json.Unmarshal([]byte(body), &env); err != nil || env.Code != "internal" || env.Message != "internal error" {
		t.Fatalf("body = %q (%v), want the internal error envelope alone", body, err)
	}
	if got := resp.Header.Get("Upgrade"); got != "" {
		t.Fatalf("Upgrade = %q on a 500", got)
	}
	if !strings.Contains(logs.String(), "middleware.Streaming") {
		t.Fatalf("the log must name the fix: %s", logs.String())
	}
}
