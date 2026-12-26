package gox_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"

	"github.com/guilhermebr/gox"
	"github.com/guilhermebr/gox/pkg/config"
	"github.com/guilhermebr/gox/pkg/lifecycle"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func setArgs(t *testing.T, args ...string) {
	t.Helper()
	old := os.Args
	os.Args = append([]string{"svc"}, args...)
	t.Cleanup(func() { os.Args = old })
}

// base returns the options every test starts from: no admin server, no
// log noise.
func base(opts ...gox.Option) []gox.Option {
	return append([]gox.Option{gox.WithoutAdminServer(), gox.WithLogger(quiet())}, opts...)
}

// --- a fake feature package, written the way postgres.Enable/From will be ---

type fakeConfig struct {
	URL      string `conf:"required"`
	PoolSize int    `conf:"default:4"`
}

type fakeKey struct{}

type fakeClient struct {
	url    string
	events *events
	ready  error
}

func (c *fakeClient) Name() string { return "fake" }
func (c *fakeClient) Start(context.Context) error {
	c.events.add("start fake")
	return nil
}

func (c *fakeClient) Stop(context.Context) error {
	c.events.add("stop fake")
	return nil
}
func (c *fakeClient) Ready(context.Context) error { return c.ready }

func fakeEnable(ev *events) gox.Option {
	return func(b *gox.Builder) error {
		cfg := &fakeConfig{}
		b.ConfigSection("FAKE", cfg, "fake.Enable()")
		b.Component(gox.StageDatastore, func(_ *gox.App) (lifecycle.Component, error) {
			c := &fakeClient{url: cfg.URL, events: ev}
			b.Set(fakeKey{}, c)
			return c, nil
		})
		return nil
	}
}

func fakeFrom(a *gox.App) *fakeClient {
	return gox.MustValue[*fakeClient](a, fakeKey{}, "fake.From", "fake.Enable()")
}

// --- test helpers ---

type events struct {
	mu   sync.Mutex
	list []string
}

func (e *events) add(s string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.list = append(e.list, s)
}

func (e *events) snapshot() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.list...)
}

type userComponent struct {
	name   string
	events *events
	run    func(ctx context.Context) error
}

func (u *userComponent) Name() string { return u.name }
func (u *userComponent) Start(context.Context) error {
	u.events.add("start " + u.name)
	return nil
}

func (u *userComponent) Stop(context.Context) error {
	u.events.add("stop " + u.name)
	return nil
}

type userRunner struct{ *userComponent }

func (u *userRunner) Run(ctx context.Context) error { return u.run(ctx) }

// --- tests ---

func TestNewLoadsBaseConfigUnderTheServicePrefix(t *testing.T) {
	setArgs(t)
	t.Setenv("BILLING_HTTP_ADDR", ":9001")
	t.Setenv("BILLING_ENVIRONMENT", "staging")

	a, err := gox.New("billing", base(gox.WithVersion("1.2.3"))...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if a.Name() != "billing" {
		t.Fatalf("Name = %q", a.Name())
	}
	cfg := a.Config()
	if cfg.ServiceName != "billing" || cfg.Version != "1.2.3" || cfg.Environment != "staging" || cfg.HTTP.Addr != ":9001" {
		t.Fatalf("Config = %+v", cfg)
	}
	if a.Log() == nil || a.Health() == nil {
		t.Fatal("Log and Health must be available after New")
	}
}

func TestWithConfigLoadsTheUserStructInTheSamePass(t *testing.T) {
	setArgs(t)
	t.Setenv("BILLING_REGION", "eu")

	type Config struct {
		gox.BaseConfig
		Region     string        `conf:"required"`
		InvoiceTTL time.Duration `conf:"default:24h"`
	}
	var cfg Config
	a, err := gox.New("billing", base(gox.WithConfig(&cfg))...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if cfg.Region != "eu" || cfg.InvoiceTTL != 24*time.Hour {
		t.Fatalf("user config = %+v", cfg)
	}
	if a.Config().ServiceName != "billing" || cfg.ServiceName != "billing" {
		t.Fatal("the embedded BaseConfig must be the one the app reports")
	}
}

func TestWithConfigRejectsStructsThatDoNotEmbedBaseConfig(t *testing.T) {
	setArgs(t)
	var plain struct {
		Region string `conf:"default:eu"`
	}
	_, err := gox.New("billing", base(gox.WithConfig(&plain))...)
	if err == nil || !strings.Contains(err.Error(), "embed") {
		t.Fatalf("err = %v", err)
	}
}

func TestConfigPrefixCanBeEmpty(t *testing.T) {
	setArgs(t)
	t.Setenv("HTTP_ADDR", ":9002")
	a, err := gox.New("billing", base(gox.WithConfigPrefix(""))...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if a.Config().HTTP.Addr != ":9002" {
		t.Fatalf("HTTP.Addr = %q; unprefixed variables must be honored", a.Config().HTTP.Addr)
	}
}

func TestInvalidConfigFailsNew(t *testing.T) {
	setArgs(t)
	t.Setenv("BILLING_LOG_LEVEL", "loud")
	_, err := gox.New("billing", base()...)
	if err == nil || !strings.Contains(err.Error(), "LOG_LEVEL") {
		t.Fatalf("err = %v", err)
	}
}

func TestHelpFlagSurfacesAsHelpError(t *testing.T) {
	setArgs(t, "--help")
	_, err := gox.New("billing", base(fakeEnable(&events{}))...)
	var help *config.HelpError
	if !errors.As(err, &help) {
		t.Fatalf("err = %v, want *config.HelpError", err)
	}
	if !strings.Contains(help.Usage, "BILLING_FAKE_URL") || !strings.Contains(help.Usage, "fake.Enable()") {
		t.Fatalf("usage lacks the feature section:\n%s", help.Usage)
	}
}

func TestFeatureSectionIsLoadedAndAccessorWorks(t *testing.T) {
	setArgs(t)
	t.Setenv("BILLING_FAKE_URL", "fake://db")
	ev := &events{}

	a, err := gox.New("billing", base(fakeEnable(ev))...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c := fakeFrom(a)
	if c.url != "fake://db" {
		t.Fatalf("component built with url %q", c.url)
	}
	if got, ok := gox.Value[*fakeClient](a, fakeKey{}); !ok || got != c {
		t.Fatal("Value should return the same client")
	}
}

func TestMissingFeatureVariableNamesTheVariableAndTheOption(t *testing.T) {
	setArgs(t)
	_, err := gox.New("billing", base(fakeEnable(&events{}))...)
	if err == nil {
		t.Fatal("expected an error for the missing BILLING_FAKE_URL")
	}
	for _, want := range []string{"BILLING_FAKE_URL", "required", "fake.Enable()"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err %q does not mention %q", err, want)
		}
	}
}

func TestAccessorPanicsNamingTheOptionToAdd(t *testing.T) {
	setArgs(t)
	a, err := gox.New("billing", base()...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected a panic")
		}
		want := "gox: fake.From called but fake.Enable() was not passed to gox.New"
		if got, _ := r.(string); got != want {
			t.Fatalf("panic = %q\nwant  %q", r, want)
		}
	}()
	fakeFrom(a)
}

func TestRunStartsByStageMarksReadyAndStopsInReverse(t *testing.T) {
	setArgs(t)
	t.Setenv("BILLING_FAKE_URL", "fake://db")
	ev := &events{}
	user := &userComponent{name: "worker", events: ev}

	a, err := gox.New("billing", base(fakeEnable(ev), gox.Component(user))...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if a.Health().IsReady() {
		t.Fatal("app must not be ready before Run")
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.RunContext(ctx) }()

	waitFor(t, func() bool { return a.Health().IsReady() })
	if rep := a.Health().Ready(context.Background()); rep.Checks["fake"].Status != "ok" {
		t.Fatalf("the fake component's Ready check was not auto-registered: %+v", rep)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("RunContext = %v", err)
	}
	if a.Health().IsReady() {
		t.Fatal("app must be not-ready after shutdown")
	}
	want := []string{"start fake", "start worker", "stop worker", "stop fake"}
	if got := ev.snapshot(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("events = %v, want %v", got, want)
	}
}

func TestRunReturnsFatalRunnerError(t *testing.T) {
	setArgs(t)
	ev := &events{}
	fatal := errors.New("listener died")
	r := &userRunner{userComponent: &userComponent{name: "smtp", events: ev}}
	r.run = func(context.Context) error { return fatal }

	a, err := gox.New("billing", base(gox.Component(r))...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = a.RunContext(ctx)
	if !errors.Is(err, fatal) {
		t.Fatalf("RunContext = %v, want %v", err, fatal)
	}
	if got := ev.snapshot(); strings.Join(got, ",") != "start smtp,stop smtp" {
		t.Fatalf("events = %v", got)
	}
}

func TestRunReturnsStartErrorWithoutBecomingReady(t *testing.T) {
	setArgs(t)
	boom := errors.New("boom")
	a, err := gox.New("billing", base(gox.Component(failing{err: boom}))...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	err = a.RunContext(context.Background())
	if !errors.Is(err, boom) {
		t.Fatalf("RunContext = %v", err)
	}
	if a.Health().IsReady() {
		t.Fatal("must not be ready after a start failure")
	}
}

type failing struct{ err error }

func (f failing) Name() string                { return "failing" }
func (f failing) Start(context.Context) error { return f.err }
func (f failing) Stop(context.Context) error  { return nil }

// collector is an OTLP/HTTP collector that keeps the trace requests it gets.
type collector struct {
	mu     sync.Mutex
	traces []byte
}

func (c *collector) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if r.URL.Path == "/v1/traces" {
		c.mu.Lock()
		c.traces = append(c.traces, body...)
		c.mu.Unlock()
	}
	w.WriteHeader(http.StatusOK)
}

// received reports whether a span with this name was exported. Names travel
// as plain bytes in the protobuf body.
func (c *collector) received(span string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return bytes.Contains(c.traces, []byte(span))
}

// exportTo turns export on for the apps the test builds.
func exportTo(t *testing.T) *collector {
	t.Helper()
	c := &collector{}
	srv := httptest.NewServer(c)
	t.Cleanup(srv.Close)
	t.Setenv("BILLING_OTEL_ENDPOINT", strings.TrimPrefix(srv.URL, "http://"))
	t.Setenv("BILLING_OTEL_PROTOCOL", "http")
	t.Setenv("BILLING_OTEL_INSECURE", "true")
	return c
}

func recordSpan(name string) {
	_, span := otel.Tracer("gox_test").Start(context.Background(), name)
	span.End()
}

// traced records a span when it starts and another when it stops.
type traced struct{}

func (traced) Name() string                { return "traced" }
func (traced) Start(context.Context) error { recordSpan("traced-start"); return nil }
func (traced) Stop(context.Context) error  { recordSpan("traced-stop"); return nil }

func TestFailedStartFlushesTelemetry(t *testing.T) {
	setArgs(t)
	c := exportTo(t)
	boom := errors.New("boom")
	a, err := gox.New("billing", base(gox.Component(traced{}), gox.Component(failing{err: boom}))...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := a.RunContext(t.Context()); !errors.Is(err, boom) {
		t.Fatalf("RunContext = %v, want the start error", err)
	}
	// The rollback stops what had started, and its spans count too.
	for _, span := range []string{"traced-start", "traced-stop"} {
		if !c.received(span) {
			t.Errorf("span %q was not exported when RunContext returned", span)
		}
	}
}

func TestFailedNewFlushesTelemetry(t *testing.T) {
	setArgs(t)
	c := exportTo(t)
	var logs bytes.Buffer
	boom := errors.New("boom")
	_, err := gox.New("billing", base(gox.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))), gox.Component(&tracedPool{}), func(b *gox.Builder) error {
		b.Component(gox.StageServer, func(*gox.App) (lifecycle.Component, error) {
			recordSpan("factory")
			return nil, boom
		})
		return nil
	})...)
	if !errors.Is(err, boom) {
		t.Fatalf("New = %v, want the cause", err)
	}
	for _, span := range []string{"factory", "traced-discard"} {
		if !c.received(span) {
			t.Errorf("span %q was not exported when New returned", span)
		}
	}
	// The flush can take seconds, so the cause is logged and not only returned.
	if !strings.Contains(logs.String(), "boom") {
		t.Errorf("log = %q, want the cause", logs.String())
	}
	// Shut down, not only flushed: New returned no app to do it later.
	if _, span := otel.Tracer("gox_test").Start(t.Context(), "late"); span.IsRecording() {
		t.Error("the tracer provider of the failed app still records")
	}
}

// tracedPool records a span when it is discarded.
type tracedPool struct{ traced }

func (*tracedPool) Discard(context.Context) error { recordSpan("traced-discard"); return nil }

// Calling Run twice is an error of the second call; the app that is already
// running keeps its telemetry.
func TestSecondRunLeavesTelemetryOfTheRunningAppAlone(t *testing.T) {
	setArgs(t)
	c := exportTo(t)
	a, err := gox.New("billing", base()...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.RunContext(ctx) }()
	for deadline := time.Now().Add(5 * time.Second); !a.Health().IsReady(); {
		if time.Now().After(deadline) {
			t.Fatal("the app never became ready")
		}
		time.Sleep(time.Millisecond)
	}

	if err := a.RunContext(t.Context()); err == nil || !strings.Contains(err.Error(), "Start called twice") {
		t.Fatalf("second RunContext = %v", err)
	}
	recordSpan("after-second-run")
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("RunContext = %v", err)
	}
	if !c.received("after-second-run") {
		t.Error("the second call stopped the telemetry of the running app")
	}
}

// pool holds a resource from construction on, like a connection pool.
type pool struct{ userComponent }

func (p *pool) Discard(context.Context) error {
	p.events.add("discard " + p.name)
	return nil
}

func TestFailedNewDiscardsTheComponentsAlreadyBuilt(t *testing.T) {
	boom := errors.New("boom")
	for name, fail := range map[string]gox.Option{
		"a later factory": func(b *gox.Builder) error {
			b.Component(gox.StageServer, func(*gox.App) (lifecycle.Component, error) { return nil, boom })
			return nil
		},
		"a finish function": func(b *gox.Builder) error {
			b.Finish(func(*gox.App) error { return boom })
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			setArgs(t)
			ev := &events{}
			_, err := gox.New("billing", base(fail,
				gox.Component(&pool{userComponent{name: "pool", events: ev}}),
				gox.Component(&userComponent{name: "plain", events: ev}))...)
			if !errors.Is(err, boom) {
				t.Fatalf("New = %v, want the cause", err)
			}
			if got := ev.snapshot(); !slices.Equal(got, []string{"discard pool"}) {
				t.Errorf("events = %q, want only the pool discarded", got)
			}
		})
	}
}

func TestAddRegistersUserComponentsAfterNew(t *testing.T) {
	setArgs(t)
	ev := &events{}
	a, err := gox.New("billing", base()...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	a.Add(&userComponent{name: "late", events: ev})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.RunContext(ctx) }()
	waitFor(t, func() bool { return a.Health().IsReady() })
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := ev.snapshot(); strings.Join(got, ",") != "start late,stop late" {
		t.Fatalf("events = %v", got)
	}
}

func TestPeriodicRunsAsAComponent(t *testing.T) {
	setArgs(t)
	var mu sync.Mutex
	runs := 0
	a, err := gox.New("billing", base(gox.Periodic("tick", 5*time.Millisecond, func(context.Context) error {
		mu.Lock()
		runs++
		mu.Unlock()
		return nil
	}))...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.RunContext(ctx) }()
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return runs >= 2
	})
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestAdminServerServesHealthWhenEnabled(t *testing.T) {
	setArgs(t)
	addr := freeAddr(t)
	t.Setenv("BILLING_ADMIN_ADDR", addr)

	a, err := gox.New("billing", gox.WithLogger(quiet()))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.RunContext(ctx) }()
	waitFor(t, func() bool { return a.Health().IsReady() })

	resp, err := http.Get("http://" + addr + "/readyz")
	if err != nil {
		t.Fatalf("GET /readyz: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/readyz = %d", resp.StatusCode)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestErrorReExportsBuildCodedErrors(t *testing.T) {
	err := gox.NotFound("invoice %s", "x")
	if gox.CodeOf(err) != gox.CodeNotFound {
		t.Fatalf("CodeOf = %v", gox.CodeOf(err))
	}
	if gox.HTTPStatus(err) != http.StatusNotFound {
		t.Fatalf("HTTPStatus = %d", gox.HTTPStatus(err))
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not met in time")
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func TestBuilderSetupRunsAfterConfigAndBeforeFactories(t *testing.T) {
	setArgs(t)
	t.Setenv("BILLING_FAKE_URL", "fake://db")
	var order []string
	type codecKey struct{}
	feature := func(b *gox.Builder) error {
		b.Setup(func(a *gox.App) error {
			order = append(order, "setup:"+a.Config().ServiceName)
			b.Set(codecKey{}, "codec")
			return nil
		})
		return nil
	}
	ev := &events{}
	wrapped := func(b *gox.Builder) error {
		if err := fakeEnable(ev)(b); err != nil {
			return err
		}
		b.Component(gox.StageDatastore, func(a *gox.App) (lifecycle.Component, error) {
			v, _ := gox.Value[string](a, codecKey{})
			order = append(order, "factory:"+v)
			return &userComponent{name: "x", events: ev}, nil
		})
		return nil
	}
	if _, err := gox.New("billing", base(wrapped, feature)...); err != nil {
		t.Fatal(err)
	}
	if strings.Join(order, ",") != "setup:billing,factory:codec" {
		t.Fatalf("order = %v", order)
	}
	failing := func(b *gox.Builder) error {
		b.Setup(func(*gox.App) error { return errors.New("bad key") })
		return nil
	}
	if _, err := gox.New("billing", base(failing)...); err == nil || !strings.Contains(err.Error(), "bad key") {
		t.Fatalf("err = %v", err)
	}
}

func TestBuilderFinishRunsAfterFactories(t *testing.T) {
	setArgs(t)
	var order []string
	feature := func(b *gox.Builder) error {
		b.Finish(func(a *gox.App) error {
			order = append(order, "finish")
			_ = a.Mux() // HTTP() may be declared after this feature; Finish still sees the mux
			return nil
		})
		return nil
	}
	ev := &events{}
	probe := func(b *gox.Builder) error {
		b.Component(gox.StageDatastore, func(*gox.App) (lifecycle.Component, error) {
			order = append(order, "factory")
			return &userComponent{name: "x", events: ev}, nil
		})
		return nil
	}
	if _, err := gox.New("billing", base(feature, probe, gox.HTTP())...); err != nil {
		t.Fatal(err)
	}
	if strings.Join(order, ",") != "factory,finish" {
		t.Fatalf("order = %v", order)
	}
	failing := func(b *gox.Builder) error {
		b.Finish(func(*gox.App) error { return errors.New("no mux for you") })
		return nil
	}
	if _, err := gox.New("billing", base(failing)...); err == nil || !strings.Contains(err.Error(), "no mux for you") {
		t.Fatalf("err = %v", err)
	}
}

func TestAppReportsPrefixAndDeclaredFeatures(t *testing.T) {
	setArgs(t)
	a, err := gox.New("billing", base(gox.WithConfigPrefix("BILL"))...)
	if err != nil {
		t.Fatal(err)
	}
	if a.ConfigPrefix() != "BILL" || a.HasHTTP() || a.HasHTTPClient() {
		t.Fatalf("prefix=%q http=%v client=%v", a.ConfigPrefix(), a.HasHTTP(), a.HasHTTPClient())
	}
	b, err := gox.New("billing", base(gox.HTTP(), gox.HTTPClient())...)
	if err != nil {
		t.Fatal(err)
	}
	if b.ConfigPrefix() != "BILLING" || !b.HasHTTP() || !b.HasHTTPClient() {
		t.Fatalf("prefix=%q http=%v client=%v", b.ConfigPrefix(), b.HasHTTP(), b.HasHTTPClient())
	}
}

func TestFeatureMiddlewareRunsBeforeAuthAndUserMiddleware(t *testing.T) {
	var order []string
	tag := func(name string) gox.Middleware {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				order = append(order, name)
				next.ServeHTTP(w, r)
			})
		}
	}
	feature := func(b *gox.Builder) error {
		b.Middleware(tag("feature"))
		return nil
	}
	url, stop := runHTTP(t, func(a *gox.App) {
		a.HandleFunc("GET /", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	}, nil, feature, gox.WithAuth(tag("auth")), gox.WithMiddleware(tag("user")))
	defer stop()
	do(t, http.MethodGet, url+"/", nil)
	if strings.Join(order, ",") != "feature,auth,user" {
		t.Fatalf("order = %v", order)
	}
}

func TestLoadConfigLoadsAUserStructWithoutBuildingAnApp(t *testing.T) {
	setArgs(t)
	t.Setenv("BILLING_ROLE", "worker")
	type Config struct {
		gox.BaseConfig
		Role string `conf:"default:all"`
	}
	var cfg Config
	if err := gox.LoadConfig("billing", &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Role != "worker" || cfg.ServiceName != "billing" || cfg.HTTP.Addr == "" {
		t.Fatalf("cfg = %+v", cfg)
	}
	var plain struct{ Role string }
	if err := gox.LoadConfig("billing", &plain); err == nil {
		t.Fatal("a struct without BaseConfig must be rejected")
	}
}

type roleConfig struct {
	gox.BaseConfig
	Role string `conf:"default:all,help:which components this process runs"`
}

func TestLoadConfigHelpSaysFeatureVariablesAreNotListed(t *testing.T) {
	setArgs(t, "--help")
	var help *config.HelpError
	if err := gox.LoadConfig("billing", &roleConfig{}); !errors.As(err, &help) {
		t.Fatalf("err = %v, want *config.HelpError", err)
	}
	if !strings.Contains(help.Usage, "BILLING_ROLE") || !strings.Contains(help.Usage, "not listed here") {
		t.Fatalf("usage must list the struct and say what it leaves out:\n%s", help.Usage)
	}
}

// TestMustHelperProcess is the main() that TestMustFunctionsExit runs in a
// child process, because the functions under test call os.Exit.
func TestMustHelperProcess(t *testing.T) {
	fn := os.Getenv("GOX_TEST_MUST")
	if fn == "" {
		t.Skip("runs only as a child of TestMustFunctionsExit")
	}
	setArgs(t, strings.Fields(os.Getenv("GOX_TEST_ARGS"))...)
	switch fn {
	case "MustNew":
		gox.MustNew("billing", base(gox.WithVersion("1.2.3"), gox.WithConfig(&roleConfig{}), fakeEnable(&events{}))...)
	case "MustLoadConfig":
		var cfg roleConfig
		cfg.Version = "1.2.3"
		gox.MustLoadConfig("billing", &cfg)
		_, _ = os.Stdout.WriteString("loaded role=" + cfg.Role)
	case "MustLoadConfig without BaseConfig":
		gox.MustLoadConfig("billing", &struct{ Role string }{})
	}
	os.Exit(0)
}

func TestMustFunctionsExit(t *testing.T) {
	tests := []struct {
		name   string
		fn     string
		args   string
		env    string
		code   int
		stdout []string
		stderr string
	}{
		{name: "MustNew help", fn: "MustNew", args: "--help", stdout: []string{"BILLING_ROLE", "BILLING_FAKE_URL"}},
		{name: "MustNew version", fn: "MustNew", args: "--version", stdout: []string{"billing 1.2.3"}},
		{name: "MustNew invalid", fn: "MustNew", env: "BILLING_LOG_LEVEL=loud", code: 1, stderr: "LOG_LEVEL"},
		{name: "MustLoadConfig help", fn: "MustLoadConfig", args: "--help", stdout: []string{"BILLING_ROLE", "BILLING_HTTP_ADDR", "not listed here"}},
		{name: "MustLoadConfig version", fn: "MustLoadConfig", args: "--version", stdout: []string{"billing 1.2.3"}},
		{name: "MustLoadConfig invalid", fn: "MustLoadConfig", env: "BILLING_LOG_LEVEL=loud", code: 1, stderr: "LOG_LEVEL"},
		{name: "MustLoadConfig without BaseConfig", fn: "MustLoadConfig without BaseConfig", code: 1, stderr: "must embed gox.BaseConfig"},
		{name: "MustLoadConfig loads", fn: "MustLoadConfig", env: "BILLING_ROLE=worker", stdout: []string{"loaded role=worker"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestMustHelperProcess$")
			cmd.Env = append(os.Environ(), "GOX_TEST_MUST="+tt.fn, "GOX_TEST_ARGS="+tt.args)
			if tt.env != "" {
				cmd.Env = append(cmd.Env, tt.env)
			}
			var stdout, stderr strings.Builder
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			var exit *exec.ExitError
			if err != nil && !errors.As(err, &exit) {
				t.Fatal(err)
			}
			if code := cmd.ProcessState.ExitCode(); code != tt.code {
				t.Errorf("exit code = %d, want %d", code, tt.code)
			}
			for _, want := range tt.stdout {
				if !strings.Contains(stdout.String(), want) {
					t.Errorf("stdout lacks %q:\n%s", want, stdout.String())
				}
			}
			if tt.stderr == "" && stderr.Len() > 0 {
				t.Errorf("stderr = %q, want it empty", stderr.String())
			}
			if !strings.Contains(stderr.String(), tt.stderr) {
				t.Errorf("stderr lacks %q:\n%s", tt.stderr, stderr.String())
			}
		})
	}
}
