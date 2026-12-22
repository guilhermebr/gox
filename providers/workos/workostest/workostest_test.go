package workostest_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/guilhermebr/gox/providers/workos"
	"github.com/guilhermebr/gox/providers/workos/workostest"
)

func claims() map[string]any {
	return map[string]any{
		"sub": "user_01", "sid": "session_01", "org_id": "org_1", "role": "admin",
		"permissions": []string{"invoices:read"}, "entitlements": []string{"audit-log"},
		"feature_flags": []string{"new-billing"}, "email": "ana@example.com",
	}
}

func TestSessionsAreFilledFromTheClaims(t *testing.T) {
	for name, c := range map[string]struct {
		s      *workos.Session
		bearer bool
	}{
		"NewSession":       {workostest.NewSession(claims()), true},
		"NewCookieSession": {workostest.NewCookieSession(claims()), false},
	} {
		s := c.s
		if s.UserID != "user_01" || s.ID != "session_01" || s.OrganizationID != "org_1" || s.Role != "admin" ||
			!slices.Equal(s.Permissions, []string{"invoices:read"}) || !slices.Equal(s.Entitlements, []string{"audit-log"}) ||
			!slices.Equal(s.FeatureFlags, []string{"new-billing"}) {
			t.Errorf("%s: fields = %+v", name, s)
		}
		var email string
		if ok, err := s.Claim("email", &email); !ok || err != nil || email != "ana@example.com" {
			t.Errorf("%s: email = %q, %v, %v", name, email, ok, err)
		}
		if strings.Count(s.AccessToken(), ".") != 2 {
			t.Errorf("%s: AccessToken() = %q, want the shape of a JWT", name, s.AccessToken())
		}
		if s.Bearer() != c.bearer {
			t.Errorf("%s: Bearer() = %v", name, s.Bearer())
		}
	}
}

func TestNewSessionWithoutClaimsIsStillASession(t *testing.T) {
	s := workostest.NewSession(nil)
	if s.UserID != "" || s.AccessToken() == "" || !s.Bearer() {
		t.Fatalf("session = %+v", s)
	}
}

func TestNewSessionPanicsOnClaimsNoTokenCouldCarry(t *testing.T) {
	for name, c := range map[string]map[string]any{
		"not JSON":         {"email": make(chan int)},
		"wrong claim type": {"permissions": "invoices:read"},
		"wrong sub":        {"sub": 123},
		"wrong flags":      {"feature_flags": "new-billing"},
	} {
		func() {
			defer func() {
				if msg, _ := recover().(string); !strings.HasPrefix(msg, "workostest: ") {
					t.Errorf("%s: panic = %q, want one naming workostest", name, msg)
				}
			}()
			workostest.NewSession(c)
		}()
	}
}

func TestWithSessionMakesTheRequestAuthenticated(t *testing.T) {
	want := workostest.NewSession(claims())
	r := workostest.WithSession(httptest.NewRequest(http.MethodGet, "/", nil), want)
	if got, ok := workos.SessionFrom(r); !ok || got != want {
		t.Fatalf("SessionFrom = %v, %v", got, ok)
	}
	rec := httptest.NewRecorder()
	workos.RequireSession(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })(rec, r)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("RequireSession = %d", rec.Code)
	}
}

func TestWithANilSessionTheRequestIsAnonymous(t *testing.T) {
	r := workostest.WithSession(httptest.NewRequest(http.MethodGet, "/", nil), nil)
	if s, ok := workos.SessionFrom(r); ok || s != nil {
		t.Fatalf("SessionFrom = %v, %v", s, ok)
	}
	rec := httptest.NewRecorder()
	workos.RequireSession(func(http.ResponseWriter, *http.Request) { t.Error("the handler ran") })(rec, r)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("RequireSession = %d", rec.Code)
	}
}

func TestEndSessionClearsTheCookieOfATestRequest(t *testing.T) {
	r := workostest.WithSession(httptest.NewRequest(http.MethodDelete, "/session", nil), workostest.NewCookieSession(claims()))
	rec := httptest.NewRecorder()
	if u := workos.EndSession(rec, r, "https://shop.example/"); u != "" {
		t.Errorf("logout URL = %q, want none: there is no WorkOS session to end", u)
	}
	if ck := rec.Result().Cookies(); len(ck) != 1 || ck[0].Name != "wos_session" || ck[0].MaxAge >= 0 {
		t.Errorf("cookies = %v, want wos_session cleared", ck)
	}
}
