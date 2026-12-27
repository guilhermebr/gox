// Package middleware provides the HTTP middleware every gox service runs and
// the Chain that orders them. Every rejection a middleware produces renders
// the same JSON envelope handlers use, so clients never see plain text from
// one layer and JSON from another.
//
// Default chain (built by pkg/httpserver):
//
//	recovery → request id → tracing → metrics → logging → timeout →
//	max bytes → security headers → CORS (if declared) → auth (if set) →
//	user middleware → mux
package middleware

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	stderrors "errors"
	"log/slog"
	"maps"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/guilhermebr/gox/pkg/errors"
	"github.com/guilhermebr/gox/pkg/httpx"
	"github.com/guilhermebr/gox/pkg/log"
)

// Middleware wraps a handler.
type Middleware = func(http.Handler) http.Handler

// Chain composes middleware so the first one is outermost.
func Chain(mws ...Middleware) Middleware {
	return func(next http.Handler) http.Handler {
		for i := len(mws) - 1; i >= 0; i-- {
			next = mws[i](next)
		}
		return next
	}
}

// HeaderRequestID is the request id header, read and written.
const HeaderRequestID = "X-Request-ID"

// Recovery turns a panic into a 500 envelope and logs the stack.
// http.ErrAbortHandler is re-panicked, as net/http expects.
func Recovery(logger *slog.Logger) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				p := recover()
				if p == nil {
					return
				}
				if p == http.ErrAbortHandler { //nolint:errorlint // sentinel compared by identity, as net/http does
					panic(p)
				}
				logger.ErrorContext(r.Context(), "panic in handler",
					slog.Any("panic", p),
					slog.String("method", r.Method),
					slog.String("path", r.URL.Path),
					slog.String("stack", string(debug.Stack())))
				status, env := errors.ToEnvelope(errors.Internal("internal error"), log.RequestID(r.Context()))
				httpx.WriteError(w, r, status, env)
			}()
			next.ServeHTTP(w, r)
		})
	}
}

// RequestID takes a sane incoming X-Request-ID or generates one, stores it
// in the context (log stamps it on every record) and echoes it back.
func RequestID() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := r.Header.Get(HeaderRequestID)
			if !saneID(id) {
				id = newID()
			}
			w.Header().Set(HeaderRequestID, id)
			next.ServeHTTP(w, r.WithContext(log.WithRequestID(r.Context(), id)))
		})
	}
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func saneID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for i := range len(id) {
		if id[i] < '!' || id[i] > '~' {
			return false
		}
	}
	return true
}

// Logging writes one line per request (method, path, route, status, bytes,
// duration) at a level derived from the status, and stores a logger with
// the request fields in the context for handlers. Health probes are not
// logged.
func Logging(logger *slog.Logger) Middleware {
	skip := map[string]bool{"/healthz": true, "/readyz": true}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reqLog := logger.With(slog.String("method", r.Method), slog.String("path", r.URL.Path))
			r = r.WithContext(log.WithContext(r.Context(), reqLog))
			if skip[r.URL.Path] {
				next.ServeHTTP(w, r)
				return
			}
			rec := newRecorder(w)
			began := time.Now()
			next.ServeHTTP(rec, r)
			level := slog.LevelInfo
			switch {
			case rec.status >= 500:
				level = slog.LevelError
			case rec.status >= 400:
				level = slog.LevelWarn
			}
			reqLog.LogAttrs(r.Context(), level, "request",
				slog.String("route", Route(r)),
				slog.String("client_ip", ClientIPFrom(r)),
				slog.Int("status", rec.status),
				slog.Int("bytes", rec.bytes),
				slog.Duration(log.KeyDuration, time.Since(began)))
		})
	}
}

// pathPattern strips the method from a mux pattern: "GET /x/{id}" → "/x/{id}".
func pathPattern(r *http.Request) string {
	p := Route(r)
	if _, path, ok := strings.Cut(p, " "); ok {
		return path
	}
	return p
}

// MaxBytes caps the request body; reads beyond n fail with
// *http.MaxBytesError, which httpx.Decode renders as 413.
func MaxBytes(n int64) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Body != nil {
				r.Body = http.MaxBytesReader(w, r.Body, n)
			}
			next.ServeHTTP(w, r)
		})
	}
}

// SecurityHeaders sets the conservative defaults that are safe for every
// JSON API and HTML app. Content-Security-Policy is app-specific and is not
// set here.
func SecurityHeaders() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("X-Frame-Options", "DENY")
			h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
			next.ServeHTTP(w, r)
		})
	}
}

// Timeout bounds a request: the handler's context is canceled and the
// client gets a 504 envelope when d elapses. A client that goes away first
// is answered 499, so it is not logged or counted as a timeout. The error
// mappers in the context (httpx.WithMappers) apply to the 504, given
// context.DeadlineExceeded, and not to the 499. The response
// is buffered until the handler returns, so requests RouteCapture resolved to
// a Streaming route (SSE, long polls, stream proxies) pass through untouched,
// with no deadline.
//
// Informational responses are not buffered: a 1xx sent before the deadline,
// such as 103 Early Hints, reaches the client at once and never stands for
// the final status. The exception is 101 Switching Protocols, which a
// buffered response cannot carry out: it is answered with a 500 and logged,
// so register a route that upgrades its connection with Streaming.
//
// The server's write deadline covers the handler's time too, so it can pass
// before there is a response to write, and the client would read EOF. When
// less than 5s of it is left (or less than http.Server.WriteTimeout, when
// that is shorter), Timeout extends it by that much before it writes. It
// never shortens a deadline, nor sets one on a server that has none.
func Timeout(d time.Duration) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if IsStreaming(r) {
				next.ServeHTTP(w, r)
				return
			}
			reserveWrite := writeReserver(w, r)
			ctx, cancel := context.WithTimeout(r.Context(), d)
			defer cancel()
			// The handler gets its own copy of the request. It may still be
			// running when the deadline is answered below, and a handler is
			// free to write to the request it was given.
			inner := r.WithContext(ctx)

			tw := &timeoutWriter{w: w, h: make(http.Header), reserveWrite: reserveWrite}
			done := make(chan struct{})
			var panicked any
			go func() {
				defer func() {
					panicked = recover()
					close(done)
				}()
				next.ServeHTTP(tw, inner)
			}()

			select {
			case <-done:
				reserveWrite() // before the panic too: Recovery answers it
				if panicked != nil {
					panic(panicked)
				}
				tw.mu.Lock()
				defer tw.mu.Unlock()
				if tw.status == http.StatusSwitchingProtocols {
					httpx.Error(w, r, errors.Wrap(errSwitchingProtocols, errors.CodeInternal, "internal error"))
					return
				}
				dst := w.Header()
				for k, v := range tw.h {
					dst[k] = v
				}
				if tw.status == 0 {
					tw.status = http.StatusOK
				}
				w.WriteHeader(tw.status)
				tw.writeBody()
			case <-ctx.Done():
				tw.mu.Lock()
				tw.timedOut = true
				tw.mu.Unlock()
				reserveWrite()
				// ctx.Err is Canceled when the client went away before the
				// deadline, and DeadlineExceeded otherwise.
				err := ctx.Err()
				if errors.CodeOf(err) == errors.CodeDeadlineExceeded {
					err = errors.Map(err, httpx.Mappers(ctx)...)
				}
				status, env := errors.ToEnvelope(err, log.RequestID(ctx))
				httpx.WriteError(w, r, status, env)
			}
		})
	}
}

// writeReserve is the time Timeout leaves for writing a response.
const writeReserve = 5 * time.Second

// writeReserver returns a function that extends the write deadline the
// server set for r when less than writeReserve of it is left. The server's
// own timeout caps the reserve, so a service that chose a short one to drop
// slow readers never gives a response longer than that. A writer that cannot
// set deadlines leaves the server's in force.
func writeReserver(w http.ResponseWriter, r *http.Request) func() {
	srv, ok := r.Context().Value(http.ServerContextKey).(*http.Server)
	if !ok || srv.WriteTimeout <= 0 {
		return func() {}
	}
	// The server's deadline started just before the chain did.
	deadline := time.Now().Add(srv.WriteTimeout)
	reserve := min(writeReserve, srv.WriteTimeout)
	return func() {
		if time.Until(deadline) < reserve {
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(reserve))
		}
	}
}

// errSwitchingProtocols is logged when a handler behind Timeout answers 101.
var errSwitchingProtocols = stderrors.New("middleware: a handler behind Timeout answered 101 Switching Protocols, " +
	"which a buffered response cannot do: register the route with middleware.Streaming")

// segmentSize is how much of a body timeoutWriter keeps in one growing slice
// before it starts another. It is the size of the pieces io.Copy writes, and
// bounds the memory a response holds beyond its body.
const segmentSize = 32 << 10

// timeoutWriter buffers a response so nothing reaches the client after the
// deadline; modeled on net/http's TimeoutHandler.
type timeoutWriter struct {
	mu sync.Mutex
	// w is the client's writer. A handler may reach it, to forward a 1xx,
	// only while holding mu with timedOut false and no final status.
	w http.ResponseWriter
	h http.Header
	// sealed holds the full segments of the body and body the one being
	// filled, which is the whole of it up to segmentSize.
	sealed   [][]byte
	body     []byte
	status   int
	timedOut bool
	// reserveWrite leaves time to write to w; called before each write.
	reserveWrite func()
}

func (tw *timeoutWriter) Header() http.Header { return tw.h }

func (tw *timeoutWriter) Write(p []byte) (int, error) {
	tw.mu.Lock()
	defer tw.mu.Unlock()
	if tw.timedOut {
		return 0, http.ErrHandlerTimeout
	}
	if tw.status == 0 {
		tw.status = http.StatusOK
	}
	n := len(p)
	if limit := max(cap(tw.body), segmentSize); len(tw.body) > 0 && len(tw.body)+len(p) > limit {
		// Growing body would copy all of it again. Fill it and start another.
		room := limit - len(tw.body)
		tw.sealed = append(tw.sealed, append(tw.body, p[:room]...))
		p = p[room:]
		tw.body = make([]byte, 0, max(len(p), segmentSize))
	}
	tw.body = append(tw.body, p...)
	return n, nil
}

// writeBody sends the buffered body to the client's writer. Every segment
// but the last has at least segmentSize bytes, so the first write carries
// what a content type is sniffed from. The caller holds mu.
func (tw *timeoutWriter) writeBody() {
	for _, segment := range tw.sealed {
		if _, err := tw.w.Write(segment); err != nil {
			return // the client is gone
		}
	}
	_, _ = tw.w.Write(tw.body)
}

func (tw *timeoutWriter) WriteHeader(code int) {
	tw.mu.Lock()
	defer tw.mu.Unlock()
	if tw.timedOut || tw.status != 0 {
		return
	}
	if code >= 100 && code <= 199 && code != http.StatusSwitchingProtocols {
		tw.forwardInformational(code)
		return
	}
	tw.status = code
}

// forwardInformational sends a 1xx with the headers the handler has set so
// far, then puts the client's header back: what the handler removes before
// its final response, or the answer to the deadline, must not carry them.
// The caller holds mu.
func (tw *timeoutWriter) forwardInformational(code int) {
	dst := tw.w.Header()
	before := maps.Clone(dst)
	maps.Copy(dst, tw.h)
	tw.reserveWrite()
	tw.w.WriteHeader(code)
	clear(dst)
	maps.Copy(dst, before)
}

// recorder captures status and size while delegating everything else.
// Unwrap lets http.ResponseController reach Flusher/Hijacker on the
// underlying writer.
type recorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func newRecorder(w http.ResponseWriter) *recorder {
	return &recorder{ResponseWriter: w, status: http.StatusOK}
}

func (r *recorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(p []byte) (int, error) {
	n, err := r.ResponseWriter.Write(p)
	r.bytes += n
	return n, err
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (r *recorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
