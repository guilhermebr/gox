package pgpool_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/guilhermebr/gox/postgres/pgpool"
)

// marker stands in for a password; it must never reach an error.
const marker = "SYNTHETIC"

// assertNoSecret checks the text of err and of everything it wraps,
// including the dependency errors that keep the password in a field.
func assertNoSecret(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}
	if s := fmt.Sprintf("%v\n%+v", err, err); strings.Contains(s, marker) {
		t.Errorf("error leaks the password: %s", s)
	}
	var parse *pgconn.ParseConfigError
	if errors.As(err, &parse) {
		t.Errorf("error wraps a ParseConfigError, which carries the raw connection string")
	}
	var connect *pgconn.ConnectError
	if errors.As(err, &connect) {
		t.Errorf("error wraps a ConnectError, which carries the password in its Config")
	}
}

// refusedAddr returns a local address nothing listens on.
func refusedAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}

func TestInvalidURLsAreReportedWithoutThePassword(t *testing.T) {
	const base = "postgres://u:" + marker + "@h/db"
	for _, url := range []string{
		base + "?sslmode=bogus",
		base + "?pool_max_conns=many",
		base + "?connect_timeout=soon",
		"postgres://u:" + marker + "%zz@h/db",
		"mysql://u:" + marker + "@h/db",
		"u:" + marker + "@h/db",
	} {
		_, parseErr := pgpool.ParseConfig(url)
		pool, openErr := pgpool.Open(t.Context(), url)
		if pool != nil {
			pool.Close()
			t.Errorf("Open(%q) returned a pool", url)
		}
		for _, err := range []error{parseErr, openErr} {
			assertNoSecret(t, err)
			if !strings.Contains(err.Error(), "postgres: parse the database URL") {
				t.Errorf("err %q does not say the URL could not be parsed", err)
			}
		}
	}
}

func TestParseErrorsKeepTheUnreadableFile(t *testing.T) {
	_, err := pgpool.ParseConfig("postgres://u:" + marker + "@h/db?sslmode=verify-full&sslrootcert=/missing-ca.pem")
	assertNoSecret(t, err)
	if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "/missing-ca.pem") {
		t.Fatalf("err = %v, want the missing CA file", err)
	}
}

func TestParseConfigReadsPoolParameters(t *testing.T) {
	cfg, err := pgpool.ParseConfig("postgres://u:p@db.example:5433/billing?sslmode=disable&pool_max_conns=7&pool_max_conn_idle_time=30s&application_name=billing")
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.MaxConns != 7 || cfg.MaxConnIdleTime != 30*time.Second {
		t.Errorf("pool = max %d idle %v", cfg.MaxConns, cfg.MaxConnIdleTime)
	}
	cc := cfg.ConnConfig
	if cc.Host != "db.example" || cc.Port != 5433 || cc.Database != "billing" || cc.RuntimeParams["application_name"] != "billing" {
		t.Errorf("conn config = %s:%d/%s %v", cc.Host, cc.Port, cc.Database, cc.RuntimeParams)
	}
}

func TestAnUnreachableServerIsReportedWithoutThePassword(t *testing.T) {
	addr := refusedAddr(t)
	tests := []struct {
		name, url string
		withheld  bool // the URL is ambiguous, so the cause may hold a piece of the password
	}{
		{name: "userinfo", url: "postgres://u:" + marker + "@" + addr + "/db"},
		{name: "query", url: "postgres://" + addr + "/db?user=u&password=" + marker},
		{name: "unencoded at", url: "postgres://u:x@" + marker + "@" + addr + "/db", withheld: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			pool, err := pgpool.Open(ctx, tt.url)
			if pool != nil {
				pool.Close()
				t.Error("Open returned a pool with its error")
			}
			assertNoSecret(t, err)
			var op *net.OpError
			if tt.withheld {
				if !strings.Contains(err.Error(), "%40") {
					t.Errorf("err %q does not say how to encode the URL", err)
				}
			} else if !errors.As(err, &op) || !strings.Contains(err.Error(), addr) {
				t.Errorf("err = %v, want the dial error for %s", err, addr)
			}
		})
	}
}

type countingTracer struct{ queries int }

func (c *countingTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.queries++
	return ctx
}
func (*countingTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestOpenConfigLeavesTheCallersConfigAlone(t *testing.T) {
	cfg, err := pgpool.ParseConfig("postgres://u:p@" + refusedAddr(t) + "/db")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pgpool.OpenConfig(t.Context(), cfg, pgpool.WithTracer(&countingTracer{})); err == nil {
		t.Fatal("expected the dial error")
	}
	if cfg.ConnConfig.Tracer != nil {
		t.Error("OpenConfig set the tracer on the caller's config")
	}
}

func TestOpenConfigRequiresAConfig(t *testing.T) {
	if _, err := pgpool.OpenConfig(t.Context(), nil); err == nil || !strings.Contains(err.Error(), "nil config") {
		t.Fatalf("OpenConfig(nil) = %v, want a nil config error", err)
	}
}
