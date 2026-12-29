# Build a service on gox

This guide takes a JSON API from an empty directory to a running, observable
service with a database. Every step is a complete file you can copy. The
same steps produce an HTML app; the differences are called out at the end.

## 1. Layout

```
billing/
├── cmd/billing/main.go
├── internal/invoices/handler.go
├── migrations/migrations.go               # package migrations: //go:embed *.sql; var FS embed.FS
├── migrations/000001_create_invoices.up.sql
├── migrations/000001_create_invoices.down.sql
├── .env.example
├── Makefile
└── go.mod
```

```
go mod init example.com/billing
go get github.com/guilhermebr/gox github.com/guilhermebr/gox/postgres
```

## 2. main.go

```go
package main

import (
	"os"
	"time"

	"github.com/guilhermebr/gox"
	"github.com/guilhermebr/gox/postgres"

	"example.com/billing/internal/invoices"
	"example.com/billing/migrations"
)

// Config holds the service's own settings next to the framework's.
type Config struct {
	gox.BaseConfig
	InvoiceTTL time.Duration `conf:"default:24h,help:how long an open invoice may stay unpaid"`
}

func main() {
	var cfg Config
	a := gox.MustNew("billing",
		gox.WithConfig(&cfg),
		gox.WithVersion(version),
		gox.HTTP(),
		postgres.Enable(postgres.WithMigrations(migrations.FS)),
	)
	invoices.Register(a, cfg.InvoiceTTL)
	if err := a.Run(); err != nil {
		os.Exit(1)
	}
}

var version = "dev" // set with -ldflags "-X main.version=$(git rev-parse --short HEAD)"
```

`migrations/migrations.go` is three lines, because `//go:embed` cannot reach
outside its own directory:

```go
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
```

What `MustNew` did: applied the options, loaded `BILLING_*` in one pass
(the framework's variables, your `Config`, and `BILLING_POSTGRES_*`),
validated everything and exited with a message naming the variable if
something was missing, built the logger, set up telemetry, built the
Postgres pool without dialing, built the HTTP server and mux. Nothing has
started yet, so handlers can be registered.

What `Run` will do: start the pool (ping, then migrate on a dedicated
connection), then the HTTP server, then the admin server; mark `/readyz`
green; block until SIGTERM or a fatal component error; go not-ready; stop
everything in reverse with a fresh timeout per component; flush telemetry.

## 3. Handlers

```go
package invoices

import (
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/guilhermebr/gox"
	"github.com/guilhermebr/gox/postgres"
)

type Invoice struct {
	ID       string `json:"id"`
	Customer string `json:"customer"`
	Amount   int    `json:"amount"`
}

type handler struct {
	db  *pgxpool.Pool
	ttl time.Duration
}

// Register wires the routes. Handlers are plain net/http.
func Register(a *gox.App, ttl time.Duration) {
	h := &handler{db: postgres.From(a), ttl: ttl}
	a.HandleFunc("GET /invoices/{id}", h.get)
	a.HandleFunc("POST /invoices", h.create)
}

func (h *handler) get(w http.ResponseWriter, r *http.Request) {
	var inv Invoice
	err := h.db.QueryRow(r.Context(),
		"SELECT id, customer, amount FROM invoices WHERE id = $1", r.PathValue("id")).
		Scan(&inv.ID, &inv.Customer, &inv.Amount)
	if errors.Is(err, pgx.ErrNoRows) {
		gox.Error(w, r, gox.NotFound("invoice %s", r.PathValue("id")))
		return
	}
	if err != nil {
		gox.Error(w, r, err) // 500 with a generic message; the cause is logged with the request id
		return
	}
	_ = gox.JSON(w, http.StatusOK, inv)
}

func (h *handler) create(w http.ResponseWriter, r *http.Request) {
	var in Invoice
	if err := gox.Decode(r, &in); err != nil { // strict JSON; 400 or 413
		gox.Error(w, r, err)
		return
	}
	if in.Amount <= 0 {
		gox.Error(w, r, gox.InvalidArgument("amount must be positive").WithDetail("field", "amount"))
		return
	}
	err := postgres.Tx(r.Context(), h.db, func(tx pgx.Tx) error {
		_, err := tx.Exec(r.Context(),
			"INSERT INTO invoices (id, customer, amount) VALUES ($1, $2, $3)", in.ID, in.Customer, in.Amount)
		return err
	})
	if err != nil {
		gox.Error(w, r, err)
		return
	}
	_ = gox.JSON(w, http.StatusCreated, in)
}
```

Three rules:

- Read path values with `r.PathValue`, bodies with `gox.Decode`, respond
  with `gox.JSON`.
- Fail with a coded error and `gox.Error`. Never write a status code for an
  error by hand. Unknown errors render as `internal` with the text hidden.
- Keep your own sentinels if you have them and map them once:
  `gox.WithErrorMapper(func(err error) error { if errors.Is(err, ErrNoRows) { return gox.WrapError(err, gox.CodeNotFound, "not found") }; return err })`.

## 4. Configuration

Every variable is under one prefix, the uppercased service name. Run the
binary with `--help` to see all of them with types, defaults and which
option declared them:

```
BILLING_HTTP_ADDR              (string)   listen address; PORT is honored when unset  [default :8080]
BILLING_LOG_LEVEL              (string)   debug | info | warn | error                  [default info]
BILLING_INVOICE_TTL            (duration) how long an open invoice may stay unpaid     [default 24h]
# Section POSTGRES (declared by postgres.Enable())
BILLING_POSTGRES_URL           (string)   required
BILLING_POSTGRES_MIGRATE       (bool)     run embedded migrations at boot              [default true]
```

Secrets carry `mask` and never appear in logs. Set `BILLING_LOG_LEVEL=debug`
to log the effective configuration at startup with secrets masked.
`gox.WithConfigPrefix("")` switches to unprefixed variables for services that
already deploy that way.

## 5. Run it

```
BILLING_POSTGRES_URL=postgres://u:p@localhost:5432/billing go run ./cmd/billing
curl -i localhost:8080/invoices/inv_1        # 404 {"code":"not_found",...}
curl -s localhost:9090/readyz                # {"status":"ok","checks":{"postgres":{"status":"ok"}}}
curl -s localhost:9090/metrics | grep http_server_request_duration
curl -s localhost:9090/version
```

`/healthz` and `/readyz` answer on both ports with the same status code and
different bodies. The public port (`:8080`) gives a summary, each check's
status and nothing else, because anyone can ask it and a dependency's error
names hosts, users and databases. The admin port (`:9090`) adds the reason:

```
curl -s localhost:8080/readyz                # {"status":"fail","checks":{"postgres":{"status":"fail"}}}
curl -s localhost:9090/readyz                # {"status":"fail","checks":{"postgres":{"status":"fail","error":"..."}}}
```

Every response carries `X-Request-ID`; send your own to correlate. Every
log line from a request carries `request_id`, and `trace_id` when a trace
is active.

## 6. Observability

Traces and metrics are on locally without export. Set
`BILLING_OTEL_ENDPOINT=collector:4317` (or `BILLING_OTEL_ENABLED=true` in
production, where it is the default) to export over OTLP. Prometheus
scrapes `:9090/metrics` regardless. Outbound calls made with
`a.HTTPClient()` propagate trace context and the request id.

Logs are `log/slog` records on stderr: JSON in production and text
elsewhere (`BILLING_LOG_FORMAT`), at `BILLING_LOG_LEVEL`, each with the
`service` attribute. To put your own `slog.Handler` in that chain, such as
one that masks personal data before a record is written, wrap the handler
gox builds:

```go
gox.WithLogHandler(func(next slog.Handler) slog.Handler { return &maskHandler{next: next} })
```

Level, format, the request and trace ids and the `service` attribute stay
as configured, and every record of the service goes through your handler,
the access log included. Implement all four methods of `slog.Handler`:
`Enabled` delegates to `next`, and `WithAttrs` and `WithGroup` return your
handler again around `next.WithAttrs` and `next.WithGroup`. Attributes added
with `logger.With` (`service`, the `method` and `path` of the access log)
reach it in `WithAttrs` and never in `Handle`, so a handler that only
overrides `Handle` misses them. `gox.WithLogger` replaces the logger instead;
`New` returns an error when both are given.

## 7. Background work

- `gox.Periodic("expire-trials", 15*time.Minute, fn)` for timers.
- `gox.Component(c)` or `a.Add(c)` for anything with `Start`/`Stop`;
  implement `Run(ctx) error` for a blocking loop that gox supervises, and
  `Ready(ctx) error` to be part of `/readyz`.

Never start a bare goroutine that outlives a request: it would not be
stopped on shutdown.

## 8. Tests

Handlers are tested through `a.Handler()`, the mux behind the whole
middleware chain, served with `httptest` and no port
(`docs/recipes/write-handler-test.md`).
Integration tests run against `DATABASE_URL` behind the `integration` build
tag; `postgres.Migrate` bootstraps the schema in `TestMain`.

## 9. The HTML variant

Add `gox/web` and templ:

```go
a := gox.MustNew("shop",
	gox.HTTP(),
	web.Enable(web.WithStatic(assets), web.WithSessions(), web.WithLayout(views.Layout)),
)
```

Pages are templ components with typed parameters rendered with
`web.Render`; the layout receives `*web.Page` (title, user, flashes, CSRF
token, `Asset(name)`). Forms follow one pattern: `web.Form[T]` to decode
and validate, `web.RenderStatus(..., 422, ...)` to re-render with field
errors, `web.AddFlash` + `web.Redirect` on success. Sessions are sealed
cookies with CSRF on; `web.APIFrom(r)` calls the service's own API as the
signed-in user. `examples/web` is the complete version of this section.

## 10. Push updates to browsers

Server-sent events with topics, for "the order was paid" without polling:

```go
a := gox.MustNew("shop",
	postgres.Enable(),
	gox.HTTP(gox.WithSSE(gox.SSEConfig{Transport: postgres.SSETransport})),
)

a.SSE().Publish(ctx, gox.SSEUpdate{Topics: []string{"/orders/" + id}, Event: "order.paid", Data: body})
```

Browsers subscribe with `new EventSource("/events?topic=/orders/42")`; a
selector is an exact topic, a template (`/orders/{id}`, `/files/{path...}`)
or `*`. An update with `Private: true` reaches only the subscribers
`SSEConfig.Authorize(r, topic)` allows. Without a `Transport`, updates stay
in the process that published them, which is right for one replica.

A reconnecting browser sends `Last-Event-ID` and gets what it missed from
an in-memory history; when that is gone it gets a `resync` event
(`gox.SSEResyncEvent`) and should refetch what it shows. Delivery is at most
once, so treat events as a hint to update, not as the record.
`docs/recipes/push-server-sent-events.md` is the complete version, with the
client code; `examples/sse` runs it.

## 11. Domain types

Go has no sum types, no enums and one "absent" value. gox picks one
convention for each, and the lint preset `gox new` writes makes the build
fail when it is not followed:

- An enum is a string type with constants and a `Valid` method; a union is
  a sealed interface marked `//sumtype:decl`. A switch over either names
  every case and has no `default`: `exhaustive` and `gochecksumtype` report
  the one that is missing when a case is added.
- A PATCH body uses `opt.Field[T]` (`pkg/opt`), which tells "not sent",
  "null" and a value apart. `opt.Put(&set, "note", in.Note)` adds the
  column only when it was sent and `set.SQL(1)` returns the assignments;
  `opt.Merge` does the same for the keys of a jsonb column.
- A json or jsonb column is a `postgres.JSONB[T]` in the row struct.
- Money is `monetary.Money`: minor units and a currency, never a float.

`docs/recipes/patch-a-record.md` is the complete PATCH; ADR 0019 has the
reasons.
