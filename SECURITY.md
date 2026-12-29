# Security policy

## Supported versions

gox is a multi-module repository and each module is versioned on its own
(`vX.Y.Z` for the root, `<module>/vX.Y.Z` for the others; the
[tags](https://github.com/guilhermebr/gox/tags) list them). Security fixes go
into the latest released version of each module, as a new release of that
module. Older versions get no backports: upgrade to the latest one.

A module that has no release yet is fixed on `main`.

## Reporting a vulnerability

Please do not open a public issue or pull request for a security problem.

Report it privately through GitHub:
[Report a vulnerability](https://github.com/guilhermebr/gox/security/advisories/new)
(the "Security" tab of the repository, then "Report a vulnerability"). Only
the maintainers see the report.

Include what you can of:

- the module and version, or the commit, you tested;
- what an attacker can do and what they need for it;
- the steps or a small program that shows it.

You should get an answer within seven days. If the report is confirmed, the
fix is developed in a private advisory, released, and then the advisory is
published with credit to you, unless you prefer not to be named.

## Scope

In scope: the code in this repository, the services `gox new` generates, and
the defaults both ship with.

A vulnerability in a dependency is best reported to that project. Tell us too
when gox's use of the dependency makes it reachable, or when a module pins a
vulnerable version: `govulncheck` runs on every pull request and every night,
so most of these are already known.
