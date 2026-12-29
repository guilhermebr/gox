# gox

[![CI](https://github.com/guilhermebr/gox/actions/workflows/ci.yml/badge.svg)](https://github.com/guilhermebr/gox/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)
[![Go Reference](https://pkg.go.dev/badge/github.com/guilhermebr/gox.svg)](https://pkg.go.dev/github.com/guilhermebr/gox)

Go(x) is an opinionated Go service framework. Adopt it and stop deciding which
logger, router, config loader, database driver, or observability stack to
use: every service on gox looks the same, starts the same, shuts down the
same, and shows up the same on dashboards.

It is built for services written *with* AI coding assistants. A small,
symmetrical API, one project layout, self-explaining errors, and a single
machine-readable reference (`llm.txt`) mean a model generates a correct
service on the first try and spends its tokens on your domain, not on
plumbing.

**Go 1.26 or newer.**

## Two constraints that shape everything

1. **The common path is one import.** A plain HTTP service imports only
   `github.com/guilhermebr/gox`. Lifecycle, config, logging, tracing, metrics,
   health, the admin server and the HTTP server live in the root.
2. **Heavy integrations are opt-in by import.** Postgres, background jobs,
   JWT, OpenAPI, server-rendered HTML and the clients under `providers/` are
   separate modules, each with an `Enable()` option and, where it has a value
   to hand back, a `From(app)` accessor. A service that does not import `gox/postgres` never
   compiles pgx. CI proves it on every build.

## A JSON API, one import

```go
package main

import (
	"net/http"
	"os"

	"github.com/guilhermebr/gox"
)

func main() {
	a := gox.MustNew("hello", gox.HTTP())
	a.HandleFunc("GET /hello/{name}", func(w http.ResponseWriter, r *http.Request) {
		_ = gox.JSON(w, http.StatusOK, map[string]string{"hello": r.PathValue("name")})
	})
	if err := a.Run(); err != nil {
		os.Exit(1)
	}
}
```

Run it and you have structured JSON logs with request ids, traces, Prometheus
metrics on `:9090/metrics`, `/healthz` and `/readyz` on both ports (why a check
failed only on the admin one), pprof, a
per-request timeout and body limit, one error envelope for everything, and a
graceful drain on SIGTERM. You wrote none of that.

## A service with Postgres, two imports

```go
package main

import (
	"embed"
	"errors"
	"net/http"
	"os"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/guilhermebr/gox"
	"github.com/guilhermebr/gox/postgres"
)

//go:embed migrations/*.sql
var migrations embed.FS

type Config struct {
	gox.BaseConfig
	InvoiceTTL time.Duration `conf:"default:24h"`
}

func main() {
	var cfg Config
	a := gox.MustNew("billing",
		gox.WithConfig(&cfg),
		gox.HTTP(),
		postgres.Enable(postgres.WithMigrations(migrations)),
	)
	db := postgres.From(a)

	a.HandleFunc("GET /invoices/{id}", func(w http.ResponseWriter, r *http.Request) {
		var id string
		err := db.QueryRow(r.Context(), "SELECT id FROM invoices WHERE id = $1", r.PathValue("id")).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			gox.Error(w, r, gox.NotFound("invoice %s", r.PathValue("id")))
			return
		}
		if err != nil {
			gox.Error(w, r, err)
			return
		}
		_ = gox.JSON(w, http.StatusOK, map[string]string{"id": id})
	})

	if err := a.Run(); err != nil {
		os.Exit(1)
	}
}
```

With `BILLING_POSTGRES_URL` set: the pool pings at boot (a lazy pool never
reports healthy), the migration runs on a dedicated connection before
`/readyz` turns green, queries are traced, pool stats are exported, and the
pool closes last on shutdown.

A server-rendered HTML app on templ is the same shape with `gox/web`; see
`examples/web`.

To push changes to browsers without polling, `gox.HTTP(gox.WithSSE(...))`
serves topic-based server-sent events and `a.SSE().Publish` sends them, to
every replica with `postgres.SSETransport`; see `examples/sse`.

## The opinions

gox chooses once so you do not. Each choice has an ADR in `docs/decisions/`.

| gox chooses | because |
|---|---|
| `net/http` and the Go 1.22 `ServeMux` | models and people already know it; method and wildcard routing cover what routers were used for (ADR 0005) |
| `log/slog`, JSON in production, text in development | stdlib, structured, with request and trace ids stamped from the context |
| `ardanlabs/conf`, one env prefix per service, `--help` lists everything | one config pass, one source of truth, discoverable from the binary (ADR 0003) |
| OpenTelemetry traces and metrics, Prometheus on the admin port | every service on the same dashboards with the same metric names |
| coded errors with a public-safe message and one JSON envelope | clients see one shape from handlers and the framework alike; causes go to logs, never to clients (ADR 0004) |
| an explicit staged lifecycle, no DI container | start order is fixed by stage, readable, and shutdown is the exact reverse (ADR 0002) |
| pgx plus golang-migrate on a dedicated connection | plain SQL files and no ORM; the migration lock never takes a connection from the pool (ADR 0006) |
| templ, Alpine.js, HTMX 2, Tailwind standalone CLI, embedded hashed assets | one fixed stack for server-rendered HTML; no Node at build or run time (ADR 0007) |
| server-sent events with topics, fanned out over Postgres LISTEN/NOTIFY | push over plain HTTP with the auth the service already has, and no broker to run (ADR 0016) |
| sealed interfaces, string enums and `opt.Field`, checked by `exhaustive` and `gochecksumtype` | Go has no sum types, no enums and one "absent" value; one convention for each and a linter that fails the build when a case is missing (ADR 0019) |
| nested modules, one per feature | a consumer's module graph contains only what it imports (ADR 0000) |

## Escape hatches

- `gox.Component(c)` and `a.Add(c)` accept anything with `Name`, `Start` and
  `Stop`; implement `Run` for a blocking loop, `Ready` for readiness.
- `gox.WithMiddleware` appends to the chain; `gox.WithAuth` fills the auth
  slot; `gox.WithErrorMapper` translates your own sentinels.
- `a.Mux()` is the plain `*http.ServeMux`; `a.Handler()` is that mux behind
  the whole middleware chain, for tests that need no port.
- `pkg/*` is importable: `pkg/lifecycle`, `pkg/config`, `pkg/log`,
  `pkg/errors`, `pkg/health`, `pkg/admin`, `pkg/middleware`, `pkg/httpx`,
  `pkg/httpserver`, `pkg/httpclient`, `pkg/otel`, `pkg/sse`. Services rarely
  need them: the root re-exports what a service uses.
- Four `pkg/*` packages are the ones a service does import. `pkg/opt`:
  `opt.Field[T]` tells "not sent", "null" and a value apart in a PATCH body,
  and `opt.Set` builds the UPDATE from what was sent
  (`docs/recipes/patch-a-record.md`). `pkg/storage` and `pkg/mail`: the
  `Bucket`, `Message` and `Sender` types every storage or mail provider
  shares. `pkg/i18n`: server-side translations.

## Using the packages without the framework

A program that owns its `main` can take single packages and never call
`gox.New`. Nine are supported that way, with the same deprecation promise
as the rest of the public API (ADR 0020):

| Package | What it gives |
|---|---|
| `pkg/log` | the `slog.Logger` with level, format and request-scoped fields |
| `pkg/lifecycle` | staged start, reverse stop with a budget per component, periodic jobs |
| `pkg/health` | the liveness and readiness registry and its handlers |
| `pkg/errors` | coded errors, their HTTP status and the JSON envelope |
| `pkg/httpx` | `JSON`, `Error`, `Decode` and cursor pagination over `net/http` |
| `pkg/ratelimit` | a keyed token bucket, in memory, with no goroutine |
| `pkg/buildinfo` | the version, commit and date of the running build |
| `postgres/pgmigrate` | SQL migrations applied over one dedicated connection |
| `postgres/pgpool` | a pgx pool that is pinged before it is returned and closed when that fails |

They import neither the root package nor OpenTelemetry, and CI proves it
on every build. A program that imports them adds one `require` line (two
with `postgres/pgmigrate` or `postgres/pgpool`, which live in the
`postgres` module) and
links none of the framework's dependencies. `examples/standalone` is such a
program, built on five of them.

## Writing a feature package

Every feature has the same shape: `Config`, `Enable(opts...) gox.Option`,
`From(a) T`, `With*` options. Inside `Enable`, the `gox.Builder` gives you
`ConfigSection`, `Component`, `Setup`, `Finish`, `Middleware`,
`ErrorRenderer` and `Set`. `docs/features.md` walks through one.

Building blocks a service is made of (`postgres`, `jobs`, `jwt`, `openapi`, `web`) live at the
top level. Clients for third-party services live under `providers/`, one
module each (`providers/mailgun`, `providers/posthog`, `providers/resend`, `providers/s3`, `providers/stripe`, `providers/supabase`, `providers/temporal`, `providers/workos`; more cloud and SaaS APIs later).

## Start a service

```
go install github.com/guilhermebr/gox/cmd/gox@latest
gox new billing --module github.com/acme/billing --postgres --web
cd billing
export BILLING_POSTGRES_URL=postgres://user:pass@localhost:5432/billing?sslmode=disable
make run
```

`gox new` renders `cmd/<name>/main.go`, an example feature with a test,
`.env.example`, a Makefile, a distroless Dockerfile, a lint config, a CI
workflow, `AGENTS.md` and `CLAUDE.md`. `--postgres` adds a `migrations`
package and `postgres.Enable`; `--web` adds a templ layout, a home page and
embedded static assets. The result builds, tests, runs and answers
`/healthz` with zero edits; a test in this repository proves it on every
commit.

`gox new` ends by running `go mod tidy`. Its exit code tells a script how far
it got:

| Exit code | Meaning |
|---|---|
| 0 | The service is ready. |
| 1 | The files were not all written, for example because one already exists. |
| 2 | Bad usage: no name or an unknown flag. |
| 3 | The files are written, but `go mod tidy` failed. They are kept, and stderr lists the steps that finish the service. Do not run `gox new` again over them. |

## Documentation

- `llm.txt`: the complete reference for models, generated from source.
- `docs/guide.md`: build a service end to end.
- `docs/features.md`: write your own `Enable()`/`From()` package.
- `docs/benchmarks.md`: what the middleware chain and the SSE hub cost, and
  how to compare two versions.
- `docs/recipes/`: one complete, build-checked example per task.
- `AGENTS.md`: for agents working in this repository. Generated services
  get their own `AGENTS.md` and `CLAUDE.md` from the scaffold template.
- `examples/`: `minimal`, `http`, `postgres`, `sse`, `web`, and `standalone`
  (packages without the framework).

## Versioning

Semantic versioning per module: `v0.x.y` for the root, `postgres/v0.x.y`
for a feature. Public API is deprecated for one minor version before it is
removed.

## Utilities

`monetary` (exact money arithmetic) and `osrelease` (Linux distribution
detection) are plain libraries with no framework dependency.

## Contributing

See `CONTRIBUTING.md` and `AGENTS.md`. `make ci` is the bar.

Report a security problem privately, as `SECURITY.md` describes, not in an
issue.

## License

MIT. See `LICENSE`.
