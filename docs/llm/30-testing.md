# Testing

Handler tests build the app without ports and serve its handler:

```go
func newApp(t *testing.T) *gox.App {
	t.Helper()
	a, err := gox.New("billing",
		gox.WithoutAdminServer(),                                      // no :9090
		gox.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))), // silent
		gox.HTTP(),
	)
	if err != nil {
		t.Fatal(err)
	}
	invoices.Register(a, deps...)
	return a
}

func TestGetInvoice(t *testing.T) {
	rec := httptest.NewRecorder()
	newApp(t).Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/invoices/nope", nil))
	// rec.Code == 404; body is the envelope {"code":"not_found",...}
}
```

Facts to rely on:
- `gox.New` reads the real environment; set variables with `t.Setenv("BILLING_X", ...)`. Only `HTTP()` needs nothing.
- `a.Handler()` is what the public server serves: the mux behind the whole middleware chain (request ids, timeout, body limit, auth, `WithMiddleware`, envelope 404 for unmatched routes). It needs no port and no `Run`, and routes registered after it was taken are served. Components are not started, so a handler that needs a started dependency gets it through `Register(a, deps...)`. Run the app on a free port (`a.RunContext(ctx)` in a goroutine, then wait for `a.Health().IsReady()`) only to test startup, shutdown or a real connection.
- For each endpoint cover the boundaries that apply: no credentials (401), not allowed (403, or 404 when the caller must not learn the record exists), invalid input (the error names the field), and the happy path with what it stored or sent.
- Postgres-backed handlers: pass dependencies through `Register(a, db)` (the feature's `Register(a *gox.App, deps...)` takes what its handlers need) so tests call `Register(a, nil)` for paths that never reach the database, and keep database tests behind `//go:build integration` with `DATABASE_URL`. `postgres.Enable()` in a test app requires `<PREFIX>_POSTGRES_URL` and pings at `Run`, not at `New`; `postgres.From(a)` is valid right after `New`.
- After importing a module directly for the first time (`github.com/jackc/pgx/v5` for `pgx.ErrNoRows`), run `go mod tidy` and commit `go.mod` and `go.sum`.
- gox/web pages: serve `a.Handler()` the same way; it carries the web middleware `web.Render` needs. Test a templ component alone with `component.Render(ctx, &buf)`.
- Object storage: `storagetest.New()` (`github.com/guilhermebr/gox/pkg/storage/storagetest`) is an in-memory `storage.Bucket`. `Upload(url, headers, body)` plays the browser's PUT to a URL from `PresignPut` and is refused, like S3, when the type, size or MD5 differs from what was signed; `Has`, `Deleted` and `Links` are for assertions.
- Mail: `mail.Recorder` keeps what was sent. `resend.Enable()` with an empty `<PREFIX>_RESEND_API_KEY` is off: `resend.Configured(a)` is false and `Send` returns `resend.ErrNotConfigured`.
- WorkOS sessions: `workostest.WithSession(r, workostest.NewSession(claims))` (`github.com/guilhermebr/gox/providers/workos/workostest`) authenticates a request without a token or a key. Pass it to the handler, or to an app built without `workos.WithSessions()`: that middleware authenticates the request again and replaces the session.
