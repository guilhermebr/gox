package postgres_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/guilhermebr/gox"
	"github.com/guilhermebr/gox/pkg/config"
	"github.com/guilhermebr/gox/pkg/lifecycle"
	"github.com/guilhermebr/gox/postgres"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func setArgs(t *testing.T, args ...string) {
	t.Helper()
	old := os.Args
	os.Args = append([]string{"svc"}, args...)
	t.Cleanup(func() { os.Args = old })
}

func newApp(t *testing.T, opts ...gox.Option) (*gox.App, error) {
	t.Helper()
	return gox.New("billing", append([]gox.Option{gox.WithoutAdminServer(), gox.WithLogger(quiet())}, opts...)...)
}

func TestEnableRequiresTheURLAndNamesTheVariable(t *testing.T) {
	setArgs(t)
	_, err := newApp(t, postgres.Enable())
	if err == nil {
		t.Fatal("expected an error without BILLING_POSTGRES_URL")
	}
	for _, want := range []string{"BILLING_POSTGRES_URL", "required", "postgres.Enable()"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err %q does not mention %q", err, want)
		}
	}
}

func TestEnableBuildsThePoolFromTheURLWithoutDialing(t *testing.T) {
	setArgs(t)
	t.Setenv("BILLING_POSTGRES_URL", "postgres://u:secret@db.example:5433/billing?sslmode=disable")
	t.Setenv("BILLING_POSTGRES_MAX_CONNS", "7")

	a, err := newApp(t, postgres.Enable())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	pool := postgres.From(a)
	cfg := pool.Config()
	if cfg.ConnConfig.Host != "db.example" || cfg.ConnConfig.Port != 5433 || cfg.ConnConfig.Database != "billing" {
		t.Fatalf("conn config = %s:%d/%s", cfg.ConnConfig.Host, cfg.ConnConfig.Port, cfg.ConnConfig.Database)
	}
	if cfg.MaxConns != 7 {
		t.Fatalf("MaxConns = %d", cfg.MaxConns)
	}
	if cfg.MaxConnLifetime != time.Hour {
		t.Fatalf("MaxConnLifetime = %v, want the 1h default", cfg.MaxConnLifetime)
	}
	if cfg.MaxConnLifetimeJitter <= 0 || cfg.MaxConnLifetimeJitter > cfg.MaxConnLifetime/2 {
		t.Fatalf("MaxConnLifetimeJitter = %v; pools must not recycle in lockstep", cfg.MaxConnLifetimeJitter)
	}
	pool.Close()
}

func TestConfigWinsOverPoolParametersInTheURL(t *testing.T) {
	setArgs(t)
	t.Setenv("BILLING_POSTGRES_URL", "postgres://u:secret@db.example/billing?sslmode=disable"+
		"&pool_max_conns=40&pool_min_conns=9&pool_max_conn_lifetime=2h&pool_max_conn_lifetime_jitter=1h"+
		"&pool_max_conn_idle_time=3h&pool_health_check_period=4h&connect_timeout=77")
	t.Setenv("BILLING_POSTGRES_MAX_CONNS", "7")

	a, err := newApp(t, postgres.Enable())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	pool := postgres.From(a)
	defer pool.Close()
	cfg := pool.Config()
	if cfg.MaxConns != 7 {
		t.Errorf("MaxConns = %d, want POSTGRES_MAX_CONNS", cfg.MaxConns)
	}
	if cfg.MinConns != 2 || cfg.MaxConnLifetime != time.Hour || cfg.MaxConnLifetimeJitter != 5*time.Minute ||
		cfg.MaxConnIdleTime != 15*time.Minute || cfg.HealthCheckPeriod != time.Minute || cfg.ConnConfig.ConnectTimeout != 10*time.Second {
		t.Errorf("pool = min %d lifetime %v jitter %v idle %v health %v connect %v, want the defaults of the config section",
			cfg.MinConns, cfg.MaxConnLifetime, cfg.MaxConnLifetimeJitter, cfg.MaxConnIdleTime, cfg.HealthCheckPeriod, cfg.ConnConfig.ConnectTimeout)
	}
}

func TestFromPanicsWithTheStandardMessage(t *testing.T) {
	setArgs(t)
	a, err := newApp(t)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		want := "gox: postgres.From called but postgres.Enable() was not passed to gox.New"
		if r := recover(); r != want {
			t.Fatalf("panic = %v, want %q", r, want)
		}
	}()
	postgres.From(a)
}

func TestHelpListsThePostgresSection(t *testing.T) {
	setArgs(t, "--help")
	_, err := newApp(t, postgres.Enable())
	var help *config.HelpError
	if !errors.As(err, &help) {
		t.Fatalf("err = %v", err)
	}
	for _, want := range []string{"BILLING_POSTGRES_URL", "BILLING_POSTGRES_MAX_CONNS", "BILLING_POSTGRES_MIGRATE", "postgres.Enable()"} {
		if !strings.Contains(help.Usage, want) {
			t.Errorf("usage lacks %s:\n%s", want, help.Usage)
		}
	}
}

func TestConfigValidation(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"min above max", map[string]string{"BILLING_POSTGRES_MIN_CONNS": "20", "BILLING_POSTGRES_MAX_CONNS": "5"}, "MIN_CONNS"},
		{"zero max", map[string]string{"BILLING_POSTGRES_MAX_CONNS": "0"}, "MAX_CONNS"},
		{"bad url", map[string]string{"BILLING_POSTGRES_URL": "not a url"}, "POSTGRES_URL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setArgs(t)
			t.Setenv("BILLING_POSTGRES_URL", "postgres://u:p@h/db")
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			_, err := newApp(t, postgres.Enable())
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want mention of %s", err, tt.want)
			}
		})
	}
}

func TestWithMigrationsRequiresAFilesystem(t *testing.T) {
	setArgs(t)
	t.Setenv("BILLING_POSTGRES_URL", "postgres://u:p@h/db")
	_, err := newApp(t, postgres.Enable(postgres.WithMigrations(nil)))
	if err == nil || !strings.Contains(err.Error(), "WithMigrations") {
		t.Fatalf("err = %v", err)
	}
}

func TestLegacyNewStillReadsTheOldVariables(t *testing.T) {
	t.Setenv("DB_DATABASE_HOST", "legacy.example")
	t.Setenv("DB_DATABASE_PORT", "5432")
	t.Setenv("DB_DATABASE_USER", "u")
	t.Setenv("DB_DATABASE_PASSWORD", "p")
	t.Setenv("DB_DATABASE_NAME", "old")

	pool, err := postgres.New(t.Context(), "DB") //nolint:staticcheck // deprecated shim under test
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer pool.Close()
	if pool.Config().ConnConfig.Host != "legacy.example" || pool.Config().ConnConfig.Database != "old" {
		t.Fatalf("legacy config = %+v", pool.Config().ConnConfig)
	}
}

func TestMigrationsTableMustBeAnIdentifier(t *testing.T) {
	cfg := postgres.Config{URL: "postgres://u:p@h/db", MaxConns: 1, MigrationsTable: "x; DROP TABLE users"}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "POSTGRES_MIGRATIONS_TABLE") {
		t.Fatalf("err = %v", err)
	}
}

func assertPoolClosed(t *testing.T, a *gox.App) {
	t.Helper()
	// Closed, not merely unreachable: a pool left open would dial again.
	if err := postgres.From(a).Ping(t.Context()); err == nil || !strings.Contains(err.Error(), "closed pool") {
		t.Errorf("Ping after a failed startup = %v, want a closed pool", err)
	}
	if a.Health().IsReady() {
		t.Error("the app must not report ready")
	}
}

func TestFailedPingClosesThePool(t *testing.T) {
	setArgs(t)
	t.Setenv("BILLING_POSTGRES_URL", "postgres://u:p@127.0.0.1:"+refusedPort(t)+"/db")
	a, err := newApp(t, postgres.Enable())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(postgres.From(a).Close)

	err = a.RunContext(t.Context())
	var op *net.OpError
	if !errors.As(err, &op) || !strings.Contains(err.Error(), "postgres: ping") {
		t.Fatalf("RunContext = %v, want the dial error of the ping", err)
	}
	assertPoolClosed(t, a)
}

// The pool dials its idle connections in the background, and closing it
// waits for them. A canceled start must not wait out the connect timeout.
func TestCanceledStartClosesThePoolWithoutWaitingForPendingDials(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0") // accepts in the backlog, never answers
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	setArgs(t)
	t.Setenv("BILLING_POSTGRES_URL", "postgres://u:p@"+l.Addr().String()+"/db?sslmode=disable")
	t.Setenv("BILLING_POSTGRES_CONNECT_TIMEOUT", "8s")
	a, err := newApp(t, postgres.Enable())
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	began := time.Now()
	err = a.RunContext(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("RunContext = %v", err)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("RunContext returned after %v", took)
	}
	assertPoolClosed(t, a)
}

// broken fails to start.
type broken struct{ err error }

func (broken) Name() string                  { return "broken" }
func (b broken) Start(context.Context) error { return b.err }
func (broken) Stop(context.Context) error    { return nil }

func TestFailedNewClosesThePool(t *testing.T) {
	setArgs(t)
	t.Setenv("BILLING_POSTGRES_URL", "postgres://u:p@127.0.0.1:"+refusedPort(t)+"/db")
	boom := errors.New("boom")
	var built *gox.App // New returns none when it fails
	_, err := newApp(t, postgres.Enable(), func(b *gox.Builder) error {
		b.Component(gox.StageUser, func(a *gox.App) (lifecycle.Component, error) {
			built = a
			return nil, boom
		})
		return nil
	})
	if !errors.Is(err, boom) {
		t.Fatalf("New = %v, want the cause", err)
	}
	t.Cleanup(postgres.From(built).Close)
	assertPoolClosed(t, built)
}

func TestAnEarlierComponentThatFailsToStartClosesThePool(t *testing.T) {
	setArgs(t)
	t.Setenv("BILLING_POSTGRES_URL", "postgres://u:p@127.0.0.1:"+refusedPort(t)+"/db")
	boom := errors.New("boom")
	a, err := newApp(t, func(b *gox.Builder) error {
		b.Component(gox.StageDatastore, func(*gox.App) (lifecycle.Component, error) { return broken{boom}, nil })
		return nil
	}, postgres.Enable())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(postgres.From(a).Close)
	if err := a.RunContext(t.Context()); !errors.Is(err, boom) {
		t.Fatalf("RunContext = %v, want the cause", err)
	}
	assertPoolClosed(t, a)
}
