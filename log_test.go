package gox_test

import (
	"context"
	"encoding/json"
	"fmt"
	stdlog "log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/guilhermebr/gox"
)

// redact is a slog.Handler that replaces the value of the attributes named
// in keys, the way an application's masking handler would. It redacts in
// WithAttrs too: the attributes of logger.With never reach Handle.
type redact struct {
	next slog.Handler
	keys map[string]bool
}

func (h *redact) apply(a slog.Attr) slog.Attr {
	if h.keys[a.Key] {
		return slog.String(a.Key, "[redacted]")
	}
	return a
}

func (h *redact) Enabled(ctx context.Context, l slog.Level) bool { return h.next.Enabled(ctx, l) }

func (h *redact) Handle(ctx context.Context, r slog.Record) error {
	out := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	r.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(h.apply(a))
		return true
	})
	return h.next.Handle(ctx, out)
}

func (h *redact) WithAttrs(attrs []slog.Attr) slog.Handler {
	out := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		out[i] = h.apply(a)
	}
	return &redact{next: h.next.WithAttrs(out), keys: h.keys}
}

func (h *redact) WithGroup(name string) slog.Handler {
	return &redact{next: h.next.WithGroup(name), keys: h.keys}
}

// redacting returns a WithLogHandler function that redacts keys.
func redacting(keys ...string) func(slog.Handler) slog.Handler {
	set := make(map[string]bool, len(keys))
	for _, k := range keys {
		set[k] = true
	}
	return func(next slog.Handler) slog.Handler { return &redact{next: next, keys: set} }
}

// captureLogs points os.Stderr, where the logger gox builds from config
// writes, at a file for the length of the test, and puts back the slog
// default that New replaces. It returns the JSON lines written so far.
func captureLogs(t *testing.T) func() []map[string]any {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	stderr, def := os.Stderr, slog.Default()
	out, flags := stdlog.Writer(), stdlog.Flags()
	os.Stderr = f
	t.Cleanup(func() {
		os.Stderr = stderr
		slog.SetDefault(def)
		// slog.SetDefault redirected the standard log package to the
		// handler; setting the old default back does not undo that.
		stdlog.SetOutput(out)
		stdlog.SetFlags(flags)
		_ = f.Close()
	})
	return func() []map[string]any {
		t.Helper()
		b, err := os.ReadFile(f.Name())
		if err != nil {
			t.Fatal(err)
		}
		var lines []map[string]any
		for line := range strings.SplitSeq(strings.TrimSpace(string(b)), "\n") {
			if line == "" {
				continue
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(line), &m); err != nil {
				t.Fatalf("not JSON: %q: %v", line, err)
			}
			lines = append(lines, m)
		}
		return lines
	}
}

// lineWith returns the first line whose key has the value want.
func lineWith(t *testing.T, lines []map[string]any, key string, want any) map[string]any {
	t.Helper()
	for _, m := range lines {
		if m[key] == want {
			return m
		}
	}
	t.Fatalf("no line with %s=%v in %v", key, want, lines)
	return nil
}

func TestLoggerBuiltFromConfigIsUntouchedWithoutWithLogHandler(t *testing.T) {
	setArgs(t)
	t.Setenv("BILLING_LOG_FORMAT", "json")
	logs := captureLogs(t)

	a, err := gox.New("billing", gox.WithoutAdminServer())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	a.Log().InfoContext(context.Background(), "hello", "email", "ana@example.com")
	m := lineWith(t, logs(), "msg", "hello")
	if m["email"] != "ana@example.com" || m["service"] != "billing" || m["level"] != "INFO" {
		t.Fatalf("line = %v", m)
	}
}

func TestWithLogHandlerWrapsTheLoggerBuiltFromConfig(t *testing.T) {
	setArgs(t)
	t.Setenv("BILLING_LOG_FORMAT", "json")
	t.Setenv("BILLING_LOG_LEVEL", "warn")
	logs := captureLogs(t)

	a, err := gox.New("billing", gox.WithoutAdminServer(),
		gox.WithLogHandler(redacting("email")))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx := context.Background()
	if a.Log().Enabled(ctx, slog.LevelInfo) || !a.Log().Enabled(ctx, slog.LevelWarn) {
		t.Fatal("LOG_LEVEL=warn must still decide what is enabled")
	}
	a.Log().Info("dropped", "email", "ana@example.com")
	a.Log().Warn("from the app logger", "email", "ana@example.com")
	slog.Warn("from the slog default", "email", "ana@example.com")
	a.Log().With("email", "ana@example.com").Warn("from a derived logger")

	lines := logs() // parsing them proves LOG_FORMAT=json still applies
	for _, msg := range []string{"from the app logger", "from the slog default", "from a derived logger"} {
		m := lineWith(t, lines, "msg", msg)
		if m["email"] != "[redacted]" {
			t.Errorf("%q: email = %v; the record must go through the wrapper", msg, m["email"])
		}
		if m["service"] != "billing" {
			t.Errorf("%q: service = %v; the service attribute must stay", msg, m["service"])
		}
	}
	for _, m := range lines {
		if m["msg"] == "dropped" {
			t.Errorf("a record below LOG_LEVEL was written: %v", m)
		}
	}
}

func TestWithLogHandlerSeesWhatGoxItselfLogs(t *testing.T) {
	setArgs(t)
	t.Setenv("BILLING_LOG_FORMAT", "json")
	logs := captureLogs(t)

	// service reaches the wrapper through WithAttrs (gox adds it with
	// logger.With), path through the WithAttrs of the logging middleware,
	// request_id from the context and status as an attribute of the record.
	a, err := gox.New("billing", gox.WithoutAdminServer(), gox.HTTP(),
		gox.WithLogHandler(redacting("service", "path", "request_id", "status", "email")))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	a.HandleFunc("GET /users/{id}", func(w http.ResponseWriter, r *http.Request) {
		slog.InfoContext(r.Context(), "loaded", "email", "ana@example.com")
		_, _ = w.Write([]byte("ok"))
	})

	req := httptest.NewRequest(http.MethodGet, "/users/42", nil)
	req.Header.Set("X-Request-ID", "req-123")
	rec := httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}

	lines := logs()
	access := lineWith(t, lines, "route", "GET /users/{id}")
	for _, key := range []string{"service", "path", "request_id", "status"} {
		if access[key] != "[redacted]" {
			t.Errorf("access log: %s = %v; the wrapper must see it", key, access[key])
		}
	}
	if access["method"] != "GET" {
		t.Errorf("access log: method = %v; attributes the wrapper leaves alone must stay", access["method"])
	}

	handled := lineWith(t, lines, "msg", "loaded")
	if handled["email"] != "[redacted]" || handled["request_id"] != "[redacted]" {
		t.Errorf("handler line = %v; a record logged in a handler must go through the wrapper", handled)
	}
}

func TestWithLogHandlerAppliesSeveralInOrder(t *testing.T) {
	setArgs(t)
	t.Setenv("BILLING_LOG_FORMAT", "json")
	logs := captureLogs(t)

	// Each function notes the handler it is given: the first gets the one
	// that writes the output, the next gets what the one before returned.
	var received []string
	note := func(name string) func(slog.Handler) slog.Handler {
		return func(next slog.Handler) slog.Handler {
			received = append(received, fmt.Sprintf("%s got %T", name, next))
			return next
		}
	}
	a, err := gox.New("billing", gox.WithoutAdminServer(),
		gox.WithLogHandler(note("first")), gox.WithLogHandler(redacting("email")), gox.WithLogHandler(note("third")))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	want := "first got *slog.JSONHandler; third got *gox_test.redact"
	if got := strings.Join(received, "; "); got != want {
		t.Fatalf("received = %q, want %q", got, want)
	}
	a.Log().Info("hello", "email", "ana@example.com")
	if m := lineWith(t, logs(), "msg", "hello"); m["email"] != "[redacted]" {
		t.Fatalf("line = %v", m)
	}
}

func TestWithLogHandlerTogetherWithWithLoggerFailsNew(t *testing.T) {
	setArgs(t)
	keep := func(h slog.Handler) slog.Handler { return h }
	for name, opts := range map[string][]gox.Option{
		"handler first": {gox.WithLogHandler(keep), gox.WithLogger(quiet())},
		"logger first":  {gox.WithLogger(quiet()), gox.WithLogHandler(keep)},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := gox.New("billing", append(opts, gox.WithoutAdminServer())...)
			if err == nil {
				t.Fatal("New accepted WithLogHandler together with WithLogger")
			}
			for _, want := range []string{"gox: ", "WithLogHandler", "WithLogger"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("err = %q, want it to contain %q", err, want)
				}
			}
		})
	}
}

func TestWithLogHandlerNilFailsNew(t *testing.T) {
	setArgs(t)
	_, err := gox.New("billing", gox.WithoutAdminServer(), gox.WithLogHandler(nil))
	if err == nil || !strings.Contains(err.Error(), "WithLogHandler(nil)") {
		t.Fatalf("err = %v, want it to name WithLogHandler(nil)", err)
	}
}

func TestWithLogHandlerReturningNilFailsNew(t *testing.T) {
	setArgs(t)
	_, err := gox.New("billing", gox.WithoutAdminServer(),
		gox.WithLogHandler(func(slog.Handler) slog.Handler { return nil }))
	if err == nil || !strings.Contains(err.Error(), "WithLogHandler") {
		t.Fatalf("err = %v, want it to name WithLogHandler", err)
	}
}
