# workos

WorkOS as a gox feature: the API client, AuthKit login, a session middleware
for the sealed cookie and for bearer access tokens, organization switching
and webhook verification. `docs/recipes/add-workos-login.md` is a complete
service; `llm.txt` lists the API and the `<PREFIX>_WORKOS_*` variables.

```go
a := gox.MustNew("shop", gox.HTTP(), workos.Enable(workos.WithSessions()))
```

## Reading the access token and its claims

`Session` hands out the access token the provider verified, so an application
never parses the `Authorization` header or the token itself.

Forward the caller's identity to another service, which verifies the token on
its own. For a cookie session this is the token sealed in the cookie, or the
fresh one when the request refreshed it:

```go
s, _ := workos.SessionFrom(r)
req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, "https://billing.example/invoices", nil)
if err != nil {
	return err
}
req.Header.Set("Authorization", "Bearer "+s.AccessToken())
```

The token is a credential: send it only to services you trust with it.
Printing or logging a `Session` does not show it.

Read the claims a WorkOS JWT template adds. With the template
`{"email": {{user.email}}, "email_verified": {{user.email_verified}}}`:

```go
var email string
var verified bool
if ok, err := s.Claim("email", &email); err != nil || !ok {
	return gox.PermissionDenied("the access token carries no email")
}
if _, err := s.Claim("email_verified", &verified); err != nil || !verified {
	return gox.PermissionDenied("the email is not verified")
}
```

`ok` is false for a claim that is absent or null; `err` is set when the claim
does not fit the variable. An API that accepts bearer tokens only refuses a
request the session cookie let in with `if !s.Bearer()`.

In tests, `workostest.NewSession(claims)` and
`workostest.NewCookieSession(claims)` build a session, and
`workostest.WithSession(r, s)` puts it in a request.
