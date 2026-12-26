package httpx_test

import (
	"bytes"
	"context"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/guilhermebr/gox/pkg/errors"
	"github.com/guilhermebr/gox/pkg/httpx"
	"github.com/guilhermebr/gox/pkg/log"
)

func TestJSONWritesStatusContentTypeAndBody(t *testing.T) {
	rec := httptest.NewRecorder()
	if err := httpx.JSON(rec, http.StatusCreated, map[string]int{"n": 1}); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusCreated {
		t.Fatalf("code = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content-type = %q", ct)
	}
	if body := strings.TrimSpace(rec.Body.String()); body != `{"n":1}` {
		t.Fatalf("body = %q", body)
	}
}

func TestErrorRendersEnvelopeWithRequestID(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req = req.WithContext(log.WithRequestID(req.Context(), "req-9"))

	httpx.Error(rec, req, errors.NotFound("invoice %s", "inv_1"))

	if rec.Code != http.StatusNotFound {
		t.Fatalf("code = %d", rec.Code)
	}
	var env errors.Envelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("body %q: %v", rec.Body, err)
	}
	if env.Code != "not_found" || env.Message != "invoice inv_1" || env.RequestID != "req-9" {
		t.Fatalf("envelope = %+v", env)
	}
}

func TestErrorAppliesMappersFromContext(t *testing.T) {
	errNoRows := stderrors.New("no rows")
	mapper := func(err error) error {
		if stderrors.Is(err, errNoRows) {
			return errors.Wrap(err, errors.CodeNotFound, "not found")
		}
		return err
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req = req.WithContext(httpx.WithMappers(req.Context(), mapper))

	httpx.Error(rec, req, errNoRows)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("code = %d body = %s", rec.Code, rec.Body)
	}
}

func TestErrorLogsServerErrorsWithTheCauseButNeverLeaksIt(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req = req.WithContext(log.WithContext(req.Context(), logger))

	httpx.Error(rec, req, stderrors.New("pq: password authentication failed"))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("code = %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "password") {
		t.Fatalf("body leaked the cause: %s", rec.Body)
	}
	if !strings.Contains(buf.String(), "password authentication failed") {
		t.Fatalf("the cause must be logged: %s", buf.String())
	}
	if !strings.Contains(buf.String(), `"level":"ERROR"`) {
		t.Fatalf("5xx must be logged at error level: %s", buf.String())
	}
}

// failureLine renders err with httpx.Error and returns the one line it logged.
func failureLine(t *testing.T, err error) map[string]any {
	t.Helper()
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req = req.WithContext(log.WithContext(req.Context(), logger))
	httpx.Error(httptest.NewRecorder(), req, err)
	var line map[string]any
	if uerr := json.Unmarshal(buf.Bytes(), &line); uerr != nil {
		t.Fatalf("log %q: %v", buf.String(), uerr)
	}
	return line
}

func TestErrorLogsTheSameErrorWhateverTheLanguageOfTheMessage(t *testing.T) {
	cause := stderrors.New("dial tcp 10.0.0.5:5432: connection refused")
	tests := []struct {
		name  string
		build func(msg string) error
		want  string
	}{
		{"wrapped cause", func(msg string) error {
			return errors.Wrap(cause, errors.CodeUnavailable, msg)
		}, cause.Error()},
		{"no cause", func(msg string) error {
			return errors.New(errors.CodeUnavailable, msg)
		}, "unavailable"},
		{"context around the coded error", func(msg string) error {
			return fmt.Errorf("load order: %w", errors.Wrap(cause, errors.CodeInternal, msg))
		}, "load order: " + cause.Error()},
		{"context equal to the message", func(string) error {
			return fmt.Errorf("load: %w", errors.New(errors.CodeInternal, "load"))
		}, "load: internal"},
		{"coded error inside a coded error", func(msg string) error {
			return errors.Wrap(fmt.Errorf("load order: %w", errors.Wrap(cause, errors.CodeInternal, msg)), errors.CodeUnavailable, msg)
		}, "load order: " + cause.Error()},
		{"joined errors", func(msg string) error {
			return stderrors.Join(errors.New(errors.CodeInternal, msg), cause, errors.New(errors.CodeUnavailable, msg))
		}, "internal\n" + cause.Error() + "\nunavailable"},
		{"empty message", func(string) error {
			return fmt.Errorf("load order: %w", errors.New(errors.CodeInternal, ""))
		}, "load order: internal"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, msg := range []string{"the service is unavailable", "o serviço está indisponível"} {
				if got := failureLine(t, tt.build(msg))["error"]; got != tt.want {
					t.Errorf("message %q: error = %q, want %q", msg, got, tt.want)
				}
			}
		})
	}
}

func TestErrorLogsTheFullTextBesideTheStableOne(t *testing.T) {
	inner := errors.Internal("ledger is closed")
	err := errors.Wrap(inner, errors.CodeUnavailable, "try again later")
	line := failureLine(t, err)
	if line["error"] != "internal" || line["code"] != "unavailable" {
		t.Fatalf("line = %v", line)
	}
	if line["error_message"] != "try again later: ledger is closed" {
		t.Fatalf("every message must stay in the log: %v", line)
	}

	line = failureLine(t, stderrors.New("disk full"))
	if _, ok := line["error_message"]; ok || line["error"] != "disk full" {
		t.Fatalf("an error with no public message has nothing to add: %v", line)
	}
}

func TestErrorDoesNotLogClientErrors(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req = req.WithContext(log.WithContext(req.Context(), logger))

	httpx.Error(rec, req, errors.InvalidArgument("bad"))
	if buf.Len() != 0 {
		t.Fatalf("4xx should not be logged by Error: %s", buf.String())
	}
}

type payload struct {
	Name string `json:"name"`
	Age  int    `json:"age"`
}

func TestDecodeStrictJSON(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"ana","age":3}`))
		var p payload
		if err := httpx.Decode(req, &p); err != nil {
			t.Fatal(err)
		}
		if p.Name != "ana" || p.Age != 3 {
			t.Fatalf("p = %+v", p)
		}
	})
	t.Run("unknown field is invalid argument", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"ana","nope":1}`))
		var p payload
		err := httpx.Decode(req, &p)
		if errors.CodeOf(err) != errors.CodeInvalidArgument {
			t.Fatalf("err = %v", err)
		}
		if !strings.Contains(err.Error(), "nope") {
			t.Fatalf("message should name the field: %v", err)
		}
	})
	t.Run("empty body", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(""))
		var p payload
		if err := httpx.Decode(req, &p); errors.CodeOf(err) != errors.CodeInvalidArgument {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("trailing data", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"a"} {"name":"b"}`))
		var p payload
		if err := httpx.Decode(req, &p); errors.CodeOf(err) != errors.CodeInvalidArgument {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("body over the limit", func(t *testing.T) {
		big := `{"name":"` + strings.Repeat("x", 100) + `"}`
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(big))
		req.Body = http.MaxBytesReader(httptest.NewRecorder(), req.Body, 10)
		var p payload
		err := httpx.Decode(req, &p)
		if errors.CodeOf(err) != errors.CodeInvalidArgument || !strings.Contains(err.Error(), "too large") {
			t.Fatalf("err = %v", err)
		}
		if errors.HTTPStatus(err) != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413", errors.HTTPStatus(err))
		}
	})
	t.Run("read failure after a complete value", func(t *testing.T) {
		cause := stderrors.New("connection reset")
		req := httptest.NewRequest(http.MethodPost, "/",
			io.MultiReader(strings.NewReader(`{"name":"a"}`), iotest.ErrReader(cause)))
		var p payload
		err := httpx.Decode(req, &p)
		if errors.CodeOf(err) != errors.CodeInvalidArgument || errors.HTTPStatus(err) != http.StatusBadRequest {
			t.Fatalf("err = %v, want an invalid-argument 400", err)
		}
		if !stderrors.Is(err, cause) {
			t.Fatalf("err = %v, want it to wrap the read failure", err)
		}
	})
}

// The size limit wins over every other problem, wherever in the body the
// problem is and however the body is split into reads.
func TestDecodeRequiresTheEndOfTheBodyWithinTheLimit(t *testing.T) {
	const limit = 8
	tests := []struct {
		name string
		body string
		want int // 0 means accepted
	}{
		{"one value", `{}`, 0},
		{"trailing whitespace at the limit", `{}` + " \t\r\n  ", 0},
		{"closing bracket", `{}]`, http.StatusBadRequest},
		{"closing brace", `{}}`, http.StatusBadRequest},
		{"comma", `{},`, http.StatusBadRequest},
		{"not JSON after the value", `{}x`, http.StatusBadRequest},
		{"second value", `{} {}`, http.StatusBadRequest},
		{"empty", ``, http.StatusBadRequest},
		{"only whitespace", `   `, http.StatusBadRequest},
		{"cut short", `{"a":`, http.StatusBadRequest},
		{"unknown field", `{"b":1}`, http.StatusBadRequest},
		{"value over the limit", `{"a":"test"}`, http.StatusRequestEntityTooLarge},
		{"whitespace over the limit", `{}` + strings.Repeat(" ", 7), http.StatusRequestEntityTooLarge},
		{"trailing data and over the limit", `{}]` + strings.Repeat(" ", 6), http.StatusRequestEntityTooLarge},
		{"invalid and over the limit", `]` + strings.Repeat(" ", 8), http.StatusRequestEntityTooLarge},
		{"unknown field and over the limit", `{"b":1}  `, http.StatusRequestEntityTooLarge},
		{"far over the limit", `{}` + strings.Repeat(" ", 4096), http.StatusRequestEntityTooLarge},
	}
	readers := []struct {
		name string
		wrap func(io.Reader) io.Reader
	}{
		{"whole", func(r io.Reader) io.Reader { return r }},
		{"byte by byte", iotest.OneByteReader},
	}
	for _, tt := range tests {
		for _, rd := range readers {
			t.Run(tt.name+"/"+rd.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, "/", rd.wrap(strings.NewReader(tt.body)))
				req.Body = http.MaxBytesReader(httptest.NewRecorder(), req.Body, limit)
				var v struct {
					A any `json:"a"`
				}
				err := httpx.Decode(req, &v)
				if tt.want == 0 {
					if err != nil {
						t.Fatalf("err = %v, want the body accepted", err)
					}
					return
				}
				if err == nil {
					t.Fatalf("body accepted, want %d", tt.want)
				}
				if errors.CodeOf(err) != errors.CodeInvalidArgument || errors.HTTPStatus(err) != tt.want {
					t.Fatalf("code = %s status = %d (%v), want invalid_argument %d",
						errors.CodeOf(err), errors.HTTPStatus(err), err, tt.want)
				}
			})
		}
	}
}

func TestWriteEnvelopeIsWhatMiddlewareUses(t *testing.T) {
	rec := httptest.NewRecorder()
	httpx.WriteEnvelope(rec, http.StatusServiceUnavailable, errors.Envelope{Code: "unavailable", Message: "draining"})
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("code = %d ct = %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	b, _ := io.ReadAll(rec.Body)
	if !strings.Contains(string(b), `"code":"unavailable"`) {
		t.Fatalf("body = %s", b)
	}
}

func TestMappersRoundTripThroughContext(t *testing.T) {
	if got := httpx.Mappers(context.Background()); got != nil {
		t.Fatalf("Mappers on empty ctx = %v", got)
	}
	m := func(err error) error { return err }
	ctx := httpx.WithMappers(context.Background(), m)
	if got := httpx.Mappers(ctx); len(got) != 1 {
		t.Fatalf("Mappers = %d", len(got))
	}
}

func TestErrorRendererHookReplacesTheEnvelope(t *testing.T) {
	renderer := func(w http.ResponseWriter, r *http.Request, status int, env errors.Envelope) bool {
		if r.Header.Get("Accept") != "text/html" {
			return false
		}
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(status)
		_, _ = w.Write([]byte("<h1>" + env.Code + "</h1>"))
		return true
	}
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req = req.WithContext(httpx.WithErrorRenderer(req.Context(), renderer))

	t.Run("html request gets the page", func(t *testing.T) {
		req.Header.Set("Accept", "text/html")
		rec := httptest.NewRecorder()
		httpx.Error(rec, req, errors.NotFound("gone"))
		if rec.Code != http.StatusNotFound || rec.Body.String() != "<h1>not_found</h1>" {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	})
	t.Run("renderer declines and the envelope is written", func(t *testing.T) {
		req.Header.Set("Accept", "application/json")
		rec := httptest.NewRecorder()
		httpx.Error(rec, req, errors.NotFound("gone"))
		if rec.Header().Get("Content-Type") != "application/json" || !strings.Contains(rec.Body.String(), `"code":"not_found"`) {
			t.Fatalf("%s %s", rec.Header().Get("Content-Type"), rec.Body)
		}
	})
	t.Run("WriteError is the entry point middleware uses", func(t *testing.T) {
		req.Header.Set("Accept", "text/html")
		rec := httptest.NewRecorder()
		httpx.WriteError(rec, req, http.StatusServiceUnavailable, errors.Envelope{Code: "unavailable", Message: "draining"})
		if rec.Body.String() != "<h1>unavailable</h1>" {
			t.Fatalf("%s", rec.Body)
		}
	})
}
