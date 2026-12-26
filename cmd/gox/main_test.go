package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runMain makes the test binary behave as the gox command, so these tests
// see the exit code and the two output streams a script would.
const runMain = "GOX_TEST_RUN_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(runMain) != "" {
		main()
		return
	}
	os.Exit(m.Run())
}

type result struct {
	code           int
	stdout, stderr string
}

// gox runs the command in dir and returns what the caller's shell would see.
func gox(t *testing.T, dir string, env []string, args ...string) result {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, args...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), runMain+"=1", "GOWORK=off"), env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return result{code: cmd.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}
}

func checkout(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// unreachable makes go mod tidy fail without touching the network: no proxy
// and an empty module cache.
func unreachable(t *testing.T) []string {
	t.Helper()
	return []string{"GOPROXY=off", "GOFLAGS=-mod=mod", "GOMODCACHE=" + t.TempDir()}
}

// inOrder fails unless every want appears in out, each after the previous.
func inOrder(t *testing.T, out string, wants ...string) {
	t.Helper()
	rest := out
	for _, want := range wants {
		_, after, ok := strings.Cut(rest, want)
		if !ok {
			t.Fatalf("%q missing or out of order, want the order %q in:\n%s", want, wants, out)
		}
		rest = after
	}
}

func TestNewReportsAFailedTidyAndHowToResume(t *testing.T) {
	work := t.TempDir()
	res := gox(t, work, unreachable(t), "new", "billing", "-module", "example.com/billing", "-dir", "svc", "-postgres", "-web", "-gox-dir", checkout(t))

	if res.code != 3 {
		t.Errorf("exit code = %d, want 3", res.code)
	}
	if !strings.Contains(res.stdout, "created svc (") {
		t.Errorf("stdout does not say the files were created:\n%s", res.stdout)
	}
	if strings.Contains(res.stdout, "make run") {
		t.Errorf("stdout shows the steps of a finished service:\n%s", res.stdout)
	}
	inOrder(t, res.stderr, "go mod tidy failed", "\n  cd svc", "\n  go mod tidy", "\n  export BILLING_POSTGRES_URL=", "\n  make run ")
	for _, file := range []string{"go.mod", "cmd/billing/main.go", "migrations/000001_init.up.sql", "web/layout/layout.templ"} {
		if _, err := os.Stat(filepath.Join(work, "svc", file)); err != nil {
			t.Errorf("generated file not kept: %v", err)
		}
	}

	if testing.Short() {
		t.Skip("resolving the modules and building the service; skipped with -short")
	}
	resume := exec.Command("sh", "-ec", "cd svc\ngo mod tidy\ngo build ./...")
	resume.Dir = work
	resume.Env = append(os.Environ(), "GOWORK=off")
	if out, err := resume.CombinedOutput(); err != nil {
		t.Fatalf("the printed steps do not finish the service: %v\n%s", err, out)
	}
}

func TestNewSucceeds(t *testing.T) {
	if testing.Short() {
		t.Skip("resolves the modules of a whole service; skipped with -short")
	}
	work := t.TempDir()
	res := gox(t, work, nil, "new", "billing", "-postgres", "-gox-dir", checkout(t))

	if res.code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", res.code, res.stderr)
	}
	inOrder(t, res.stdout, "created billing (", "\n  cd billing", "\n  export BILLING_POSTGRES_URL=", "\n  make run ")
	if strings.Contains(res.stdout, "go mod tidy") {
		t.Errorf("stdout asks for a go mod tidy that already ran:\n%s", res.stdout)
	}
	if _, err := os.Stat(filepath.Join(work, "billing", "go.sum")); err != nil {
		t.Errorf("dependencies not resolved: %v", err)
	}
}

func TestNewKeepsAnExistingService(t *testing.T) {
	work := t.TempDir()
	readme := filepath.Join(work, "billing", "README.md")
	if err := os.Mkdir(filepath.Dir(readme), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(readme, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := gox(t, work, unreachable(t), "new", "billing")

	if res.code != 1 || res.stdout != "" || !strings.Contains(res.stderr, "README.md already exists") {
		t.Errorf("got %+v, want exit code 1 and the existing file on stderr", res)
	}
	if got, err := os.ReadFile(readme); err != nil || string(got) != "mine" {
		t.Errorf("README.md = %q, %v; want it untouched", got, err)
	}
	if entries, err := os.ReadDir(filepath.Dir(readme)); err != nil || len(entries) != 1 {
		t.Errorf("entries = %v, %v; want only README.md", entries, err)
	}
}

func TestNewReportsAWriteError(t *testing.T) {
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	res := gox(t, work, unreachable(t), "new", "billing", "-dir", "file/billing")

	if res.code != 1 || res.stdout != "" || !strings.Contains(res.stderr, "file") {
		t.Errorf("got %+v, want exit code 1 and the path on stderr", res)
	}
}

func TestNewRejectsBadUsage(t *testing.T) {
	for _, args := range [][]string{{"new"}, {"new", "billing", "-nope"}} {
		if res := gox(t, t.TempDir(), nil, args...); res.code != 2 || res.stdout != "" {
			t.Errorf("gox %v: got %+v, want exit code 2 and nothing on stdout", args, res)
		}
	}
}
