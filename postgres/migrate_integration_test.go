//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/guilhermebr/gox/postgres"
)

// withPoolParameters returns the test database URL with the parameters a
// service adds to size its pool; only pgxpool understands them.
func withPoolParameters(t *testing.T, raw string) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("DATABASE_URL: %v", err)
	}
	q := u.Query()
	q.Set("pool_max_conns", "3")
	q.Set("pool_max_conn_idle_time", "30s")
	u.RawQuery = q.Encode()
	return u.String()
}

// emptyDatabase drops what the migrations create and returns a connection
// to look at the result with.
func emptyDatabase(t *testing.T, tables ...string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), databaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	reset := "DROP TABLE IF EXISTS gox_items, schema_migrations"
	for _, table := range tables {
		reset += ", " + table
	}
	if _, err := conn.Exec(context.Background(), reset); err != nil {
		t.Fatalf("reset: %v", err)
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), reset)
		_ = conn.Close(context.Background())
	})
	return conn
}

func migratedVersion(t *testing.T, conn *pgx.Conn, table string) (version int, dirty bool) {
	t.Helper()
	if err := conn.QueryRow(context.Background(), "SELECT version, dirty FROM "+table).Scan(&version, &dirty); err != nil {
		t.Fatalf("%s: %v", table, err)
	}
	return version, dirty
}

// A URL that sizes the pool is valid for the pool, so it must be valid for
// the migrations of the same service.
func TestIntegrationMigrateAcceptsPoolParametersInTheURL(t *testing.T) {
	conn := emptyDatabase(t, "service_migrations")
	url := withPoolParameters(t, databaseURL(t))
	ctx := context.Background()

	t.Run("empty database", func(t *testing.T) {
		if err := postgres.Migrate(ctx, url, migrations); err != nil {
			t.Fatalf("Migrate: %v", err)
		}
		if version, dirty := migratedVersion(t, conn, "schema_migrations"); version != 1 || dirty {
			t.Fatalf("version = %d dirty = %v", version, dirty)
		}
		if _, err := conn.Exec(ctx, "INSERT INTO gox_items (name) VALUES ('kept')"); err != nil {
			t.Fatalf("the migration did not create gox_items: %v", err)
		}
	})
	t.Run("nothing new to apply", func(t *testing.T) {
		if err := postgres.Migrate(ctx, url, migrations); err != nil {
			t.Fatalf("second Migrate: %v", err)
		}
		var n int
		if err := conn.QueryRow(ctx, "SELECT count(*) FROM gox_items").Scan(&n); err != nil || n != 1 {
			t.Fatalf("rows = %d err = %v; a second run must leave the data alone", n, err)
		}
	})
	t.Run("another migrations table", func(t *testing.T) {
		if _, err := conn.Exec(ctx, "DROP TABLE gox_items"); err != nil {
			t.Fatal(err)
		}
		if err := postgres.Migrate(ctx, url, migrations, postgres.WithMigrationsTable("service_migrations")); err != nil {
			t.Fatalf("Migrate: %v", err)
		}
		if version, dirty := migratedVersion(t, conn, "service_migrations"); version != 1 || dirty {
			t.Fatalf("version = %d dirty = %v", version, dirty)
		}
	})
}

func TestIntegrationEnableMigratesWithPoolParametersInTheURL(t *testing.T) {
	conn := emptyDatabase(t)
	setArgs(t)
	t.Setenv("BILLING_POSTGRES_URL", withPoolParameters(t, databaseURL(t)))
	a, err := newApp(t, postgres.Enable(postgres.WithMigrations(migrations)))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.RunContext(ctx) }()
	for deadline := time.Now().Add(10 * time.Second); !a.Health().IsReady(); time.Sleep(10 * time.Millisecond) {
		select {
		case err := <-done:
			t.Fatalf("RunContext = %v, want a running service", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("app did not become ready")
		}
	}
	if version, dirty := migratedVersion(t, conn, "schema_migrations"); version != 1 || dirty {
		t.Fatalf("version = %d dirty = %v", version, dirty)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("RunContext = %v", err)
	}
}

func TestIntegrationMigrateStopsOnACanceledContext(t *testing.T) {
	conn := emptyDatabase(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := postgres.Migrate(ctx, withPoolParameters(t, databaseURL(t)), migrations)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Migrate = %v, want context.Canceled", err)
	}
	assertNoSecret(t, err)
	var exists bool
	if err := conn.QueryRow(context.Background(), "SELECT to_regclass('gox_items') IS NOT NULL").Scan(&exists); err != nil || exists {
		t.Fatalf("gox_items exists = %v err = %v; nothing may be applied", exists, err)
	}
}
