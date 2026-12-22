// Package workostest builds authenticated requests for the tests of an
// application that reads workos sessions, without a WorkOS environment, a
// signing key or the session middleware.
package workostest

import (
	"encoding/base64"
	"encoding/json"
	"net/http"

	"github.com/guilhermebr/gox/providers/workos"
	"github.com/guilhermebr/gox/providers/workos/internal/testhook"
)

var newSession, withSession = workos.TestHooks(testhook.Key{})

// NewSession is a session as the provider builds it from a verified bearer
// access token carrying the claims (Bearer() answers true). The claims sub,
// sid, org_id, role, permissions, entitlements and feature_flags fill the
// session's fields; every claim is readable with Claim. The token is
// unsigned: for tests only. It panics on claims no access token could carry,
// such as permissions that are not a list of strings.
func NewSession(claims map[string]any) *workos.Session {
	return build(claims, true)
}

// NewCookieSession is NewSession for a session authenticated from the
// cookie: Bearer() answers false. Set User on the result when the code under
// test reads the profile.
func NewCookieSession(claims map[string]any) *workos.Session {
	return build(claims, false)
}

// WithSession returns r carrying s, so workos.SessionFrom(r) answers it; a
// nil s is an anonymous request. Give the request to the handler, or to an
// app without workos.WithSessions: that middleware authenticates the request
// again and replaces the session.
func WithSession(r *http.Request, s *workos.Session) *http.Request {
	return withSession(r, s)
}

func build(claims map[string]any, bearer bool) *workos.Session {
	if claims == nil {
		claims = map[string]any{}
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		panic("workostest: the claims are not JSON: " + err.Error())
	}
	enc := base64.RawURLEncoding
	s, err := newSession(enc.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))+"."+enc.EncodeToString(payload)+".", bearer)
	if err != nil {
		panic("workostest: the claims do not fit an access token: " + err.Error())
	}
	return s
}
