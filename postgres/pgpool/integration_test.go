//go:build integration

package pgpool_test

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/guilhermebr/gox/postgres/pgpool"
)

func databaseURL(t *testing.T) string {
	t.Helper()
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		t.Skip("DATABASE_URL not set")
	}
	return url
}

func TestIntegrationOpenReturnsAPoolThatAnswers(t *testing.T) {
	pool, err := pgpool.Open(context.Background(), databaseURL(t))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer pool.Close()
	var one int
	if err := pool.QueryRow(context.Background(), "SELECT 1").Scan(&one); err != nil || one != 1 {
		t.Fatalf("SELECT 1 = %d, %v", one, err)
	}
	if n := pool.Stat().TotalConns(); n == 0 {
		t.Error("Open must have connected: the pool has no connection")
	}
}

func TestIntegrationOpenConfigKeepsTheCallersSettings(t *testing.T) {
	cfg, err := pgpool.ParseConfig(databaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 3
	cfg.ConnConfig.RuntimeParams["application_name"] = "pgpool-test"
	connected := 0
	cfg.AfterConnect = func(context.Context, *pgx.Conn) error { connected++; return nil }

	tracer := &countingTracer{}
	pool, err := pgpool.OpenConfig(context.Background(), cfg, pgpool.WithTracer(tracer))
	if err != nil {
		t.Fatalf("OpenConfig: %v", err)
	}
	defer pool.Close()
	if got := pool.Config().MaxConns; got != 3 {
		t.Errorf("MaxConns = %d, want the caller's 3", got)
	}
	var name string
	if err := pool.QueryRow(context.Background(), "SHOW application_name").Scan(&name); err != nil || name != "pgpool-test" {
		t.Errorf("application_name = %q, %v", name, err)
	}
	if connected == 0 {
		t.Error("the caller's AfterConnect did not run")
	}
	if tracer.queries == 0 {
		t.Error("the tracer saw no query")
	}
}

func TestIntegrationOpenFailsOnACanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	pool, err := pgpool.Open(ctx, databaseURL(t))
	if pool != nil {
		pool.Close()
	}
	if err == nil {
		t.Fatal("Open with a canceled context returned no error")
	}
}
