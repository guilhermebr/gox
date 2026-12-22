// Package workos plugs WorkOS into a gox service: the API client, AuthKit
// login and callback handlers, a session middleware that verifies and
// refreshes the sealed session cookie, bearer access tokens, organization
// switching and webhook verification.
//
// # Reading the access token and its claims
//
// [Session.AccessToken] is the verified token the session was authenticated
// from, to forward the caller's identity to a service that verifies it on
// its own:
//
//	req.Header.Set("Authorization", "Bearer "+s.AccessToken())
//
// [Session.Claim] reads any claim of that token, such as the ones a WorkOS
// JWT template adds:
//
//	var email string
//	ok, err := s.Claim("email", &email)
//
// [Session.Bearer] tells a bearer token from the session cookie, for an API
// that accepts only the former. Package workostest builds sessions and
// authenticated requests for an application's own tests.
package workos
