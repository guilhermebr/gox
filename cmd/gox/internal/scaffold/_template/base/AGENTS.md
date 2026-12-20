# AGENTS.md — this service is built on gox

Read `llm.txt` first. It is the complete reference for the framework this
service uses: the API as Go signatures, every environment variable, the
error envelope, the log keys and the things never to do. Find it with:

```
cat "$(go list -m -f '{{.Dir}}' github.com/guilhermebr/gox)/llm.txt"
```

## Layout

```
cmd/<name>/main.go            gox.MustNew(...) + route registration + a.Run()
internal/<feature>/           handlers (net/http) and, for HTML, views/*.templ
migrations/                   package migrations (//go:embed *.sql; var FS) + NNNN_name.up.sql / .down.sql
static/                       package static (//go:embed css js; var FS) with the assets (HTML apps)
.env.example                  every <PREFIX>_* variable
```

## How to

- **Add a route**: a feature package `internal/<feature>/handler.go` with `Register(a *gox.App, deps...)` calling `a.HandleFunc("GET /things/{id}", h.get)`, registered from `main.go`; handlers get their dependencies (a `*pgxpool.Pool`, a config value) through `Register`, so tests can pass `nil` or fakes. Read path values with `r.PathValue("id")`, bodies with `gox.Decode`, respond with `gox.JSON`, fail with `gox.Error(w, r, gox.NotFound("thing %s", id))`.
- **Add config**: a field on the service's `Config` struct (which embeds `gox.BaseConfig`) with a `conf` tag; document it in `.env.example`.
- **Add a migration**: `gox migration add_invoice_totals` writes the next `migrations/NNNNNN_name.up.sql` and `.down.sql` (or create the pair by hand with the next number); `postgres.WithMigrations(migrations.FS)` runs it at boot.
- **Add a page** (HTML apps): a templ component in `internal/<feature>/views/` taking typed params, rendered with `web.Render` inside `web/layout`; forms follow decode → 422 re-render → flash + redirect; JSON `POST` routes are not CSRF-checked, form posts are.
- **Add a background job**: `gox.Periodic("name", interval, fn)` for timers; `gox.Component(c)` for anything with Start/Stop; never a bare goroutine.
- **Push updates to browsers**: `gox.HTTP(gox.WithSSE(gox.SSEConfig{}))` in `main.go`, then `a.SSE().Publish(ctx, gox.SSEUpdate{Topics: []string{"/orders/" + id}, Event: "order.paid", Data: body})` from a handler; browsers subscribe with `new EventSource("/events?topic=/orders/42")`. With more than one replica set `Transport: postgres.SSETransport`. Any other long-lived response (a long poll, a proxy to another service's stream) is registered as `a.Mux().Handle("GET /stream", middleware.Streaming(h))`, with auth inside `Streaming`, never around it; the handler returns once `r.Context()` is done, which happens at shutdown. Never stream from a route without `middleware.Streaming`: it is buffered and times out.
- **Accept a PATCH**: body fields are `opt.Field[T]` (`github.com/guilhermebr/gox/pkg/opt`) tagged `json:"note,omitzero"`, so "not sent" and `null` stay apart; `opt.Put(&set, "note", in.Note)` then `set.SQL(1)` writes only the columns that were sent. Never a `*T` per field.
- **Model a closed set of cases**: a string type with constants for an enum, a sealed interface marked `//sumtype:decl` for a union; switch over it with no `default` and `make lint` fails when a case is missing.
- **Add a health check**: implement `Ready(ctx) error` on your component, or `a.Health().AddReadiness("name", fn)`.
- **Call another service**: `a.HTTPClient()` (declare `gox.HTTPClient()`); in an HTML app call this service's own API with `web.APIFrom(r)`.

Recipes with complete code for each of these ship inside the gox module, so
they always match the version in `go.mod`. Read the one for the task before
writing code; never guess an API from another framework:

```
ls "$(go list -m -f '{{.Dir}}' github.com/guilhermebr/gox)/docs/recipes"
```

## Tests

Serve `a.Handler()` with `net/http/httptest`: it is the mux behind the whole
middleware chain, so a test sees what a client sees, with no port
(`internal/hello/handler_test.go` is the pattern). For each endpoint you add
or change, cover the boundaries that apply:

- no credentials (401);
- not allowed (403, or 404 when the caller must not learn the record exists);
- invalid input (the error names the field);
- the happy path, asserting the response and what was stored or sent.

Test the service, not the framework: do not assert that request ids, health
probes or the error envelope's shape work.

## Verify

```
go mod tidy      # after importing a module directly for the first time
make test lint
```

Both must pass before a change is done. `go run ./cmd/<name> --help` prints
every environment variable the service reads.
