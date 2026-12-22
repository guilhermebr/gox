package workos

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	sdk "github.com/workos/workos-go/v10"

	"github.com/guilhermebr/gox/providers/workos/internal/testhook"
)

// TestHooks is for the workostest package only: use workostest.NewSession
// and workostest.WithSession. Its argument cannot be built outside this
// module, so no application can make a Session from an unverified token.
func TestHooks(testhook.Key) (newSession func(accessToken string, bearer bool) (*Session, error), withSession func(*http.Request, *Session) *http.Request) {
	return sessionFromUnverified, requestWithSession
}

// sessionFromUnverified builds the session the SDK's verification would
// lead to, without verifying anything.
func sessionFromUnverified(accessToken string, bearer bool) (*Session, error) {
	raw, err := tokenPayload(accessToken)
	if err != nil {
		return nil, fmt.Errorf("workos: access token payload: %w", err)
	}
	// Stricter than sessionOf, which ignores a sub or feature_flags that does
	// not fit: in a test that is a mistake in the claims.
	var c struct {
		sdk.JWTClaims
		Sub          string   `json:"sub"`
		FeatureFlags []string `json:"feature_flags"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("workos: access token claims: %w", err)
	}
	return sessionOf(&sdk.AuthenticateSessionResult{
		Authenticated: true, SessionID: c.SessionID, OrganizationID: c.OrganizationID,
		Role: c.Role, Permissions: c.Permissions, Entitlements: c.Entitlements,
	}, accessToken, bearer), nil
}

func requestWithSession(r *http.Request, s *Session) *http.Request {
	// The feature carries what EndSession needs to clear the cookie.
	st := &state{f: &feature{cfg: &Config{CookieName: "wos_session"}}, session: s}
	return r.WithContext(context.WithValue(r.Context(), sessionKey{}, st))
}
