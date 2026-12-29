package workos

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	sdk "github.com/workos/workos-go/v10"
)

func (f *feature) writeCookie(w http.ResponseWriter, r *http.Request, data *sdk.SessionData) error {
	sealed, err := f.codec.Seal(data, f.cfg.CookiePassword)
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: Secure is decided per request by f.secure
		Name: f.cfg.CookieName, Value: sealed, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: f.secure(r), MaxAge: int(f.cfg.CookieMaxAge.Seconds()),
	})
	return nil
}

func (f *feature) clearCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: f.cfg.CookieName, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: f.secure(r), MaxAge: -1}) //nolint:gosec // G124: Secure is decided per request by f.secure
}

func (f *feature) secure(r *http.Request) bool {
	switch f.cfg.SecureCookies {
	case "true":
		return true
	case "false":
		return false
	}
	return f.production || r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// sdkPassword seals the transient values handed to the SDK; bearer-only
// services have no cookie password, and nothing sealed with it leaves the
// process.
func (f *feature) sdkPassword() string {
	if f.cfg.CookiePassword != "" {
		return f.cfg.CookiePassword
	}
	return "gox-workos-transient-seal-password-0000"
}

// tokenClaims decodes the payload of an access token the SDK has already
// verified, keeping each claim raw.
func tokenClaims(accessToken string) map[string]json.RawMessage {
	raw, err := tokenPayload(accessToken)
	if err != nil {
		return nil
	}
	var claims map[string]json.RawMessage
	_ = json.Unmarshal(raw, &claims)
	return claims
}

// peekedClaims are claims read from an access token without verifying it,
// to explain in the logs why it was refused.
type peekedClaims struct {
	Iss string `json:"iss"`
}

func peekClaims(accessToken string) peekedClaims {
	var claims peekedClaims
	if raw, err := tokenPayload(accessToken); err == nil {
		_ = json.Unmarshal(raw, &claims)
	}
	return claims
}

// tokenPayload is the decoded payload segment of a JWT, unverified.
func tokenPayload(accessToken string) ([]byte, error) {
	parts := strings.Split(accessToken, ".")
	if len(parts) != 3 {
		return nil, errors.New("not a JWT")
	}
	return base64.RawURLEncoding.DecodeString(parts[1])
}
