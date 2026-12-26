# 0018 — Tests through the chain, a migration generator, recipes found by version

Date: 2026-12-02
Status: accepted

## Context

Full-stack frameworks ship three conveniences a service author misses on
gox: a test client that exercises the whole request path, generators for
the files that follow a naming rule, and documentation that matches the
installed version. Each can be had without giving up plain `net/http`,
plain SQL or the standard `testing` package.

Before this, a handler test served `a.Mux()`, which skips the middleware
chain. Testing auth, the 404 envelope or a `gox/web` page meant picking a
free port, running the app in a goroutine and waiting for readiness.

## Decision

- **`a.Handler()`** returns what the public server serves: the mux behind
  the whole chain. Tests serve it with `net/http/httptest`. There is no gox
  test client and no assertion library: the request is an `*http.Request`,
  the response an `*httptest.ResponseRecorder`, and the comparison is Go.
  Components are not started, so a handler takes its dependencies through
  `Register(a, deps...)` as before.
- **`gox migration <name>`** writes the next numbered `.up.sql` and
  `.down.sql` pair, keeping the width the directory already uses. It writes
  files and nothing else: migrations are embedded by glob, so there is no
  registry to edit and no code to generate. A lock file in the directory
  keeps simultaneous runs from taking the same number; it was preferred over
  an OS file lock, which needs code per platform. A killed run can leave it
  behind, and the next one says which file to delete.
- **Recipes are read from the module cache.** `docs/recipes` and `llm.txt`
  are part of the root module, so a generated service's `AGENTS.md` locates
  both with `go list -m -f '{{.Dir}}'` and an agent reads the files for the
  version in `go.mod`.
- **A test checklist** in the generated `AGENTS.md` names the boundaries to
  cover per endpoint: no credentials, not allowed, invalid input, happy
  path.

## Rejected

- **A `goxtest` client with chained assertions.** It would be a second way
  to do what `httptest` does and a vocabulary to learn.
- **A route listing command.** `a.Mux()` is a `*http.ServeMux`, which cannot
  enumerate its patterns, and features register on it directly. A list built
  from `a.HandleFunc` alone would be incomplete, which is worse than none.
- **Generators for handlers, jobs or components.** They have no naming rule
  to get wrong and no registry; a recipe is the better starting point.
- **Fakes for River or Temporal.** Both ship their own test packages.
- **An ORM, a schema builder, own request and response types, services
  fetched from the request context.** These replace the standard library
  or hide wiring, which is what gox exists to avoid (ADR 0002, ADR 0005).

## Consequences

- `a.Handler()` is public API and stays stable.
- A test that needs a started component (a real pool, the SSE transport)
  still runs the app on a port.
