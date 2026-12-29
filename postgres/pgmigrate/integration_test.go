//go:build integration

package pgmigrate_test

import (
	"context"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/guilhermebr/gox/postgres/pgmigrate"
)

// schema keeps these tests apart from the other packages that migrate the
// same database while this one runs.
const schema = "pgmigrate_test"

var migrations = fstest.MapFS{
	"migrations/000001_create_items.up.sql":   {Data: []byte("CREATE TABLE items (id SERIAL PRIMARY KEY, name TEXT NOT NULL)")},
	"migrations/000001_create_items.down.sql": {Data: []byte("DROP TABLE items")},
	"migrations/000002_add_price.up.sql":      {Data: []byte("ALTER TABLE items ADD COLUMN price_cents BIGINT NOT NULL DEFAULT 0")},
	"migrations/000002_add_price.down.sql":    {Data: []byte("ALTER TABLE items DROP COLUMN price_cents")},
}

// emptySchema returns the URL of an empty schema of the test database, with
// params added to it, and a connection to look at the result with.
func emptySchema(t *testing.T, params ...string) (string, *pgx.Conn) {
	t.Helper()
	raw := os.Getenv("DATABASE_URL")
	if raw == "" {
		t.Skip("DATABASE_URL not set")
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("DATABASE_URL: %v", err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	for _, p := range params {
		name, value, _ := strings.Cut(p, "=")
		q.Set(name, value)
	}
	u.RawQuery = q.Encode()

	ctx := context.Background()
	conn, err := pgx.Connect(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	reset := "DROP SCHEMA IF EXISTS " + schema + " CASCADE"
	if _, err := conn.Exec(ctx, reset+"; CREATE SCHEMA "+schema+"; SET search_path TO "+schema); err != nil {
		t.Fatalf("reset: %v", err)
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), reset)
		_ = conn.Close(context.Background())
	})
	return u.String(), conn
}

func version(t *testing.T, conn *pgx.Conn, table string) (v int, dirty bool) {
	t.Helper()
	if err := conn.QueryRow(context.Background(), "SELECT version, dirty FROM "+table).Scan(&v, &dirty); err != nil {
		t.Fatalf("%s: %v", table, err)
	}
	return v, dirty
}

func TestIntegrationUpAppliesEveryMigrationToAnEmptyDatabaseOnce(t *testing.T) {
	url, conn := emptySchema(t)
	ctx := context.Background()
	if err := pgmigrate.Up(ctx, url, migrations); err != nil {
		t.Fatalf("Up: %v", err)
	}
	if v, dirty := version(t, conn, "schema_migrations"); v != 2 || dirty {
		t.Fatalf("version = %d dirty = %v", v, dirty)
	}
	if _, err := conn.Exec(ctx, "INSERT INTO items (name, price_cents) VALUES ('kept', 100)"); err != nil {
		t.Fatalf("the migrations did not create items: %v", err)
	}

	// Nothing new to apply: a second run is a no-op.
	if err := pgmigrate.Up(ctx, url, migrations); err != nil {
		t.Fatalf("second Up: %v", err)
	}
	var n int
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM items").Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows = %d err = %v; a second run must leave the data alone", n, err)
	}
}

func TestIntegrationUpAppliesOnlyWhatIsPending(t *testing.T) {
	url, conn := emptySchema(t)
	ctx := context.Background()
	first := fstest.MapFS{"000001_create_items.up.sql": migrations["migrations/000001_create_items.up.sql"]}
	if err := pgmigrate.Up(ctx, url, first); err != nil {
		t.Fatalf("Up: %v", err)
	}
	if _, err := conn.Exec(ctx, "INSERT INTO items (name) VALUES ('kept')"); err != nil {
		t.Fatal(err)
	}
	if err := pgmigrate.Up(ctx, url, migrations); err != nil {
		t.Fatalf("Up with a new migration: %v", err)
	}
	var price int64
	if err := conn.QueryRow(ctx, "SELECT price_cents FROM items WHERE name = 'kept'").Scan(&price); err != nil {
		t.Fatalf("the second migration did not run over the existing data: %v", err)
	}
}

// A URL that sizes the pool is valid for the pool, so it must be valid for
// the migrations of the same service.
func TestIntegrationUpAcceptsPoolParametersInTheURL(t *testing.T) {
	url, conn := emptySchema(t, "pool_max_conns=3", "pool_max_conn_idle_time=30s")
	if err := pgmigrate.Up(context.Background(), url, migrations); err != nil {
		t.Fatalf("Up: %v", err)
	}
	if v, dirty := version(t, conn, "schema_migrations"); v != 2 || dirty {
		t.Fatalf("version = %d dirty = %v", v, dirty)
	}
}

// A database that another framework migrated already has a schema_migrations
// table with its own layout; the service keeps its versions elsewhere.
func TestIntegrationWithTableLeavesSchemaMigrationsAlone(t *testing.T) {
	url, conn := emptySchema(t)
	ctx := context.Background()
	if _, err := conn.Exec(ctx, "CREATE TABLE schema_migrations (version varchar PRIMARY KEY); INSERT INTO schema_migrations VALUES ('20260101120000')"); err != nil {
		t.Fatal(err)
	}
	if err := pgmigrate.Up(ctx, url, migrations, pgmigrate.WithTable("service_migrations")); err != nil {
		t.Fatalf("Up: %v", err)
	}
	var foreign string
	if err := conn.QueryRow(ctx, "SELECT version FROM schema_migrations").Scan(&foreign); err != nil || foreign != "20260101120000" {
		t.Fatalf("the other framework's table must be untouched: %q %v", foreign, err)
	}
	if v, dirty := version(t, conn, "service_migrations"); v != 2 || dirty {
		t.Fatalf("version = %d dirty = %v", v, dirty)
	}
}

func TestIntegrationUpStopsOnACanceledContext(t *testing.T) {
	url, conn := emptySchema(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := pgmigrate.Up(ctx, url, migrations)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Up = %v, want context.Canceled", err)
	}
	var exists bool
	if err := conn.QueryRow(context.Background(), "SELECT to_regclass('items') IS NOT NULL").Scan(&exists); err != nil || exists {
		t.Fatalf("items exists = %v err = %v; nothing may be applied", exists, err)
	}
}

func TestIntegrationAFailedMigrationIsReportedAndLeavesTheVersionDirty(t *testing.T) {
	url, conn := emptySchema(t)
	broken := fstest.MapFS{
		"000001_create_items.up.sql": migrations["migrations/000001_create_items.up.sql"],
		"000002_broken.up.sql":       {Data: []byte("SELECT * FROM no_such_table")},
	}
	err := pgmigrate.Up(context.Background(), url, broken)
	if err == nil || !strings.Contains(err.Error(), "no_such_table") {
		t.Fatalf("Up = %v, want the failing statement's error", err)
	}
	if v, dirty := version(t, conn, "schema_migrations"); v != 2 || !dirty {
		t.Fatalf("version = %d dirty = %v, want 2 and dirty", v, dirty)
	}
}
