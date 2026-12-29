package gox_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/guilhermebr/gox"
	"github.com/guilhermebr/gox/pkg/log"
	"github.com/guilhermebr/gox/pkg/middleware"
)

// runHTTP builds an app with gox.HTTP() on a free port, wires routes with
// setup, runs it, and returns the base URL and a stop function.
func runHTTP(t *testing.T, setup func(a *gox.App), httpOpts []gox.HTTPOption, opts ...gox.Option) (url string, stop func()) {
	t.Helper()
	setArgs(t)
	addr := freeAddr(t)
	t.Setenv("BILLING_HTTP_ADDR", addr)

	a, err := gox.New("billing", append(base(gox.HTTP(httpOpts...), gox.WithVersion("1.2.3")), opts...)...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if setup != nil {
		setup(a)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.RunContext(ctx) }()
	waitFor(t, func() bool { return a.Health().IsReady() })
	return "http://" + addr, func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("RunContext = %v", err)
		}
	}
}

func do(t *testing.T, method, url string, body io.Reader, headers ...string) (*http.Response, []byte) {
	t.Helper()
	req, _ := http.NewRequest(method, url, body)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp, b
}

func TestHTTPServesRoutesHealthAndEnvelopes(t *testing.T) {
	base, stop := runHTTP(t, func(a *gox.App) {
		a.HandleFunc("GET /hello/{name}", func(w http.ResponseWriter, r *http.Request) {
			_ = gox.JSON(w, http.StatusOK, map[string]string{"hello": r.PathValue("name")})
		})
		a.HandleFunc("GET /missing", func(w http.ResponseWriter, r *http.Request) {
			gox.Error(w, r, gox.NotFound("invoice %s", "inv_1"))
		})
	}, nil)
	defer stop()

	resp, body := do(t, http.MethodGet, base+"/hello/ana", nil)
	if resp.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != `{"hello":"ana"}` {
		t.Fatalf("hello = %d %s", resp.StatusCode, body)
	}
	if resp.Header.Get("X-Request-ID") == "" {
		t.Fatal("responses must carry X-Request-ID")
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("security headers missing")
	}

	resp, body = do(t, http.MethodGet, base+"/missing", nil, "X-Request-ID", "client-1")
	var env map[string]any
	_ = json.Unmarshal(body, &env)
	if resp.StatusCode != http.StatusNotFound || env["code"] != "not_found" || env["request_id"] != "client-1" {
		t.Fatalf("missing = %d %s", resp.StatusCode, body)
	}

	resp, body = do(t, http.MethodGet, base+"/nope", nil)
	_ = json.Unmarshal(body, &env)
	if resp.StatusCode != http.StatusNotFound || env["code"] != "not_found" {
		t.Fatalf("unmatched route = %d %s; want the envelope, not net/http's text", resp.StatusCode, body)
	}

	for _, p := range []string{"/healthz", "/readyz"} {
		if resp, _ := do(t, http.MethodGet, base+p, nil); resp.StatusCode != http.StatusOK {
			t.Errorf("%s on the public port = %d", p, resp.StatusCode)
		}
	}
}

func TestHTTPAppliesErrorMappersAndUserMiddlewareAndAuth(t *testing.T) {
	errNoRows := errors.New("no rows")
	mapper := func(err error) error {
		if errors.Is(err, errNoRows) {
			return gox.WrapError(err, gox.CodeNotFound, "not found")
		}
		return err
	}
	stamp := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Stamp", "yes")
			next.ServeHTTP(w, r)
		})
	}
	auth := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") == "" && !strings.HasPrefix(r.URL.Path, "/health") && r.URL.Path != "/readyz" {
				gox.Error(w, r, gox.Unauthenticated("missing token"))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	base, stop := runHTTP(t, func(a *gox.App) {
		a.HandleFunc("GET /row", func(w http.ResponseWriter, r *http.Request) {
			gox.Error(w, r, errNoRows)
		})
	}, nil, gox.WithErrorMapper(mapper), gox.WithMiddleware(stamp), gox.WithAuth(auth))
	defer stop()

	resp, body := do(t, http.MethodGet, base+"/row", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("without token = %d %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `"code":"unauthenticated"`) {
		t.Fatalf("auth rejection must use the envelope: %s", body)
	}

	resp, body = do(t, http.MethodGet, base+"/row", nil, "Authorization", "Bearer x")
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(body), `"code":"not_found"`) {
		t.Fatalf("mapped error = %d %s", resp.StatusCode, body)
	}
	if resp.Header.Get("X-Stamp") != "yes" {
		t.Fatal("user middleware was not applied")
	}
}

func TestHTTPCORSAndBodyLimitComeFromOptionsAndConfig(t *testing.T) {
	t.Setenv("BILLING_HTTP_MAX_BODY_BYTES", "16")
	base, stop := runHTTP(t, func(a *gox.App) {
		a.HandleFunc("POST /echo", func(w http.ResponseWriter, r *http.Request) {
			var v map[string]any
			if err := gox.Decode(r, &v); err != nil {
				gox.Error(w, r, err)
				return
			}
			_ = gox.JSON(w, http.StatusOK, v)
		})
	}, []gox.HTTPOption{gox.WithCORS(gox.CORSConfig{AllowedOrigins: []string{"https://app.example.com"}})})
	defer stop()

	resp, _ := do(t, http.MethodOptions, base+"/echo", nil,
		"Origin", "https://app.example.com", "Access-Control-Request-Method", "POST")
	if resp.StatusCode != http.StatusNoContent || resp.Header.Get("Access-Control-Allow-Origin") != "https://app.example.com" {
		t.Fatalf("preflight = %d %v", resp.StatusCode, resp.Header)
	}

	resp, body := do(t, http.MethodPost, base+"/echo", strings.NewReader(`{"k":"`+strings.Repeat("v", 50)+`"}`))
	if resp.StatusCode != http.StatusRequestEntityTooLarge || !strings.Contains(string(body), "too large") {
		t.Fatalf("over-limit body = %d %s", resp.StatusCode, body)
	}

	resp, body = do(t, http.MethodPost, base+"/echo", strings.NewReader(`{"k":1}`))
	if resp.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != `{"k":1}` {
		t.Fatalf("echo = %d %s", resp.StatusCode, body)
	}
}

func TestHTTPDecodeRejectsWhateverFollowsTheJSONValue(t *testing.T) {
	t.Setenv("BILLING_HTTP_MAX_BODY_BYTES", "8")
	base, stop := runHTTP(t, func(a *gox.App) {
		a.HandleFunc("POST /", func(w http.ResponseWriter, r *http.Request) {
			var v map[string]any
			if err := gox.Decode(r, &v); err != nil {
				gox.Error(w, r, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
	}, nil)
	defer stop()

	tests := []struct {
		body string
		want int
	}{
		{`{}`, http.StatusNoContent},
		{`{}]`, http.StatusBadRequest},
		{`{}}`, http.StatusBadRequest},
		{`{} {}`, http.StatusBadRequest},
		{`{}` + strings.Repeat(" ", 6), http.StatusNoContent},
		{`{}` + strings.Repeat(" ", 7), http.StatusRequestEntityTooLarge},
		{`{"name":"test"}`, http.StatusRequestEntityTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.body, func(t *testing.T) {
			resp, body := do(t, http.MethodPost, base+"/", strings.NewReader(tt.body))
			if resp.StatusCode != tt.want {
				t.Fatalf("status = %d %s, want %d", resp.StatusCode, body, tt.want)
			}
			if tt.want != http.StatusNoContent && !strings.Contains(string(body), `"code":"invalid_argument"`) {
				t.Fatalf("rejection must use the envelope: %s", body)
			}
		})
	}
}

func TestHTTPRequestTimeoutFromConfig(t *testing.T) {
	t.Setenv("BILLING_HTTP_REQUEST_TIMEOUT", "30ms")
	base, stop := runHTTP(t, func(a *gox.App) {
		a.HandleFunc("GET /slow", func(_ http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		})
	}, nil)
	defer stop()
	resp, body := do(t, http.MethodGet, base+"/slow", nil)
	if resp.StatusCode != http.StatusGatewayTimeout || !strings.Contains(string(body), "deadline_exceeded") {
		t.Fatalf("slow = %d %s", resp.StatusCode, body)
	}
}

// The server's write deadline starts before the request timeout does, so with
// the two equal, as they are by default, it has already passed when the 504 is
// written. What counts is what the client reads: the log and the byte count
// say 504 either way.
func TestHTTPRequestTimeoutReachesTheClientWhateverTheWriteTimeout(t *testing.T) {
	for name, write := range map[string]string{
		"equal to the request timeout": "200ms",
		"shorter":                      "50ms",
		"longer":                       "10s",
		"none":                         "0s",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("BILLING_HTTP_REQUEST_TIMEOUT", "200ms")
			t.Setenv("BILLING_HTTP_WRITE_TIMEOUT", write)
			release := make(chan struct{})
			base, stop := runHTTP(t, func(a *gox.App) {
				a.HandleFunc("GET /slow", func(http.ResponseWriter, *http.Request) { <-release })
			}, nil)
			defer stop()
			defer close(release)

			resp, body := do(t, http.MethodGet, base+"/slow", nil, "X-Request-ID", "req-42")
			var env gox.Envelope
			if err := json.Unmarshal(body, &env); err != nil {
				t.Fatalf("body %q: %v", body, err)
			}
			if resp.StatusCode != http.StatusGatewayTimeout || env.Code != "deadline_exceeded" || env.RequestID != "req-42" {
				t.Errorf("slow = %d %+v, want the 504 envelope of req-42", resp.StatusCode, env)
			}
		})
	}
}

// The two hooks an app has compose at the deadline: the mapper adds the
// machine-readable reason, and the renderer, which sees the request, picks
// the language.
func TestHTTPRequestTimeoutAnswerIsTheApps(t *testing.T) {
	t.Setenv("BILLING_HTTP_REQUEST_TIMEOUT", "30ms")
	mapper := func(err error) error {
		if errors.Is(err, context.DeadlineExceeded) {
			return gox.WrapError(err, gox.CodeDeadlineExceeded, "the request took too long").WithDetail("reason", "request_timeout")
		}
		return err
	}
	translate := func(w http.ResponseWriter, r *http.Request, status int, env gox.Envelope) bool {
		if r.Header.Get("Accept-Language") != "pt-BR" || env.Details["reason"] != "request_timeout" {
			return false
		}
		env.Message = "a requisição demorou demais"
		return gox.JSON(w, status, env) == nil
	}
	release := make(chan struct{})
	base, stop := runHTTP(t, func(a *gox.App) {
		a.HandleFunc("GET /slow", func(http.ResponseWriter, *http.Request) { <-release })
	}, nil, gox.WithErrorMapper(mapper), gox.WithErrorRenderer(translate))
	defer stop()
	defer close(release)

	for lang, want := range map[string]string{"en": "the request took too long", "pt-BR": "a requisição demorou demais"} {
		resp, body := do(t, http.MethodGet, base+"/slow", nil, "Accept-Language", lang)
		var env gox.Envelope
		if err := json.Unmarshal(body, &env); err != nil {
			t.Fatalf("%s: body %q: %v", lang, body, err)
		}
		if resp.StatusCode != http.StatusGatewayTimeout || env.Code != "deadline_exceeded" || env.Message != want || env.Details["reason"] != "request_timeout" {
			t.Errorf("%s: %d %+v, want 504 with %q", lang, resp.StatusCode, env, want)
		}
	}
}

// A Streaming route outlives the request, read and write timeouts and
// flushes as it writes, in an app with no SSE hub of its own (a proxy to
// another service's stream).
func TestHTTPStreamingRouteOutlivesTheTimeoutsWithoutWithSSE(t *testing.T) {
	t.Setenv("BILLING_HTTP_REQUEST_TIMEOUT", "200ms")
	t.Setenv("BILLING_HTTP_READ_TIMEOUT", "200ms")
	t.Setenv("BILLING_HTTP_WRITE_TIMEOUT", "200ms")
	base, stop := runHTTP(t, func(a *gox.App) {
		a.Mux().Handle("GET /stream", middleware.Streaming(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rc := http.NewResponseController(w)
			for i, line := range []string{"data: 0\n\n", "data: 1\n\n"} {
				if i > 0 {
					select {
					case <-r.Context().Done(): // a read timeout cancels it
						return
					case <-time.After(2 * time.Second): // well past every timeout and the reader's wait
					}
				}
				if _, err := io.WriteString(w, line); err != nil {
					return
				}
				if err := rc.Flush(); err != nil {
					t.Errorf("flush: %v", err)
					return
				}
			}
		})))
	}, nil)
	defer stop()

	resp, err := http.Get(base + "/stream")
	if err != nil {
		t.Fatalf("GET /stream: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream = %d, want 200", resp.StatusCode)
	}
	first := make(chan string, 1)
	go func() {
		buf := make([]byte, len("data: 0\n\n"))
		n, _ := io.ReadFull(resp.Body, buf)
		first <- string(buf[:n])
	}()
	select {
	case got := <-first:
		if got != "data: 0\n\n" {
			t.Fatalf("first event = %q", got)
		}
	case <-time.After(time.Second): // a buffered stream holds it for 2s
		t.Fatal("the first event was held back: the stream is buffered")
	}
	rest, err := io.ReadAll(resp.Body)
	if err != nil || string(rest) != "data: 1\n\n" {
		t.Fatalf("rest = %q %v: the stream ended early (buffered, or cut by a timeout)", rest, err)
	}
}

// HTTP_READ_TIMEOUT still bounds the request body of a Streaming route, so a
// client cannot hold one open by trickling its body.
func TestHTTPStreamingRouteKeepsTheReadTimeoutForItsBody(t *testing.T) {
	t.Setenv("BILLING_HTTP_READ_TIMEOUT", "200ms")
	readErr := make(chan error, 1)
	base, stop := runHTTP(t, func(a *gox.App) {
		a.Mux().Handle("POST /upload", middleware.Streaming(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			_, err := io.ReadAll(r.Body)
			readErr <- err
		})))
	}, nil)
	defer stop()

	body, trickle := io.Pipe()
	go func() {
		_, _ = io.WriteString(trickle, "part")
		time.Sleep(time.Second) // well past the read timeout
		_, _ = io.WriteString(trickle, "rest")
		_ = trickle.Close()
	}()
	resp, err := http.Post(base+"/upload", "text/plain", body)
	if err == nil {
		_ = resp.Body.Close()
	}
	select {
	case err := <-readErr:
		if err == nil {
			t.Fatal("a body trickled past HTTP_READ_TIMEOUT was read in full")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the handler never finished reading the body")
	}
}

// An app's Streaming route gets its context canceled when shutdown begins,
// so an open stream does not hold Stop for the whole grace period.
func TestHTTPShutdownEndsStreamingRoutes(t *testing.T) {
	setArgs(t)
	t.Setenv("BILLING_SHUTDOWN_TIMEOUT", "1s")
	addr := freeAddr(t)
	t.Setenv("BILLING_HTTP_ADDR", addr)
	a, err := gox.New("billing", base(gox.HTTP())...)
	if err != nil {
		t.Fatal(err)
	}
	a.Mux().Handle("GET /stream", middleware.Streaming(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "data: 0\n\n")
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	})))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.RunContext(ctx) }()
	waitFor(t, func() bool { return a.Health().IsReady() })

	resp, err := http.Get("http://" + addr + "/stream")
	if err != nil {
		t.Fatalf("GET /stream: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if _, err := io.ReadFull(resp.Body, make([]byte, len("data: 0\n\n"))); err != nil {
		t.Fatalf("first event: %v", err)
	}

	began := time.Now()
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("RunContext = %v; an open stream must not fail the shutdown", err)
	}
	if d := time.Since(began); d > 2*time.Second {
		t.Fatalf("shutdown took %v; open streams must not hold the server", d)
	}
	if rest, err := io.ReadAll(resp.Body); err != nil || len(rest) != 0 {
		t.Fatalf("after shutdown: %q %v, want a clean end of stream", rest, err)
	}
}

// A client that stops reading leaves a Streaming handler blocked in Write,
// where a canceled context does not reach it: shutdown puts a deadline on the
// connection so the write fails, the handler returns and the server drains.
func TestHTTPShutdownUnblocksAStreamingWriteToAStalledClient(t *testing.T) {
	setArgs(t)
	t.Setenv("BILLING_SHUTDOWN_TIMEOUT", "6s")
	addr := freeAddr(t)
	t.Setenv("BILLING_HTTP_ADDR", addr)
	a, err := gox.New("billing", base(gox.HTTP())...)
	if err != nil {
		t.Fatal(err)
	}
	writing := make(chan struct{})
	a.Mux().Handle("GET /stream", middleware.Streaming(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// A proxy copying an upstream body: it only stops when a write fails.
		chunk := make([]byte, 64<<10)
		close(writing)
		for {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	})))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.RunContext(ctx) }()
	waitFor(t, func() bool { return a.Health().IsReady() })

	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, "GET /stream HTTP/1.1\r\nHost: billing\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	<-writing // the client never reads, so the handler ends up blocked in Write

	began := time.Now()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunContext = %v; a stalled client must not fail the shutdown", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("shutdown never returned")
	}
	if d := time.Since(began); d > 4*time.Second {
		t.Fatalf("shutdown took %v; a stalled client held the server for the grace period", d)
	}
}

func TestHTTPAccessLogCarriesRequestID(t *testing.T) {
	setArgs(t)
	addr := freeAddr(t)
	t.Setenv("BILLING_HTTP_ADDR", addr)
	var buf bytes.Buffer
	logger, _ := log.New(log.Config{Level: "info", Format: "json"}, log.WithWriter(&buf))

	a, err := gox.New("billing", gox.WithoutAdminServer(), gox.WithLogger(logger), gox.HTTP())
	if err != nil {
		t.Fatal(err)
	}
	a.HandleFunc("GET /ping", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("pong")) })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.RunContext(ctx) }()
	waitFor(t, func() bool { return a.Health().IsReady() })
	do(t, http.MethodGet, "http://"+addr+"/ping", nil, "X-Request-ID", "trace-me")
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(buf.String(), `"request_id":"trace-me"`) || !strings.Contains(buf.String(), `"route":"GET /ping"`) {
		t.Fatalf("access log missing request id or route:\n%s", buf.String())
	}
}

func TestMuxPanicsWithoutHTTPOption(t *testing.T) {
	setArgs(t)
	a, err := gox.New("billing", base()...)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		want := "gox: a.Mux called but gox.HTTP() was not passed to gox.New"
		if r := recover(); r != want {
			t.Fatalf("panic = %v, want %q", r, want)
		}
	}()
	a.Mux()
}

func TestHandlerServesTheWholeChainWithoutAPort(t *testing.T) {
	setArgs(t)
	tag := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Tagged", "yes")
			next.ServeHTTP(w, r)
		})
	}
	a, err := gox.New("billing", base(gox.HTTP(), gox.WithMiddleware(tag))...)
	if err != nil {
		t.Fatal(err)
	}
	h := a.Handler()
	// A route registered after Handler was taken is still served.
	a.HandleFunc("GET /hello/{name}", func(w http.ResponseWriter, r *http.Request) {
		_ = gox.JSON(w, http.StatusOK, map[string]string{"hello": r.PathValue("name"), "request_id": gox.RequestID(r)})
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/hello/ana", nil)
	req.Header.Set("X-Request-ID", "trace-me")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"hello":"ana","request_id":"trace-me"}` {
		t.Fatalf("hello = %d %s", rec.Code, rec.Body)
	}
	if rec.Header().Get("X-Request-ID") != "trace-me" || rec.Header().Get("X-Tagged") != "yes" {
		t.Fatalf("chain not applied: headers = %v", rec.Header())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nope", nil))
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"code":"not_found"`) {
		t.Fatalf("unmatched route = %d %s, want the envelope 404", rec.Code, rec.Body)
	}
}

func TestHandlerPanicsWithoutHTTPOption(t *testing.T) {
	setArgs(t)
	a, err := gox.New("billing", base()...)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		want := "gox: a.Handler called but gox.HTTP() was not passed to gox.New"
		if r := recover(); r != want {
			t.Fatalf("panic = %v, want %q", r, want)
		}
	}()
	a.Handler()
}

func TestHTTPClientOptionBuildsAClientWithServiceUserAgent(t *testing.T) {
	setArgs(t)
	a, err := gox.New("billing", base(gox.HTTPClient(), gox.WithVersion("1.2.3"))...)
	if err != nil {
		t.Fatal(err)
	}
	c := a.HTTPClient()
	if c == nil || c.Timeout != 30*time.Second {
		t.Fatalf("client = %+v", c)
	}
	var ua string
	srvURL, stop := runHTTP(t, func(app *gox.App) {
		app.HandleFunc("GET /ua", func(_ http.ResponseWriter, r *http.Request) { ua = r.Header.Get("User-Agent") })
	}, nil)
	defer stop()
	resp, err := c.Get(srvURL + "/ua")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if ua != "billing/1.2.3" {
		t.Fatalf("User-Agent = %q", ua)
	}

	plain, _ := gox.New("billing", base()...)
	defer func() {
		if recover() == nil {
			t.Fatal("HTTPClient without the option must panic")
		}
	}()
	plain.HTTPClient()
}

func TestAdminMetricsExposeHTTPServerDuration(t *testing.T) {
	setArgs(t)
	httpAddr, adminAddr := freeAddr(t), freeAddr(t)
	t.Setenv("BILLING_HTTP_ADDR", httpAddr)
	t.Setenv("BILLING_ADMIN_ADDR", adminAddr)

	a, err := gox.New("billing", gox.WithLogger(quiet()), gox.HTTP())
	if err != nil {
		t.Fatal(err)
	}
	a.HandleFunc("GET /x", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("x")) })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.RunContext(ctx) }()
	waitFor(t, func() bool { return a.Health().IsReady() })
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()

	do(t, http.MethodGet, "http://"+httpAddr+"/x", nil)
	_, body := do(t, http.MethodGet, "http://"+adminAddr+"/metrics", nil)
	if !strings.Contains(string(body), "http_server_request_duration_seconds") || !strings.Contains(string(body), `http_route="/x"`) {
		t.Fatalf("/metrics lacks the request histogram:\n%.2000s", body)
	}
}

func TestErrorRendererHookCoversPanicsAndTimeouts(t *testing.T) {
	t.Setenv("BILLING_HTTP_REQUEST_TIMEOUT", "30ms")
	html := func(w http.ResponseWriter, r *http.Request, status int, env gox.Envelope) bool {
		if r.Header.Get("Accept") != "text/html" {
			return false
		}
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(status)
		_, _ = w.Write([]byte("<h1>" + env.Code + "</h1>"))
		return true
	}
	feature := func(b *gox.Builder) error {
		b.ErrorRenderer(html)
		return nil
	}
	url, stop := runHTTP(t, func(a *gox.App) {
		a.HandleFunc("GET /boom", func(http.ResponseWriter, *http.Request) { panic("x") })
		a.HandleFunc("GET /slow", func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	}, nil, feature)
	defer stop()

	resp, body := do(t, http.MethodGet, url+"/boom", nil, "Accept", "text/html")
	if resp.StatusCode != http.StatusInternalServerError || string(body) != "<h1>internal</h1>" {
		t.Fatalf("panic: %d %s", resp.StatusCode, body)
	}
	resp, body = do(t, http.MethodGet, url+"/slow", nil, "Accept", "text/html")
	if resp.StatusCode != http.StatusGatewayTimeout || string(body) != "<h1>deadline_exceeded</h1>" {
		t.Fatalf("timeout: %d %s", resp.StatusCode, body)
	}
	resp, body = do(t, http.MethodGet, url+"/nope", nil, "Accept", "text/html")
	if resp.StatusCode != http.StatusNotFound || string(body) != "<h1>not_found</h1>" {
		t.Fatalf("404: %d %s", resp.StatusCode, body)
	}
	resp, body = do(t, http.MethodGet, url+"/nope", nil)
	if !strings.Contains(string(body), `"code":"not_found"`) {
		t.Fatalf("json fallback: %d %s", resp.StatusCode, body)
	}
}

func TestHealthErrorsStayOnTheAdminPort(t *testing.T) {
	const reason = "dial tcp 10.0.0.7:5432: user=billing database=billing_prod"
	setArgs(t)
	public, admin := freeAddr(t), freeAddr(t)
	t.Setenv("BILLING_HTTP_ADDR", public)
	t.Setenv("BILLING_ADMIN_ADDR", admin)

	a, err := gox.New("billing", gox.WithLogger(quiet()), gox.HTTP())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	down := func(context.Context) error { return errors.New(reason) }
	a.Health().AddLiveness("db", down)
	a.Health().AddReadiness("db", down)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.RunContext(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("RunContext = %v", err)
		}
	}()
	waitFor(t, func() bool { return a.Health().IsReady() })

	for _, p := range []string{"/healthz", "/readyz"} {
		resp, body := do(t, http.MethodGet, "http://"+public+p, nil)
		if got, want := strings.TrimSpace(string(body)), `{"status":"fail","checks":{"db":{"status":"fail"}}}`; resp.StatusCode != http.StatusServiceUnavailable || got != want {
			t.Errorf("public %s = %d %s, want 503 %s", p, resp.StatusCode, got, want)
		}
		resp, body = do(t, http.MethodGet, "http://"+admin+p, nil)
		if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), reason) {
			t.Errorf("admin %s = %d %s; want 503 with the reason", p, resp.StatusCode, body)
		}
	}
}
