//go:build integration

package postgres_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/guilhermebr/gox/postgres"
)

func ordersPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, databaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	const schema = `
		DROP TABLE IF EXISTS gox_orders;
		CREATE TABLE gox_orders (
			id       text PRIMARY KEY,
			org_id   text NOT NULL,
			note     text,
			shipping jsonb,
			legacy   json
		);`
	if _, err := pool.Exec(ctx, schema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), "DROP TABLE IF EXISTS gox_orders") })
	return pool
}

func TestIntegrationJSONBRoundTrips(t *testing.T) {
	pool := ordersPool(t)
	ctx := context.Background()
	in := shipping{Method: "express", Cost: 5000, Tags: []string{"fragile"}}

	for name, mode := range map[string]pgx.QueryExecMode{
		"extended protocol": pgx.QueryExecModeCacheStatement,
		"simple protocol":   pgx.QueryExecModeSimpleProtocol,
		"exec params":       pgx.QueryExecModeExec,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := pool.Exec(ctx, "DELETE FROM gox_orders"); err != nil {
				t.Fatal(err)
			}
			_, err := pool.Exec(ctx, "INSERT INTO gox_orders (id, org_id, shipping, legacy) VALUES ($1, $2, $3, $4), ($5, $2, $6, $7)",
				mode, "p1", "o1", postgres.JSONBOf(in), postgres.JSONBOf(in), "p2", postgres.JSONB[shipping]{}, postgres.JSONB[shipping]{})
			if err != nil {
				t.Fatalf("insert: %v", err)
			}

			var got, legacy postgres.JSONB[shipping]
			if err := pool.QueryRow(ctx, "SELECT shipping, legacy FROM gox_orders WHERE id = $1", mode, "p1").Scan(&got, &legacy); err != nil {
				t.Fatalf("scan: %v", err)
			}
			if !got.Valid || got.V.Method != "express" || got.V.Cost != 5000 || len(got.V.Tags) != 1 {
				t.Errorf("jsonb: got %+v", got)
			}
			if !legacy.Valid || legacy.V.Method != "express" {
				t.Errorf("json: got %+v", legacy)
			}

			var null postgres.JSONB[shipping]
			var isNull bool
			if err := pool.QueryRow(ctx, "SELECT shipping, shipping IS NULL FROM gox_orders WHERE id = $1", mode, "p2").Scan(&null, &isNull); err != nil {
				t.Fatalf("scan null: %v", err)
			}
			if null.Valid || !isNull {
				t.Errorf("a JSONB that is not valid must be stored and read as SQL NULL: got %+v, column null %v", null, isNull)
			}

			// The stored value is a document the database can query.
			var method string
			if err := pool.QueryRow(ctx, "SELECT shipping->>'method' FROM gox_orders WHERE shipping @> $1", mode, postgres.JSONBOf(map[string]any{"costCents": 5000})).Scan(&method); err != nil || method != "express" {
				t.Errorf("containment query: got %q, %v", method, err)
			}
		})
	}
}

func TestIntegrationJSONBInARowStruct(t *testing.T) {
	pool := ordersPool(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, "INSERT INTO gox_orders (id, org_id, shipping) VALUES ('p1', 'o1', $1), ('p2', 'o1', NULL)", postgres.JSONBOf(shipping{Method: "express"})); err != nil {
		t.Fatal(err)
	}
	type order struct {
		ID       string
		Shipping postgres.JSONB[shipping]
	}
	rows, _ := pool.Query(ctx, "SELECT id, shipping FROM gox_orders ORDER BY id")
	got, err := pgx.CollectRows(rows, pgx.RowToStructByName[order])
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Shipping.V.Method != "express" || got[1].Shipping.Valid {
		t.Errorf("got %+v", got)
	}
}
