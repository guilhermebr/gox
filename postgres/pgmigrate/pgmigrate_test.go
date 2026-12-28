package pgmigrate_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/guilhermebr/gox/postgres/pgmigrate"
)

// marker stands in for a password; it must never reach an error.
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

func TestUpRequiresAFilesystemWithMigrations(t *testing.T) {
	const url = "postgres://u:" + marker + "@127.0.0.1:1/db"
	err := pgmigrate.Up(t.Context(), url, nil)
	if err == nil || !strings.Contains(err.Error(), "nil filesystem") {
		t.Errorf("Up(nil) = %v, want a nil filesystem error", err)
	}
	err = pgmigrate.Up(t.Context(), url, fstest.MapFS{"README.md": {Data: []byte("x")}})
	if err == nil || !strings.Contains(err.Error(), "no .sql files") {
		t.Errorf("Up(no migrations) = %v, want a no .sql files error", err)
	}
}

func TestUpFindsMigrationsInASingleSubdirectory(t *testing.T) {
	// The files are found and the failure is the unreachable server.
	fsys := fstest.MapFS{"db/migrations/000001_noop.up.sql": {Data: []byte("SELECT 1")}}
	err := pgmigrate.Up(t.Context(), "postgres://u:p@127.0.0.1:"+refusedPort(t)+"/db", fsys)
	var op *net.OpError
	if !errors.As(err, &op) {
		t.Fatalf("Up = %v, want the dial error", err)
	}
}

func TestParseErrorsOmitTheConnectionString(t *testing.T) {
	const base = "postgres://u:" + marker + "@h/db"
	for _, url := range []string{base + "?sslmode=bogus", base + "?pool_max_conns=many", "mysql://u:" + marker + "@h/db", "postgres://u:" + marker + "%zz@h/db"} {
		err := pgmigrate.Up(t.Context(), url, oneMigration)
		assertNoSecret(t, err)
		if !strings.Contains(err.Error(), "parse the database URL") {
			t.Errorf("err %q does not say the URL could not be parsed", err)
		}
	}
}

func TestConnectErrorsOmitThePassword(t *testing.T) {
	addr := "127.0.0.1:" + refusedPort(t)
	tests := []struct {
		name, url string
		withheld  bool // the URL is ambiguous, so the cause may hold a piece of the password
	}{
		{name: "userinfo", url: "postgres://u:" + marker + "@" + addr + "/db"},
		{name: "query", url: "postgres://" + addr + "/db?user=u&password=" + marker},
		{name: "pool parameters", url: "postgres://u:" + marker + "@" + addr + "/db?pool_max_conns=3&pool_max_conn_idle_time=30s"},
		{name: "unencoded at", url: "postgres://u:x@" + marker + "@" + addr + "/db", withheld: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			err := pgmigrate.Up(ctx, tt.url, oneMigration)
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
