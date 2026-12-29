# 0020 — Packages supported without the framework

Date: 2026-12-28
Status: accepted

## Context

`gox.New` is the way a service is meant to use gox: one import, and
lifecycle, config, logging, telemetry, health and HTTP come wired together.
Some programs cannot take that deal. They own their `main`, their
configuration and their servers already, or they are not HTTP services at
all, and what they want is one piece: the logger, the shutdown order, the
health registry.

The pieces have always been importable, since they live under `pkg/`. What
was missing is a statement of which of them are meant to be used that way.
Without one, every `pkg/*` package is either an accident a program depends
on at its own risk or a promise nobody decided to make.

Go's module rules make the cost low. The packages under `pkg/` are part of
the root module, so importing one requires `github.com/guilhermebr/gox`.
But only the packages a program imports are compiled, and the module graph
is pruned: a program that imports packages from the list below gets one
`require` line, a two-line `go.sum`, and a binary with no OpenTelemetry, no
`ardanlabs/conf` and no Prometheus in it.

## Decision

- **Two ways to adopt gox.** The framework: `gox.New` builds the service.
  Standalone: a program that owns its `main` imports single packages and
  never calls `gox.New`. Both are supported.
- **Standalone support covers a list, not all of `pkg/`.** The list is:

  | Package | What it gives a program on its own |
  |---|---|
  | `pkg/log` | the `slog.Logger` with level, format and request-scoped fields |
  | `pkg/lifecycle` | `Manager`: staged start, reverse stop with a budget per component, the first fatal error; `Periodic` |
  | `pkg/health` | the liveness and readiness registry and its handlers |
  | `pkg/errors` | coded errors, their HTTP status and the JSON envelope |
  | `pkg/httpx` | `JSON`, `Error`, `Decode` and cursor pagination over `net/http` |
  | `pkg/ratelimit` | a keyed token bucket, in memory, with no goroutine |
  | `pkg/buildinfo` | the version, commit and date of the running build |
  | `postgres/pgmigrate` | SQL migrations applied over one dedicated connection, with errors that never carry the URL |
  | `postgres/pgpool` | a pgx pool opened from a URL or a parsed configuration, pinged before it is returned and closed when the ping fails |

  Every other `pkg/*` package stays what it was: importable, used by the
  root, and free to change with it.
- **A listed package imports neither the root package nor OpenTelemetry**,
  directly or through another package. It may import other listed packages
  and the standard library; one in a feature module also imports what that
  feature is built on, as `postgres/pgmigrate` does with pgx and
  golang-migrate. `make check-deps` proves it for each one and for
  `examples/standalone`, a binary built on five of them without `gox.New`.
- **The stability promise is the one the root makes.** Public API of a
  listed package is deprecated for one minor version of its module before
  it is removed or changed incompatibly. That includes behavior a
  standalone program relies on and the framework does not, for example
  that `log.New` never installs the logger as the `slog` default.
- **The framework consumes the same packages.** The root builds its logger
  with `pkg/log`, runs its components on `pkg/lifecycle.Manager`, and so
  on. There is no second implementation for standalone use, so a fix
  reaches both and the framework's tests exercise what standalone programs
  import.
- **A package joins the list in the change that makes it qualify**: a row
  here, a `check-deps` line, a use in `examples/standalone` when it fits
  one, and its mention in the README. A package in a feature module (one
  with its own `go.mod`) can join under the same rules. Its module still
  requires the root, for the feature package next to it, but a program
  that imports only the listed package gets neither the root nor
  OpenTelemetry in its `go.mod` or its binary: the module graph is pruned
  to what the imported packages need. Their checksums do show up in its
  `go.sum`.

## Consequences

- Changing a listed package is now a public API change even when no
  framework user would notice. The root cannot, for example, start
  depending on `log.New` setting the `slog` default.
- A listed package cannot take a convenience that needs telemetry or the
  configuration loader. What needs them goes behind an interface or an
  option the caller fills, or in a package outside the list.
- The promise is about the import graph and the API, not about wiring. A
  standalone program reads its own configuration, handles its own signals
  and decides its own start order; `examples/standalone` shows one way.
- A standalone program still requires the root module, so a root release
  that raises the minimum Go version raises it for that program too.
- `check-deps` gained a package-level mode (`no-import`). The module-level
  modes cannot see this rule, because a binary that imports only `pkg/log`
  still lists the root module as a dependency.
