package log_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/guilhermebr/gox/pkg/log"
)

func newJSON(t *testing.T, cfg log.Config, opts ...log.Option) (*slog.Logger, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	l, err := log.New(cfg, append(opts, log.WithWriter(&buf))...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return l, &buf
}

func lastLine(t *testing.T, buf *bytes.Buffer) map[string]any {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	var m map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &m); err != nil {
		t.Fatalf("not JSON: %q: %v", lines[len(lines)-1], err)
	}
	return m
}

func TestFormatFollowsEnvironmentWhenAuto(t *testing.T) {
	t.Run("production is json", func(t *testing.T) {
		l, buf := newJSON(t, log.Config{Level: "info", Format: "auto", Environment: "production"})
		l.Info("hello", "k", "v")
		m := lastLine(t, buf)
		if m["msg"] != "hello" || m["k"] != "v" {
			t.Fatalf("line = %v", m)
		}
	})
	t.Run("development is text", func(t *testing.T) {
		var buf bytes.Buffer
		l, err := log.New(log.Config{Level: "info", Format: "auto", Environment: "development"}, log.WithWriter(&buf))
		if err != nil {
			t.Fatal(err)
		}
		l.Info("hello", "k", "v")
		if got := buf.String(); !strings.Contains(got, "msg=hello") || !strings.Contains(got, "k=v") {
			t.Fatalf("text line = %q", got)
		}
	})
	t.Run("explicit format wins over environment", func(t *testing.T) {
		l, buf := newJSON(t, log.Config{Level: "info", Format: "json", Environment: "development"})
		l.Info("hello")
		if m := lastLine(t, buf); m["msg"] != "hello" {
			t.Fatalf("line = %v", m)
		}
	})
}

func TestLevelFilters(t *testing.T) {
	l, buf := newJSON(t, log.Config{Level: "warn", Format: "json", Environment: "production"})
	l.Info("dropped")
	l.Warn("kept")
	if got := buf.String(); strings.Contains(got, "dropped") || !strings.Contains(got, "kept") {
		t.Fatalf("output = %q", got)
	}
}

func TestInvalidLevelOrFormatIsAnError(t *testing.T) {
	if _, err := log.New(log.Config{Level: "loud", Format: "json"}); err == nil {
		t.Fatal("invalid level accepted")
	}
	if _, err := log.New(log.Config{Level: "info", Format: "xml"}); err == nil {
		t.Fatal("invalid format accepted")
	}
}

func TestRequestIDFromContextIsStampedOnEveryRecord(t *testing.T) {
	l, buf := newJSON(t, log.Config{Level: "info", Format: "json", Environment: "production"})
	ctx := log.WithRequestID(context.Background(), "req-123")
	if got := log.RequestID(ctx); got != "req-123" {
		t.Fatalf("RequestID = %q", got)
	}
	l.InfoContext(ctx, "handled")
	if m := lastLine(t, buf); m[log.KeyRequestID] != "req-123" {
		t.Fatalf("line = %v, want %s", m, log.KeyRequestID)
	}
	l.Info("no context")
	if m := lastLine(t, buf); m[log.KeyRequestID] != nil {
		t.Fatalf("line without context should not carry a request id: %v", m)
	}
}

func TestContextAttrsHookAddsFields(t *testing.T) {
	type traceKey struct{}
	hook := func(ctx context.Context) []slog.Attr {
		if v, ok := ctx.Value(traceKey{}).(string); ok {
			return []slog.Attr{slog.String(log.KeyTraceID, v)}
		}
		return nil
	}
	l, buf := newJSON(t, log.Config{Level: "info", Format: "json", Environment: "production"}, log.WithContextAttrs(hook))
	l.InfoContext(context.WithValue(context.Background(), traceKey{}, "abc"), "traced")
	if m := lastLine(t, buf); m[log.KeyTraceID] != "abc" {
		t.Fatalf("line = %v", m)
	}
}

func TestFromContextFallsBackToDefault(t *testing.T) {
	if log.FromContext(context.Background()) != slog.Default() {
		t.Fatal("FromContext without a logger should return slog.Default()")
	}
	l, _ := newJSON(t, log.Config{Level: "info", Format: "json"})
	ctx := log.WithContext(context.Background(), l)
	if log.FromContext(ctx) != l {
		t.Fatal("FromContext did not return the stored logger")
	}
}

func TestStandardKeysAreStable(t *testing.T) {
	want := map[string]string{
		log.KeyRequestID: "request_id",
		log.KeyTraceID:   "trace_id",
		log.KeySpanID:    "span_id",
		log.KeyError:     "error",
		log.KeyComponent: "component",
		log.KeyDuration:  "duration",
	}
	for got, exp := range want {
		if got != exp {
			t.Errorf("key %q, want %q", got, exp)
		}
	}
}

// rewrite is a slog.Handler that replaces the value of the attributes named
// key, the way a masking handler would. It rewrites in WithAttrs too: the
// attributes of logger.With never reach Handle.
type rewrite struct {
	next slog.Handler
	key  string
	fn   func(string) string
}

func (h *rewrite) apply(a slog.Attr) slog.Attr {
	if a.Key == h.key {
		return slog.String(a.Key, h.fn(a.Value.String()))
	}
	return a
}

func (h *rewrite) Enabled(ctx context.Context, l slog.Level) bool { return h.next.Enabled(ctx, l) }

func (h *rewrite) Handle(ctx context.Context, r slog.Record) error {
	out := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	r.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(h.apply(a))
		return true
	})
	return h.next.Handle(ctx, out)
}

func (h *rewrite) WithAttrs(attrs []slog.Attr) slog.Handler {
	out := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		out[i] = h.apply(a)
	}
	return &rewrite{next: h.next.WithAttrs(out), key: h.key, fn: h.fn}
}

func (h *rewrite) WithGroup(name string) slog.Handler {
	return &rewrite{next: h.next.WithGroup(name), key: h.key, fn: h.fn}
}

// mask returns a WithHandler function that replaces the value of key.
func mask(key string) func(slog.Handler) slog.Handler {
	return func(next slog.Handler) slog.Handler {
		return &rewrite{next: next, key: key, fn: func(string) string { return "[masked]" }}
	}
}

func TestWithHandlerRewritesAnAttributeInBothFormats(t *testing.T) {
	t.Run("json", func(t *testing.T) {
		l, buf := newJSON(t, log.Config{Level: "info", Format: "json"}, log.WithHandler(mask("email")))
		l.Info("signup", "email", "ana@example.com", "plan", "pro")
		if m := lastLine(t, buf); m["email"] != "[masked]" || m["plan"] != "pro" || m["msg"] != "signup" {
			t.Fatalf("line = %v", m)
		}
	})
	t.Run("text", func(t *testing.T) {
		var buf bytes.Buffer
		l, err := log.New(log.Config{Level: "info", Format: "text"}, log.WithWriter(&buf), log.WithHandler(mask("email")))
		if err != nil {
			t.Fatal(err)
		}
		l.Info("signup", "email", "ana@example.com", "plan", "pro")
		got := buf.String()
		if !strings.Contains(got, "email=[masked]") || !strings.Contains(got, "plan=pro") || strings.Contains(got, "ana@example.com") {
			t.Fatalf("text line = %q", got)
		}
	})
}

func TestWithHandlerKeepsTheConfiguredLevel(t *testing.T) {
	l, buf := newJSON(t, log.Config{Level: "warn", Format: "json"}, log.WithHandler(mask("email")))
	ctx := context.Background()
	if l.Enabled(ctx, slog.LevelInfo) || !l.Enabled(ctx, slog.LevelWarn) {
		t.Fatalf("Enabled(info) = %v, Enabled(warn) = %v; want the configured level to answer",
			l.Enabled(ctx, slog.LevelInfo), l.Enabled(ctx, slog.LevelWarn))
	}
	l.Info("dropped")
	l.Warn("kept")
	if got := buf.String(); strings.Contains(got, "dropped") || !strings.Contains(got, "kept") {
		t.Fatalf("output = %q", got)
	}
}

func TestWithHandlerSeesContextAttributes(t *testing.T) {
	type traceKey struct{}
	hook := func(ctx context.Context) []slog.Attr {
		if v, ok := ctx.Value(traceKey{}).(string); ok {
			return []slog.Attr{slog.String(log.KeyTraceID, v)}
		}
		return nil
	}
	l, buf := newJSON(t, log.Config{Level: "info", Format: "json"},
		log.WithContextAttrs(hook), log.WithHandler(mask(log.KeyRequestID)))
	ctx := log.WithRequestID(context.WithValue(context.Background(), traceKey{}, "abc"), "req-123")
	l.InfoContext(ctx, "handled")
	m := lastLine(t, buf)
	if m[log.KeyTraceID] != "abc" {
		t.Fatalf("line = %v; the context attributes must still be stamped", m)
	}
	if m[log.KeyRequestID] != "[masked]" {
		t.Fatalf("line = %v; the wrapper must see the attributes taken from the context", m)
	}
}

func TestWithHandlerAppliesInOrderFirstClosestToTheOutput(t *testing.T) {
	appendTag := func(tag string) func(slog.Handler) slog.Handler {
		return func(next slog.Handler) slog.Handler {
			return &rewrite{next: next, key: "k", fn: func(v string) string { return v + tag }}
		}
	}
	l, buf := newJSON(t, log.Config{Level: "info", Format: "json"},
		log.WithHandler(appendTag("-first")), log.WithHandler(appendTag("-second")))
	l.Info("hello", "k", "v")
	// The second wrapper is the outer one: it handles the record before the
	// first, which is the last to touch it on the way to the output.
	if m := lastLine(t, buf); m["k"] != "v-second-first" {
		t.Fatalf("k = %v, want v-second-first", m["k"])
	}
}

func TestWithHandlerSeesAttributesOfDerivedLoggers(t *testing.T) {
	t.Run("With", func(t *testing.T) {
		l, buf := newJSON(t, log.Config{Level: "info", Format: "json"}, log.WithHandler(mask("email")))
		l.With("email", "ana@example.com").Info("signup", "plan", "pro")
		if m := lastLine(t, buf); m["email"] != "[masked]" || m["plan"] != "pro" {
			t.Fatalf("line = %v; an attribute added with logger.With must reach the wrapper", m)
		}
	})
	t.Run("WithGroup", func(t *testing.T) {
		l, buf := newJSON(t, log.Config{Level: "info", Format: "json"}, log.WithHandler(mask("email")))
		l.WithGroup("user").Info("signup", "email", "ana@example.com")
		group, _ := lastLine(t, buf)["user"].(map[string]any)
		if group["email"] != "[masked]" {
			t.Fatalf("line = %s; an attribute logged under WithGroup must reach the wrapper", buf.String())
		}
	})
	t.Run("With keeps the context attributes", func(t *testing.T) {
		l, buf := newJSON(t, log.Config{Level: "info", Format: "json"}, log.WithHandler(mask("email")))
		l.With("email", "ana@example.com").InfoContext(log.WithRequestID(context.Background(), "req-123"), "signup")
		if m := lastLine(t, buf); m["email"] != "[masked]" || m[log.KeyRequestID] != "req-123" {
			t.Fatalf("line = %v", m)
		}
	})
}

func TestWithHandlerNilIsAnError(t *testing.T) {
	if _, err := log.New(log.Config{Level: "info", Format: "json"}, log.WithHandler(nil)); err == nil || !strings.Contains(err.Error(), "WithHandler(nil)") {
		t.Fatalf("err = %v, want it to name WithHandler(nil)", err)
	}
	returnsNil := func(slog.Handler) slog.Handler { return nil }
	if _, err := log.New(log.Config{Level: "info", Format: "json"}, log.WithHandler(returnsNil)); err == nil || !strings.Contains(err.Error(), "returned a nil handler") {
		t.Fatalf("err = %v, want it to say the function returned a nil handler", err)
	}
}
