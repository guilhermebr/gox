package migration_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/guilhermebr/gox/cmd/gox/internal/migration"
)

func write(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCreateWritesTheNextNumberedPair(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "migrations.go", "000001_init.up.sql", "000001_init.down.sql", "000007_add_status.up.sql", "000007_add_status.down.sql")

	up, down, err := migration.Create(dir, "Add Invoice-Totals")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if filepath.Base(up) != "000008_add_invoice_totals.up.sql" || filepath.Base(down) != "000008_add_invoice_totals.down.sql" {
		t.Fatalf("got %s and %s", up, down)
	}
	for _, f := range []string{up, down} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(string(b), "-- ") {
			t.Errorf("%s = %q, want a SQL comment saying what goes here", f, b)
		}
	}
}

func TestCreateStartsAtOneAndKeepsTheDirectoryWidth(t *testing.T) {
	empty := t.TempDir()
	up, _, err := migration.Create(empty, "init")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if filepath.Base(up) != "000001_init.up.sql" {
		t.Fatalf("first migration = %s", filepath.Base(up))
	}

	narrow := t.TempDir()
	write(t, narrow, "0009_a.up.sql", "0009_a.down.sql")
	up, _, err = migration.Create(narrow, "b")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if filepath.Base(up) != "0010_b.up.sql" {
		t.Fatalf("next migration = %s, want the width already in use", filepath.Base(up))
	}
}

func TestCreateErrorsNameTheFix(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "migrations")
	if _, _, err := migration.Create(missing, "init"); err == nil || !strings.Contains(err.Error(), "run it from the service root or pass -dir") {
		t.Fatalf("missing directory: err = %v", err)
	}
	for _, bad := range []string{"", "  ", "drop;table", "ação"} {
		if _, _, err := migration.Create(t.TempDir(), bad); err == nil || !strings.Contains(err.Error(), "letters, digits and underscores") {
			t.Fatalf("name %q: err = %v", bad, err)
		}
	}
}
