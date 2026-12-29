# Changelog

Versions are the `providers/workos/vX.Y.Z` tags.

## Unreleased

### Fixed

- `Callback` deletes the state cookie with the attributes `Login` set it
  with (`Secure`, `HttpOnly`, `SameSite`). With a `__Host-` or `__Secure-`
  cookie name a browser ignored the deletion, and the cookie stayed until it
  expired.

## v0.1.6

### Added

- `Session.AccessToken`: the verified access token the session was
  authenticated from, to forward the caller's identity.
- `Session.Claim`: any claim of that token, including those a WorkOS JWT
  template adds.
- `Session.Bearer`: whether the request was authenticated by its bearer token
  rather than by the session cookie.
- Package `workostest`: sessions and authenticated requests for an
  application's tests.
