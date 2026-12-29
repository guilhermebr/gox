package postgres_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/guilhermebr/gox"
	"github.com/guilhermebr/gox/postgres"
)

// marker stands in for a password; it must never reach an output.
const marker = "SYNTHETIC"

var oneMigration = fstest.MapFS{"000001_noop.up.sql": {Data: []byte("SELECT 1")}}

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

// refusedPort returns a local port nothing listens on.
func refusedPort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	_, port, err := net.SplitHostPort(l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

func TestInvalidURLErrorsOmitThePasswordAndNameTheFix(t *testing.T) {
	tests := []struct{ name, url string }{
		{"bad escape", "postgres://u:" + marker + "%zz@h/db"},
		{"unencoded slash", "postgres://u:" + marker + "/x@h/db"},
		{"no scheme", "u:" + marker + "@h/db"},
		{"no host", "postgres:///db?password=" + marker},
		{"another scheme", "mysql://u:" + marker + "@h/db"},
		{"another scheme read as keyword/value", "mysql://u:" + marker + "=x@h/db"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setArgs(t)
			t.Setenv("BILLING_POSTGRES_URL", tt.url)
			_, err := newApp(t, postgres.Enable())
			assertNoSecret(t, err)
			for _, want := range []string{"POSTGRES_URL must be", "postgres://user:pass@host:5432/db", "percent-encode"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("err %q does not mention %q", err, want)
				}
			}
		})
	}
}

func TestParseErrorsOmitTheConnectionString(t *testing.T) {
	const base = "postgres://u:" + marker + "@h/db"
	for _, query := range []string{"?sslmode=bogus", "?connect_timeout=soon", "?pool_max_conns=many"} {
		t.Run(query, func(t *testing.T) {
			setArgs(t)
			t.Setenv("BILLING_POSTGRES_URL", base+query)
			_, err := newApp(t, postgres.Enable())
			assertNoSecret(t, err)
			for _, want := range []string{"POSTGRES_URL", "sslmode"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("err %q does not mention %q", err, want)
				}
			}
		})
	}
	t.Run("Migrate", func(t *testing.T) {
		assertNoSecret(t, postgres.Migrate(t.Context(), base+"?sslmode=bogus", oneMigration))
		assertNoSecret(t, postgres.Migrate(t.Context(), "mysql://u:"+marker+"@h/db", oneMigration))
		err := postgres.Migrate(t.Context(), base+"?pool_max_conns=many", oneMigration)
		assertNoSecret(t, err)
		if !strings.Contains(err.Error(), "parse the database URL") {
			t.Errorf("err %q does not say the URL could not be parsed", err)
		}
	})
	t.Run("legacy New", func(t *testing.T) {
		t.Setenv("DB_DATABASE_USER", "u")
		t.Setenv("DB_DATABASE_PASSWORD", marker)
		t.Setenv("DB_DATABASE_NAME", "old")
		t.Setenv("DB_DATABASE_SSLMODE", "bogus")
		_, err := postgres.New(t.Context(), "DB") //nolint:staticcheck // deprecated shim under test
		assertNoSecret(t, err)
		if !strings.Contains(err.Error(), "DATABASE_SSLMODE") {
			t.Errorf("err %q does not name DATABASE_SSLMODE", err)
		}
	})
}

func TestParseErrorsKeepTheUnreadableFile(t *testing.T) {
	setArgs(t)
	t.Setenv("BILLING_POSTGRES_URL", "postgres://u:"+marker+"@h/db?sslmode=verify-full&sslrootcert=/missing-ca.pem")
	_, err := newApp(t, postgres.Enable())
	assertNoSecret(t, err)
	if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "/missing-ca.pem") {
		t.Fatalf("err = %v, want the missing CA file", err)
	}
}

func TestConnectErrorsOmitThePasswordFromErrorsAndLogs(t *testing.T) {
	addr := "127.0.0.1:" + refusedPort(t)
	tests := []struct {
		name, url string
		withheld  bool // the URL is ambiguous, so the cause may hold a piece of the password
	}{
		{name: "userinfo", url: "postgres://u:" + marker + "@" + addr + "/db"},
		{name: "query", url: "postgres://" + addr + "/db?user=u&password=" + marker},
		{name: "unencoded hash", url: "postgres://u:12#" + marker + "@" + addr + "/db"},
		{name: "unencoded question mark", url: "postgres://u:12?" + marker + "@" + addr + "/db"},
		{name: "unencoded at", url: "postgres://u:x@" + marker + "@" + addr + "/db", withheld: true},
		{name: "unencoded slash after digits", url: "postgres://" + addr + "/" + marker + "@h/db", withheld: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setArgs(t)
			t.Setenv("BILLING_POSTGRES_URL", tt.url)
			var logs bytes.Buffer
			a, err := newApp(t, postgres.Enable(), gox.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			defer postgres.From(a).Close()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()

			runErr := a.RunContext(ctx)
			migrateErr := postgres.Migrate(ctx, tt.url, oneMigration)
			for _, err := range []error{runErr, migrateErr} {
				assertNoSecret(t, err)
				var op *net.OpError
				if tt.withheld {
					if !strings.Contains(err.Error(), "%40") {
						t.Errorf("err %q does not say how to encode the URL", err)
					}
				} else if !errors.As(err, &op) || !strings.Contains(err.Error(), addr) {
					t.Errorf("err = %v, want the dial error for %s", err, addr)
				}
			}
			if !strings.Contains(runErr.Error(), "POSTGRES_URL") {
				t.Errorf("err %q does not name POSTGRES_URL", runErr)
			}
			if !strings.Contains(logs.String(), "start failed") {
				t.Errorf("logs lack the failure:\n%s", logs.String())
			}
			if strings.Contains(logs.String(), marker) {
				t.Errorf("logs leak the password:\n%s", logs.String())
			}
		})
	}
}

func TestMigrateReportsAnUnreachableServerWithPoolParametersInTheURL(t *testing.T) {
	addr := "127.0.0.1:" + refusedPort(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	err := postgres.Migrate(ctx, "postgres://u:"+marker+"@"+addr+"/db?pool_max_conns=3&pool_max_conn_idle_time=30s", oneMigration)
	assertNoSecret(t, err)
	var op *net.OpError
	if !errors.As(err, &op) || !strings.Contains(err.Error(), addr) {
		t.Fatalf("Migrate = %v, want the dial error for %s", err, addr)
	}
}

func TestMustNewKeepsThePasswordOffStderr(t *testing.T) {
	if os.Getenv("GOX_TEST_MUST_NEW") == "1" {
		os.Args = []string{"svc"}
		gox.MustNew("billing", gox.WithoutAdminServer(), postgres.Enable())
		return
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestMustNewKeepsThePasswordOffStderr$")
	cmd.Env = append(os.Environ(), "GOX_TEST_MUST_NEW=1", "BILLING_POSTGRES_URL=postgres://u:"+marker+"%zz@h/db")
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("err = %v, want a failed exit; output:\n%s", err, out)
	}
	if strings.Contains(string(out), marker) || !strings.Contains(string(out), "POSTGRES_URL") {
		t.Fatalf("output must name POSTGRES_URL without the password:\n%s", out)
	}
}

func TestValidURLsPassValidation(t *testing.T) {
	for _, url := range []string{
		"postgres://u:p@h:5432/db?sslmode=require",
		"postgresql://u:p%40%2F%23@h/db",
		"postgres://h/db?user=svc@project.iam",
		"postgres://u:p@[::1]:5432/db",
	} {
		cfg := postgres.Config{URL: url, MaxConns: 1, MaxConnLifetime: time.Hour, MigrationsTable: "schema_migrations"}
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate(%q) = %v", url, err)
		}
	}
}
