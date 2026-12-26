package migration_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func TestCreateLeavesNothingWhenTheSecondFileFails(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "000001_init.up.sql", "000001_init.down.sql")

	// Most filesystems cap a name at 255 bytes: the up file fits exactly and
	// the down file, two bytes longer, does not.
	slug := strings.Repeat("a", 255-len("000002_.up.sql"))
	if up, _, err := migration.Create(dir, slug); err == nil {
		t.Skipf("this filesystem accepts the down file of %s", filepath.Base(up))
	}
	if got := names(t, dir); len(got) != 2 {
		t.Fatalf("after a failed create the directory holds %q, want only the first migration", got)
	}

	up, _, err := migration.Create(dir, "add_status")
	if err != nil {
		t.Fatalf("Create after a failure: %v", err)
	}
	if filepath.Base(up) != "000002_add_status.up.sql" {
		t.Fatalf("next migration = %s, want the number the failure gave back", filepath.Base(up))
	}
}

func TestCreateConcurrentlyNeverRepeatsAVersion(t *testing.T) {
	const n = 16
	for name, slug := range map[string]func(int) string{
		"different names": func(i int) string { return fmt.Sprintf("change_%d", i) },
		"same name":       func(int) string { return "change" },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, "000004_init.up.sql", "000004_init.down.sql")

			start := make(chan struct{})
			ups, errs := make([]string, n), make([]error, n)
			var wg sync.WaitGroup
			for i := range n {
				wg.Go(func() {
					<-start
					ups[i], _, errs[i] = migration.Create(dir, slug(i))
				})
			}
			close(start)
			wg.Wait()

			owner := map[string]string{}
			for i, up := range ups {
				if errs[i] != nil {
					t.Fatalf("Create: %v", errs[i])
				}
				version, _, _ := strings.Cut(filepath.Base(up), "_")
				if prev, taken := owner[version]; taken {
					t.Errorf("version %s went to both %s and %s", version, prev, filepath.Base(up))
				}
				owner[version] = filepath.Base(up)
			}
			if got := names(t, dir); len(got) != 2*(n+1) {
				t.Errorf("directory holds %d files, want %d: %q", len(got), 2*(n+1), got)
			}
		})
	}
}
