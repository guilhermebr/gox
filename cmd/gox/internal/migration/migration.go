// Package migration writes the next numbered pair of SQL migration files
// in the form gox/postgres reads: NNNNNN_name.up.sql and NNNNNN_name.down.sql.
package migration

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	numbered = regexp.MustCompile(`^(\d+)_.+\.(up|down)\.sql$`)
	nameOK   = regexp.MustCompile(`^[a-z0-9_]+$`)
)

// defaultWidth is the zero-padded width of the number in a directory that
// has no migration yet.
const defaultWidth = 6

// lockName is the file that reserves the next number. Creating it with
// O_EXCL works across processes on every platform Go supports, and its name
// matches neither *.sql nor the files go:embed picks up from a directory.
const lockName = ".gox-migration.lock"

const (
	// lockWait is far longer than writing two small files takes, so running
	// out of it means the lock was abandoned.
	lockWait = 5 * time.Second
	lockPoll = 10 * time.Millisecond
)

// Create writes the up and down files for a new migration called name in
// dir and returns their paths. The number is one more than the highest in
// dir, padded to the width the directory already uses. Spaces and hyphens in
// name become underscores and letters are lowercased.
//
// Simultaneous calls on the same dir, from any process, take turns and get
// different numbers. Create never overwrites a file, and when it cannot
// write both files it removes the one it wrote.
func Create(dir, name string) (up, down string, err error) {
	return create(dir, name, lockWait)
}

func create(dir, name string, wait time.Duration) (up, down string, err error) {
	slug := strings.NewReplacer(" ", "_", "-", "_").Replace(strings.ToLower(strings.TrimSpace(name)))
	if !nameOK.MatchString(slug) {
		return "", "", fmt.Errorf("migration: name %q must be letters, digits and underscores, such as add_invoice_totals", name)
	}
	unlock, err := lock(dir, wait)
	if err != nil {
		return "", "", err
	}
	defer func() { err = errors.Join(err, unlock()) }()

	version, err := nextVersion(dir)
	if err != nil {
		return "", "", err
	}
	base := filepath.Join(dir, version+"_"+slug)
	up, down = base+".up.sql", base+".down.sql"
	if err := writePair(up, down, slug); err != nil {
		return "", "", err
	}
	return up, down, nil
}

// nextVersion returns the number after the highest in dir, zero-padded.
func nextVersion(dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("migration: cannot read %s: %w", dir, err)
	}
	last, width := 0, defaultWidth
	for _, e := range entries {
		m := numbered.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		n, err := strconv.Atoi(m[1])
		if err != nil {
			return "", fmt.Errorf("migration: %s: %w", e.Name(), err)
		}
		if n >= last {
			last, width = n, len(m[1])
		}
	}
	return fmt.Sprintf("%0*d", width, last+1), nil
}

// lock takes dir's lock file, waiting up to wait for another process to
// release it, and returns the function that releases it.
func lock(dir string, wait time.Duration) (unlock func() error, err error) {
	path := filepath.Join(dir, lockName)
	for deadline := time.Now().Add(wait); ; time.Sleep(lockPoll) {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			_ = f.Close()
			break
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("migration: cannot write in %s: run it from the service root or pass -dir: %w", dir, err)
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("migration: %s is still there after %s: if no other gox migration is running, one was interrupted; "+
				"delete that file and any .up.sql left without its .down.sql, then run it again", path, wait)
		}
	}
	return func() error {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("migration: cannot release the lock: delete %s by hand: %w", path, err)
		}
		return nil
	}, nil
}

// writePair creates both files or, on error, neither.
func writePair(up, down, slug string) error {
	if err := writeNew(up, "-- "+slug+": write the change here.\n"); err != nil {
		return err
	}
	if err := writeNew(down, "-- "+slug+": undo the change here.\n"); err != nil {
		return errors.Join(err, remove(up))
	}
	return nil
}

// writeNew creates path with content. It fails if path exists, and removes
// the file it created if the content cannot be written.
func writeNew(path, content string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("migration: %w", err)
	}
	_, err = f.WriteString(content)
	if err = errors.Join(err, f.Close()); err != nil {
		return errors.Join(fmt.Errorf("migration: %w", err), remove(path))
	}
	return nil
}

func remove(path string) error {
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("migration: delete %s by hand: %w", path, err)
	}
	return nil
}
