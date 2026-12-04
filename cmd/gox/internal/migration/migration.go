// Package migration writes the next numbered pair of SQL migration files
// in the form gox/postgres reads: NNNNNN_name.up.sql and NNNNNN_name.down.sql.
package migration

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var (
	numbered = regexp.MustCompile(`^(\d+)_.+\.(up|down)\.sql$`)
	nameOK   = regexp.MustCompile(`^[a-z0-9_]+$`)
)

// defaultWidth is the zero-padded width of the number in a directory that
// has no migration yet.
const defaultWidth = 6

// Create writes the up and down files for a new migration called name in
// dir and returns their paths. The number is one more than the highest in
// dir, padded to the width the directory already uses. Spaces and hyphens in
// name become underscores and letters are lowercased.
func Create(dir, name string) (up, down string, err error) {
	slug := strings.NewReplacer(" ", "_", "-", "_").Replace(strings.ToLower(strings.TrimSpace(name)))
	if !nameOK.MatchString(slug) {
		return "", "", fmt.Errorf("migration: name %q must be letters, digits and underscores, such as add_invoice_totals", name)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", "", fmt.Errorf("migration: cannot read %s: run it from the service root or pass -dir: %w", dir, err)
	}
	last, width := 0, defaultWidth
	for _, e := range entries {
		m := numbered.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		n, err := strconv.Atoi(m[1])
		if err != nil {
			return "", "", fmt.Errorf("migration: %s: %w", e.Name(), err)
		}
		if n >= last {
			last, width = n, len(m[1])
		}
	}
	base := filepath.Join(dir, fmt.Sprintf("%0*d_%s", width, last+1, slug))
	up, down = base+".up.sql", base+".down.sql"
	if err := os.WriteFile(up, []byte("-- "+slug+": write the change here.\n"), 0o644); err != nil {
		return "", "", fmt.Errorf("migration: %w", err)
	}
	if err := os.WriteFile(down, []byte("-- "+slug+": undo the change here.\n"), 0o644); err != nil {
		return "", "", fmt.Errorf("migration: %w", err)
	}
	return up, down, nil
}
