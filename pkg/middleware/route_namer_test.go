package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/guilhermebr/gox/pkg/middleware"
)

// subRouter stands in for a generated API server mounted under "/".
type subRouter struct{}

func (subRouter) ServeHTTP(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }

func (subRouter) RoutePattern(r *http.Request) string {
	if r.URL.Path == "/orders/42" {
		return r.Method + " /orders/{id}"
	}
	return ""
}

func TestRouteCaptureAsksARouteNamerForItsPattern(t *testing.T) {
	mux := http.NewServeMux()
	mux.Handle("/", subRouter{})
	var got string
	h := middleware.RouteCapture(mux.Handler)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = middleware.Route(r)
		mux.ServeHTTP(w, r)
	}))

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/orders/42", nil))
	if got != "GET /orders/{id}" {
		t.Errorf("route the handler knows: got %q, want %q", got, "GET /orders/{id}")
	}

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/random/"+"x", nil))
	if got != "/" {
		t.Errorf("route the handler does not know: got %q, want the mux pattern %q", got, "/")
	}
}

func TestRouteCaptureDoesNotSeeARouteNamerBehindAWrapper(t *testing.T) {
	mux := http.NewServeMux()
	mux.Handle("/api/", http.StripPrefix("/api", subRouter{}))
	var got string
	h := middleware.RouteCapture(mux.Handler)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = middleware.Route(r)
		mux.ServeHTTP(w, r)
	}))

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/orders/42", nil))
	if got != "/api/" {
		t.Errorf("wrapped handler: got %q, want the mount pattern %q", got, "/api/")
	}
}
