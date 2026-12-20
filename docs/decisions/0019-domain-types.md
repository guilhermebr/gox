# 0019 — Domain types: tri-state fields, typed jsonb, exhaustiveness by lint

Date: 2026-12-07
Status: accepted

## Context

A service with a large domain (unions, enums, PATCH-heavy resources, many
jsonb columns) runs into three things Go does not give: sum types with
exhaustive matching, enums, and a difference between "not sent" and "null".
A framework cannot add them to the language; it can pick one convention for
each and make the tools enforce it.

## Decision

- **`pkg/opt.Field[T]`**, not pointers and not a root re-export: one import
  path for one type. `opt.Set` and `opt.Merge` build the SET list and the
  jsonb merge from the fields that were sent. The converters to and from
  the optional types a code generator emits are structural (method sets),
  so `pkg/opt` imports nothing.
- **`postgres.JSONB[T]`** mirrors `sql.Null[T]` (`V`, `Valid`).
- **Exhaustiveness is lint**: `exhaustive` and `gochecksumtype` are on in
  this repository and in the preset every generated service gets, with
  `default-signifies-exhaustive`, so a `default` clause is the explicit
  opt-out. `make check-lint-rules` proves both fire.
- **No enum generator.** A string type, its constants and one `Valid`
  method, checked by `exhaustive`.
- **Route names through `middleware.RouteNamer`.** A handler that routes
  requests itself (a generated API server, a proxy) tells route capture its
  pattern. Without it every route of a mounted handler is logged as the
  mount prefix. The check is a type assertion on the handler the mux
  resolved, so a handler wrapped at the mount point is not asked.
- **`gox.MethodNotAllowed`** is public so such a handler answers 405 the
  way the mux does.

## Consequences

- A `default` clause silently opts a switch out of the exhaustiveness
  check. The convention (no default on domain switches) is documented, not
  enforced.
- A service that copies the preset into existing code has to settle every
  enum switch it already has: name the missing members or add a `default`.
- `postgres.JSONB[T]` drops the keys T has no field for on the next write;
  a column shared with another writer is updated with `opt.Merge` instead.
