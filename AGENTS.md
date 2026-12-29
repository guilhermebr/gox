# AGENTS.md — working inside the gox repository

This file is for AI agents (and humans) editing gox itself. For agents
building a *service on* gox, see the `AGENTS.md` that `gox new` puts in
every generated service (source: `cmd/gox/internal/scaffold/_template/base/AGENTS.md`)
and `llm.txt`.

## What gox is

An opinionated Go service framework: a root package that is the one import
for a plain HTTP service, plus feature packages opted in by import
(`postgres`, `jobs`, `jwt`, `openapi`, `web` and the clients under
`providers/`). Read `docs/guide.md` for the
design, `docs/features.md` for how feature packages plug in, and
`docs/decisions/` for why each choice was made.

## Layout and dependency direction (lint-enforced)

```
gox.go builder.go app.go run.go http.go sse.go errors.go helpers.go   root package
pkg/lifecycle config log errors health admin middleware httpx httpserver httpclient otel storage mail i18n sse opt ratelimit buildinfo
postgres/ jobs/ jwt/ openapi/ web/ feature packages, one module each
providers/<name>/                  third-party service clients (mailgun, posthog, resend, s3, stripe, supabase, temporal, workos), one module each, same rules as features
examples/                          runnable examples, one module
cmd/gox/                           CLI: `gox new` (scaffolder; template under internal/scaffold/_template), `gox migration` (next numbered SQL pair) and `gox docs` (llm.txt generator)
docs/llm/                          fragments assembled into llm.txt
docs/decisions/                    ADRs
docs/benchmarks.md                 what the benchmarks measure and a baseline
docs/recipes/                      copy-pasteable tasks (build-checked)
```

- root → `pkg/*`, stdlib, `ardanlabs/conf`, OpenTelemetry only.
- feature packages → root + `pkg/*` + their own dependency; never each other.
- `pkg/*` → other `pkg/*`, stdlib, third-party; never the root or a feature.
- `monetary`, `osrelease`, `pkg/buildinfo`, `pkg/ratelimit` → stdlib only.
- `pkg/buildinfo`, `pkg/errors`, `pkg/health`, `pkg/httpx`, `pkg/lifecycle`, `pkg/log`, `pkg/ratelimit` are supported without `gox.New` (ADR 0020): they import each other and the stdlib, never the root or OpenTelemetry, and their API is public on its own. `make check-deps` proves the imports. `postgres/pgmigrate` and `postgres/pgpool` are supported the same way: they and `postgres/internal/*` import pgx and golang-migrate but never the root, `pkg/*`, the `postgres` package or OpenTelemetry (depguard rule `postgres-standalone`).
- depguard enforces this (`.golangci.yml`); `make check-lint-rules` proves the rules fire.
- `gosec` checks what ships: tests are excluded, and the developer tools under `cmd/` and `scripts/` have the file path and permission rules off. A finding judged safe gets `//nolint:gosec // G123: reason` on its line; anything else is fixed. The preset `gox new` writes runs `gosec` too, with tests excluded.
- `exhaustive` and `gochecksumtype` make a switch over an enum or a sealed interface name every case; the same proof covers them, for this repository and for the preset `gox new` writes.

## How to run checks

```
make ci              # everything CI runs on every PR except integration and vulncheck: fmt-check vet lint build test generate-check llm-check check-recipes check-deps check-lint-rules tidy-check
make build           # compile and link every package in every module; writes no binaries
make test            # race tests, every module
make test-integration# needs DATABASE_URL pointing at a throwaway postgres database the tests own; CI provides one
make lint            # golangci-lint v2 with the shared .golangci.yml
make fmt             # gofumpt + goimports
make generate        # templ generate for examples/web (CLI pinned to web/go.mod)
make llm             # regenerate llm.txt after any public API or config change
make tidy            # go mod tidy in every module; CI fails when a go.mod or go.sum is not tidy
make vulncheck       # govulncheck in every module; CI runs it on every PR and nightly
make bench           # HTTP, SSE and rate limiter benchmarks; not part of CI, compare two versions with docs/benchmarks.md
make check-published # build the released versions from the module proxy, outside the checkout; runs on tags and nightly, not on PRs
```

The scaffold template lives in `cmd/gox/internal/scaffold/_template/{base,postgres,web}`
(a leading underscore keeps Go tooling out of it; `all:_template` embeds it).
`.tmpl` files are Go text templates over `scaffold.data`; `__name__` in a
path becomes the service name. templ files there ship with their generated
`_templ.go` (regenerate with `templ generate -path cmd/gox/internal/scaffold/_template/web`
after changing them). `TestGeneratedServiceBuildsTestsAndAnswersHealthz`
renders `--web` and `--postgres --web` against the working tree and runs
them; keep it green.

`make ci` must be green before a phase or a PR is considered done.

## Rules

- Test first. Every exported function has a test that failed before the code existed.
- Every exported identifier has a doc comment; the first sentence ends up in `llm.txt`, so make it the useful one.
- One way to do each thing. Do not add an alias, a second constructor, or an option that duplicates config.
- Every panic and startup error names the fix: `gox: postgres.From called but postgres.Enable() was not passed to gox.New`, `BILLING_POSTGRES_URL is required`.
- Config: fields on structs with `conf` tags; no direct `os.Getenv`. Help text must not contain commas (conf splits tag options on commas).
- Errors wrap with the package prefix: `fmt.Errorf("postgres: connect: %w", err)`.
- Context is the first parameter, never stored in a struct.
- Commit per logical step with a single-line message. No attribution footers.

## Adding a feature package

1. `mkdir <name> && go mod init github.com/guilhermebr/gox/<name>`; add `require github.com/guilhermebr/gox <latest tag>`; add `./<name>` to `go.work`, which is what makes the working tree win locally. Do not add a `replace` back to the root: Go ignores a replace in a dependency's go.mod, so a module that needs one is broken for everyone who imports it by version.
2. `Config` struct with `conf` tags and a `Validate() error`.
3. `Enable(opts ...Option) gox.Option` that calls `b.ConfigSection("<NAME>", cfg, "<name>.Enable()")` and registers a `b.Component(stage, factory)` (or `b.Setup` for a value with no lifecycle, `b.Finish` to decorate another feature's output, `b.Middleware` for request middleware, `b.ErrorRenderer` for error output).
4. `From(a *gox.App) T` implemented as `gox.MustValue[T](a, key{}, "<name>.From", "<name>.Enable()")`.
5. Tests through a real `gox.New`, an example under `examples/`, a depguard rule in `.golangci.yml`, a line in `cmd/gox/main.go`'s spec so `llm.txt` documents it, a probe line in the Makefile's `check-deps`, and an ADR.

## Releasing a module

Modules are versioned independently and tagged `<module>/vX.Y.Z` (the root is
plain `vX.Y.Z`). The order matters, because a nested module cannot reference a
root version that is not fetchable yet. The root requires no other module of
this repository and the nested modules require only the root, so the order is
always the root first, then the nested modules in any order. A nested module
that needs nothing new from the root keeps its requirement and is tagged alone:

1. Tag and push the root: `git tag v0.2.0 && git push origin v0.2.0`.
2. In each module to release, point it at that version
   (`go mod edit -dropreplace=github.com/guilhermebr/gox -require=github.com/guilhermebr/gox@v0.2.0`),
   commit, then tag `<module>/v0.2.0` and push.
3. Prove it resolves outside the workspace: `GOWORK=off go build ./...` in the
   module. `make ci` runs under `go.work` and will pass either way, so it
   cannot tell you whether a tag works.
4. After the tags are pushed, `make check-published` builds what users get:
   each released module with only its own requirements, all of them together,
   and the services `gox new` generates, from the module proxy and with no
   `go.work` or `replace`. The "Published modules" workflow runs it on every
   release tag and every night. A published tag never changes; fix a broken
   one with a new version.

Released so far: root at `v0.9.0`; `postgres` at `v0.5.0`; `web` at
`v0.1.2`; `monetary` at `v0.2.0`; `jwt`, `openapi` at `v0.1.2`; `jobs`,
`providers/posthog`, `providers/s3`, `providers/temporal` at `v0.1.3`;
`providers/workos` at `v0.1.7`; `providers/resend` at `v0.1.1`; `osrelease`,
`providers/mailgun`, `providers/stripe`, `providers/supabase` at `v0.1.0`.
Only `examples` has no tag: it is not released. `postgres`,
`providers/mailgun`, `providers/stripe` and `providers/supabase` require root
`v0.8.0`; `monetary` and `osrelease` do not require the root; the other
released modules still require root `v0.2.2`.

## Never

- Never add uber-go/fx, dig, wire, a third-party router, or an ORM.
- Never import a heavy dependency from the root or from `pkg/*`.
- Never use build tags, `init()` registration, or blank imports as an opt-in mechanism.
- Never edit `llm.txt` by hand; edit `docs/llm/*.md` or the source and run `make llm`.
- Never silently break a public API; deprecate for one minor version first.
