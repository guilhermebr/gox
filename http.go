package gox

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/guilhermebr/gox/pkg/config"
	"github.com/guilhermebr/gox/pkg/httpclient"
	"github.com/guilhermebr/gox/pkg/httpserver"
	"github.com/guilhermebr/gox/pkg/httpx"
	"github.com/guilhermebr/gox/pkg/lifecycle"
	"github.com/guilhermebr/gox/pkg/middleware"
)

// Middleware wraps an http.Handler. Handlers are plain net/http.
type Middleware = middleware.Middleware

// CORSConfig configures WithCORS.
type CORSConfig = middleware.CORSConfig

// HTTPOption configures the public HTTP server declared with HTTP().
type HTTPOption func(*httpOptions)

type httpOptions struct {
	cors *CORSConfig
	spa  *SPAConfig
	sse  *SSEConfig
}

// WithCORS enables CORS for the given configuration. It is never on by
// default.
func WithCORS(cfg CORSConfig) HTTPOption {
	return func(o *httpOptions) { o.cors = &cfg }
}

type (
	muxKey        struct{}
	handlerKey    struct{}
	httpClientKey struct{}
)

// HTTP declares the public HTTP server: a net/http ServeMux behind the
// default middleware chain, /healthz and /readyz on the public port, and
// 404/405 rendered as the error envelope. It enables a.Mux and a.HandleFunc.
// A route registered with middleware.Streaming is exempt from the request
// timeout and the server's write deadline, and when shutdown begins its
// request context is canceled and a write to a stalled client fails, so the
// server can drain.
//
// Chain: error renderers → route capture → stream shutdown → recovery → request id → client ip → tracing → metrics →
// logging → timeout → max bytes → security headers → CORS (WithCORS) →
// cross-origin protection → feature middleware (Builder.Middleware) → auth (WithAuth) →
// WithMiddleware → mux. Timeouts and the body limit come from HTTP_* config.
func HTTP(opts ...HTTPOption) Option {
	return func(b *Builder) error {
		if b.http != nil {
			return fmt.Errorf("HTTP() declared twice")
		}
		o := &httpOptions{}
		for _, opt := range opts {
			opt(o)
		}
		b.http = o
		if o.sse != nil {
			b.Component(StageUser, func(a *App) (lifecycle.Component, error) { return newSSE(a, b, *o.sse) })
		}
		b.Component(StageServer, func(a *App) (lifecycle.Component, error) {
			cfg := a.cfg.HTTP
			metrics, err := middleware.Metrics(a.otel.Meter)
			if err != nil {
				return nil, err
			}
			clientIP, err := middleware.ClientIP(cfg.TrustedProxies)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", config.EnvName(a.prefix, "HTTP_TRUSTED_PROXIES"), err)
			}
			mux := httpserver.NewMux()
			endStreams, beginShutdown := endStreamsOnShutdown()
			chain := []Middleware{
				withErrorRenderers(append(b.renderers[:len(b.renderers):len(b.renderers)], b.appRenderers...)),
				// One lookup gives the pattern for logs and metrics and whether
				// the route was registered with middleware.Streaming (the SSE
				// hub's, or one the app adds, such as a proxy to another
				// service's stream): those are exempt from the request timeout
				// and the server's write deadline, and end when shutdown
				// begins; every other route keeps its timeouts.
				middleware.RouteCapture(mux.Handler),
				endStreams,
			}
			if hub, ok := Value[*SSEHub](a, sseKey{}); ok {
				mux.Handle("GET "+hub.Path(), middleware.Streaming(hub))
			}
			chain = append(chain,
				middleware.Recovery(a.log),
				middleware.RequestID(),
				clientIP,
				middleware.Tracing(a.otel.Tracer, a.otel.Propagator),
				metrics,
				middleware.Logging(a.log),
				withMappers(a),
				middleware.Timeout(cfg.RequestTimeout),
				middleware.MaxBytes(cfg.MaxBodyBytes),
				middleware.SecurityHeaders(),
			)
			var trusted []string
			if o.cors != nil {
				chain = append(chain, middleware.CORS(*o.cors))
				trusted = o.cors.AllowedOrigins
			}
			crossOrigin, err := middleware.CrossOrigin(trusted...)
			if err != nil {
				return nil, fmt.Errorf("WithCORS: %w", err)
			}
			chain = append(chain, crossOrigin)
			chain = append(chain, b.features...)
			if b.auth != nil {
				chain = append(chain, b.auth)
			}
			chain = append(chain, b.middleware...)

			httpserver.RegisterHealth(mux, a.health)
			if o.spa != nil {
				spa, err := httpserver.NewSPA(*o.spa)
				if err != nil {
					return nil, err
				}
				mux.Handle("/", spa)
			}
			handler := middleware.Chain(chain...)(httpserver.Handler(mux))
			srv := httpserver.New(httpserver.Config{
				Addr:              cfg.Addr,
				ReadHeaderTimeout: cfg.ReadHeaderTimeout,
				ReadTimeout:       cfg.ReadTimeout,
				WriteTimeout:      cfg.WriteTimeout,
				IdleTimeout:       cfg.IdleTimeout,
			}, handler, httpserver.WithLogger(a.log), httpserver.WithOnShutdown(beginShutdown))
			b.Set(muxKey{}, mux)
			b.Set(handlerKey{}, handler)
			return srv, nil
		})
		return nil
	}
}

// SPAConfig describes a single-page application served next to the API.
type SPAConfig = httpserver.SPAConfig

// WithSPA serves a single-page application from the same origin as the API:
// files from cfg.FS at their paths, index.html for every other GET so
// client-side routes deep-link, and the error envelope for unmatched
// requests under cfg.ServerPrefixes. Registered routes always win. With it,
// a request with the wrong method for a route is a 404, not a 405.
func WithSPA(cfg SPAConfig) HTTPOption {
	return func(o *httpOptions) { o.spa = &cfg }
}

// ErrorRenderer writes an error response in place of the JSON envelope; it
// returns false to decline a request.
type ErrorRenderer = httpx.ErrorRenderer

// WithErrorRenderer replaces the JSON envelope for every error response,
// from handlers (gox.Error) and from the framework (404, 405, panics,
// timeouts, body limits) alike. Use it when clients expect another shape:
// gox.ProblemJSON, or a function that picks a shape by path. Renderers of
// feature packages, such as gox/web's HTML error pages, still see the
// request first.
func WithErrorRenderer(fn ErrorRenderer) Option {
	return func(b *Builder) error {
		if fn == nil {
			return fmt.Errorf("WithErrorRenderer(nil)")
		}
		b.appRenderers = append(b.appRenderers, fn)
		return nil
	}
}

// ProblemJSON is an ErrorRenderer writing RFC 9457 problem details
// (application/problem+json): title, status, detail, plus code, request_id
// and every detail of the error as extension members.
func ProblemJSON(w http.ResponseWriter, r *http.Request, status int, env Envelope) bool {
	return httpx.ProblemJSON(w, r, status, env)
}

// withErrorRenderers installs the feature renderers above everything else
// so every rejection, including a recovered panic, can become a page.
func withErrorRenderers(renderers []httpx.ErrorRenderer) Middleware {
	return func(next http.Handler) http.Handler {
		if len(renderers) == 0 {
			return next
		}
		combined := func(w http.ResponseWriter, r *http.Request, status int, env httpx.Envelope) bool {
			for _, fn := range renderers {
				if fn(w, r, status, env) {
					return true
				}
			}
			return false
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(httpx.WithErrorRenderer(r.Context(), combined)))
		})
	}
}

// withMappers puts the app's error mappers in every request context so
// gox.Error can apply them.
func withMappers(a *App) Middleware {
	return func(next http.Handler) http.Handler {
		if len(a.mappers) == 0 {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(httpx.WithMappers(r.Context(), a.mappers...)))
		})
	}
}

// WithMiddleware appends middleware after the default chain (and after the
// auth slot), outermost first.
func WithMiddleware(mw ...Middleware) Option {
	return func(b *Builder) error {
		b.middleware = append(b.middleware, mw...)
		return nil
	}
}

// WithAuth fills the auth slot of the chain: it runs after the default
// middleware and before WithMiddleware, for every route including the
// health probes, so an auth middleware should let those through.
func WithAuth(mw Middleware) Option {
	return func(b *Builder) error {
		if mw == nil {
			return fmt.Errorf("WithAuth(nil)")
		}
		b.auth = mw
		return nil
	}
}

// HTTPClient declares the default outbound client: timeouts and pool limits
// from HTTP_CLIENT_* config, trace and request-id propagation, and
// "User-Agent: <service>/<version>". It enables a.HTTPClient.
func HTTPClient() Option {
	return func(b *Builder) error {
		b.httpClient = true
		return nil
	}
}

func (b *Builder) buildHTTPClient(a *App) {
	ua := a.name
	if a.cfg.Version != "" {
		ua += "/" + a.cfg.Version
	}
	c := httpclient.New(httpclient.Config{
		Timeout:         a.cfg.HTTPClient.Timeout,
		MaxIdleConns:    a.cfg.HTTPClient.MaxIdleConns,
		IdleConnTimeout: a.cfg.HTTPClient.IdleConnTimeout,
	},
		httpclient.WithUserAgent(ua),
		httpclient.WithTracerProvider(a.otel.Tracer),
		httpclient.WithPropagator(a.otel.Propagator),
	)
	b.Set(httpClientKey{}, c)
}

// HasHTTP reports whether HTTP() was declared. Feature packages that
// decorate the public server check it to give a precise error.
func (a *App) HasHTTP() bool {
	_, ok := a.Value(muxKey{})
	return ok
}

// HasHTTPClient reports whether HTTPClient() was declared.
func (a *App) HasHTTPClient() bool {
	_, ok := a.Value(httpClientKey{})
	return ok
}

// Mux returns the public ServeMux. Register routes on it before Run.
// It panics if HTTP() was not declared.
func (a *App) Mux() *http.ServeMux {
	return MustValue[*http.ServeMux](a, muxKey{}, "a.Mux", "gox.HTTP()")
}

// Handler returns what the public server serves: the mux behind the whole
// middleware chain. Serve it with net/http/httptest to test a route as a
// client sees it (request ids, timeouts, auth, the 404 envelope) without
// opening a port or calling Run. It panics if HTTP() was not declared.
func (a *App) Handler() http.Handler {
	return MustValue[http.Handler](a, handlerKey{}, "a.Handler", "gox.HTTP()")
}

// HandleFunc registers a handler on the public mux using Go 1.22 patterns
// such as "GET /invoices/{id}".
func (a *App) HandleFunc(pattern string, h http.HandlerFunc) {
	a.Mux().HandleFunc(pattern, h)
}

// HTTPClient returns the default outbound client. It panics if
// HTTPClient() was not declared.
func (a *App) HTTPClient() *http.Client {
	return MustValue[*http.Client](a, httpClientKey{}, "a.HTTPClient", "gox.HTTPClient()")
}

// streamDrain is how long a Streaming route may keep writing once shutdown
// has begun: enough to end the response cleanly for a client that is
// reading, short enough that one that is not cannot hold the drain.
const streamDrain = time.Second

// endStreamsOnShutdown returns a middleware that ends the requests of
// Streaming routes once begin is called, which the server does as its Stop
// begins. http.Server.Shutdown does not cancel request contexts, so an open
// stream would otherwise hold Stop for the whole grace period and fail it.
// It cancels the request context, and because a handler blocked writing to
// a client that stopped reading never sees that, it also puts a write
// deadline on the connection so the write fails.
func endStreamsOnShutdown() (mw Middleware, begin func()) {
	shutdown, begin := context.WithCancel(context.Background())
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !middleware.IsStreaming(r) {
				next.ServeHTTP(w, r)
				return
			}
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			rc := http.NewResponseController(w)
			var (
				mu       sync.Mutex
				returned bool // the writer must not be touched once the handler has returned
			)
			stop := context.AfterFunc(shutdown, func() {
				cancel()
				mu.Lock()
				defer mu.Unlock()
				if !returned {
					_ = rc.SetWriteDeadline(time.Now().Add(streamDrain))
				}
			})
			defer func() {
				stop()
				mu.Lock()
				returned = true
				mu.Unlock()
			}()
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}, begin
}
