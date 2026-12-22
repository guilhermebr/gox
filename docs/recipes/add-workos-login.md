# Add sign-in with WorkOS (AuthKit sessions)

```go path=main.go
package main

import (
	"net/http"
	"os"

	"github.com/guilhermebr/gox"
	"github.com/guilhermebr/gox/providers/workos"
)

func main() {
	// SHOP_WORKOS_API_KEY, SHOP_WORKOS_CLIENT_ID, SHOP_WORKOS_REDIRECT_URI
	// (https://shop.example/auth/callback) and SHOP_WORKOS_COOKIE_PASSWORD
	// (32+ bytes). WithSessions authenticates every request from the sealed
	// session cookie or a bearer access token, refreshes an expired access
	// token once, and rotates the cookie.
	a := gox.MustNew("shop", gox.HTTP(), workos.Enable(workos.WithSessions()))

	a.HandleFunc("GET /auth/login", workos.Login(a))       // ?return_to=/invoices (local paths only)
	a.HandleFunc("GET /auth/callback", workos.Callback(a)) // the redirect URI
	a.HandleFunc("GET /auth/logout", workos.Logout(a))
	// A single-page app signs out with a fetch and navigates to the URL itself.
	a.HandleFunc("DELETE /session", func(w http.ResponseWriter, r *http.Request) {
		_ = gox.JSON(w, http.StatusOK, map[string]string{"logoutUrl": workos.EndSession(w, r, "https://shop.example/")})
	})

	a.HandleFunc("GET /me", workos.RequireSession(func(w http.ResponseWriter, r *http.Request) {
		s, _ := workos.SessionFrom(r)
		_ = gox.JSON(w, http.StatusOK, map[string]any{
			"user": s.UserID, "organization": s.OrganizationID, "role": s.Role, "permissions": s.Permissions,
		})
	}))

	// Users in several organizations: re-grant the session into another one.
	a.HandleFunc("PUT /session/organization/{id}", workos.RequireSession(func(w http.ResponseWriter, r *http.Request) {
		s, err := workos.SwitchOrganization(w, r, r.PathValue("id")) // the new session; the cookie is rotated
		if err != nil {
			gox.Error(w, r, err)
			return
		}
		_ = gox.JSON(w, http.StatusOK, map[string]string{"organization": s.OrganizationID})
	}))

	// Identity events. Set SHOP_WORKOS_WEBHOOK_SECRET.
	a.HandleFunc("POST /webhooks/workos", func(w http.ResponseWriter, r *http.Request) {
		event, err := workos.VerifyWebhook(a, r)
		if err != nil {
			gox.Error(w, r, err)
			return
		}
		a.Log().InfoContext(r.Context(), "identity event", "event", event.Event, "id", event.ID)
		w.WriteHeader(http.StatusNoContent)
	})

	if err := a.Run(); err != nil {
		os.Exit(1)
	}
}
```

`workos.From(a)` is the official SDK client for everything else (organizations,
memberships, invitations, widgets). A service that shares its session cookie
with an application on another WorkOS SDK plugs its layout in with
`workos.WithSessionCodec`.

`s.AccessToken()` is the verified access token, to forward to another service
as `Authorization: Bearer`; `s.Claim("email", &email)` reads a claim a JWT
template added; `s.Bearer()` is false when the session cookie authenticated
the request. `providers/workos/README.md` has the examples, and
`providers/workos/workostest` builds sessions for tests.

Access tokens are verified against the issuer AuthKit signs with,
`https://api.workos.com/user_management/<client id>` (the same path under
`SHOP_WORKOS_BASE_URL` against an emulator), so a single-application AuthKit
environment needs no `SHOP_WORKOS_ISSUER`. Set it to the tokens' exact `iss`
when that differs: a custom auth domain, a non-default application of a
multi-application environment (its tokens name the default application's
client id), a `BASE_URL` that is a proxy rather than an emulator, or an
environment that still issues `https://api.workos.com/` (the pre-v0.1.1
default). A rejected session is logged at warn with the SDK's reason and both
`issuer` and `token_issuer`; `invalid_jwt` with different values means
`SHOP_WORKOS_ISSUER` should be `token_issuer`. The SDK refuses valid tokens the
same way when it has no signing key for them: it drops its cached keys five
minutes after the last successful fetch and, after a failed fetch (an outage, a network
blip), refuses every token for 30 seconds. The provider then fetches the key
set itself and repeats the SDK's checks; a token that passes them keeps its
session cookie (warning `workos keys unreachable; session kept` or `workos
keys missing in the SDK; session kept` once per fetch), so users are not
signed out: requests are anonymous meanwhile and sessions resume, with a
normal refresh, once the SDK has the keys again.
