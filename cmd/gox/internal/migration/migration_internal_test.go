package migration

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWritePairNeverOverwrites(t *testing.T) {
	for _, taken := range []string{"up", "down"} {
		t.Run(taken, func(t *testing.T) {
			dir := t.TempDir()
			paths := map[string]string{
				"up":   filepath.Join(dir, "000001_a.up.sql"),
				"down": filepath.Join(dir, "000001_a.down.sql"),
			}
			if err := os.WriteFile(paths[taken], []byte("SELECT 1;"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := writePair(paths["up"], paths["down"], "a"); !errors.Is(err, fs.ErrExist) {
				t.Fatalf("writePair: err = %v, want fs.ErrExist", err)
			}
			b, err := os.ReadFile(paths[taken])
			if err != nil || string(b) != "SELECT 1;" {
				t.Errorf("existing file = %q, %v, want it untouched", b, err)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 1 {
				t.Errorf("directory holds %v, want only the file that was there", entries)
			}
		})
	}
}

func TestCreateNamesAnAbandonedLock(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, lockName)
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err := create(dir, "init", 20*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "delete that file") {
		t.Fatalf("err = %v, want the lock file and how to recover", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("a lock held by someone else must stay: %v", err)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	up, _, err := create(dir, "init", 20*time.Millisecond)
	if err != nil || filepath.Base(up) != "000001_init.up.sql" {
		t.Fatalf("after deleting the lock: %s, %v", up, err)
	}
}
