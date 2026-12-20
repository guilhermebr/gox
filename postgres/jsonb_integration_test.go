//go:build integration

package postgres_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/guilhermebr/gox/postgres"
)

func policiesPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, databaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	const schema = `
		DROP TABLE IF EXISTS gox_policies;
		CREATE TABLE gox_policies (
			id       text PRIMARY KEY,
			org_id   text NOT NULL,
			note     text,
			coverage jsonb,
			legacy   json
		);`
	if _, err := pool.Exec(ctx, schema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), "DROP TABLE IF EXISTS gox_policies") })
	return pool
}

func TestIntegrationJSONBRoundTrips(t *testing.T) {
	pool := policiesPool(t)
	ctx := context.Background()
	in := coverage{Carrier: "acme", Limit: 5000, Tags: []string{"auto"}}

	for name, mode := range map[string]pgx.QueryExecMode{
		"extended protocol": pgx.QueryExecModeCacheStatement,
		"simple protocol":   pgx.QueryExecModeSimpleProtocol,
		"exec params":       pgx.QueryExecModeExec,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := pool.Exec(ctx, "DELETE FROM gox_policies"); err != nil {
				t.Fatal(err)
			}
			_, err := pool.Exec(ctx, "INSERT INTO gox_policies (id, org_id, coverage, legacy) VALUES ($1, $2, $3, $4), ($5, $2, $6, $7)",
				mode, "p1", "o1", postgres.JSONBOf(in), postgres.JSONBOf(in), "p2", postgres.JSONB[coverage]{}, postgres.JSONB[coverage]{})
			if err != nil {
				t.Fatalf("insert: %v", err)
			}

			var got, legacy postgres.JSONB[coverage]
			if err := pool.QueryRow(ctx, "SELECT coverage, legacy FROM gox_policies WHERE id = $1", mode, "p1").Scan(&got, &legacy); err != nil {
				t.Fatalf("scan: %v", err)
			}
			if !got.Valid || got.V.Carrier != "acme" || got.V.Limit != 5000 || len(got.V.Tags) != 1 {
				t.Errorf("jsonb: got %+v", got)
			}
			if !legacy.Valid || legacy.V.Carrier != "acme" {
				t.Errorf("json: got %+v", legacy)
			}

			var null postgres.JSONB[coverage]
			var isNull bool
			if err := pool.QueryRow(ctx, "SELECT coverage, coverage IS NULL FROM gox_policies WHERE id = $1", mode, "p2").Scan(&null, &isNull); err != nil {
				t.Fatalf("scan null: %v", err)
			}
			if null.Valid || !isNull {
				t.Errorf("a JSONB that is not valid must be stored and read as SQL NULL: got %+v, column null %v", null, isNull)
			}

			// The stored value is a document the database can query.
			var carrier string
			if err := pool.QueryRow(ctx, "SELECT coverage->>'carrier' FROM gox_policies WHERE coverage @> $1", mode, postgres.JSONBOf(map[string]any{"limitCents": 5000})).Scan(&carrier); err != nil || carrier != "acme" {
				t.Errorf("containment query: got %q, %v", carrier, err)
			}
		})
	}
}

func TestIntegrationJSONBInARowStruct(t *testing.T) {
	pool := policiesPool(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, "INSERT INTO gox_policies (id, org_id, coverage) VALUES ('p1', 'o1', $1), ('p2', 'o1', NULL)", postgres.JSONBOf(coverage{Carrier: "acme"})); err != nil {
		t.Fatal(err)
	}
	type policy struct {
		ID       string
		Coverage postgres.JSONB[coverage]
	}
	rows, _ := pool.Query(ctx, "SELECT id, coverage FROM gox_policies ORDER BY id")
	got, err := pgx.CollectRows(rows, pgx.RowToStructByName[policy])
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Coverage.V.Carrier != "acme" || got[1].Coverage.Valid {
		t.Errorf("got %+v", got)
	}
}
