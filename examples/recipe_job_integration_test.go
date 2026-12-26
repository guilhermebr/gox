//go:build integration

package examples_test

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const receiptSchema = "recipe_receipts"

// The recipe is what readers copy, so the test builds and runs its main.go
// as written: a copy of the handler here could drift from the document.
func TestReceiptRecipe(t *testing.T) {
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		t.Skip("DATABASE_URL not set")
	}
	u, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal("DATABASE_URL must be a postgres:// URL")
	}
	// The recipe's tables and River's live in a schema of their own.
	q := u.Query()
	q.Set("search_path", receiptSchema)
	u.RawQuery = q.Encode()

	db, err := pgxpool.New(t.Context(), u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	execute := func(t *testing.T, sql string) {
		t.Helper()
		if _, err := db.Exec(context.Background(), sql); err != nil {
			t.Fatal(err)
		}
	}
	execute(t, "DROP SCHEMA IF EXISTS "+receiptSchema+" CASCADE")
	execute(t, "CREATE SCHEMA "+receiptSchema)
	t.Cleanup(func() { execute(t, "DROP SCHEMA "+receiptSchema+" CASCADE") })
	execute(t, "CREATE TABLE invoices (id text PRIMARY KEY, receipt_requested boolean NOT NULL DEFAULT false)")
	execute(t, "INSERT INTO invoices (id) VALUES ('repeated'), ('failing'), ('concurrent')")

	base := runRecipe(t, "add-background-job", u.String())

	// request returns 0 when no response arrived; it is called from
	// goroutines, which must not end the test.
	request := func(t *testing.T, invoice string) int {
		resp, err := http.Post(base+"/invoices/"+invoice+"/receipt", "", nil)
		if err != nil {
			t.Errorf("request a receipt for %s: %v", invoice, err)
			return 0
		}
		defer func() { _ = resp.Body.Close() }()
		return resp.StatusCode
	}
	wantJobs := func(t *testing.T, invoice string, want int) {
		t.Helper()
		var got int
		err := db.QueryRow(t.Context(),
			"SELECT count(*) FROM river_job WHERE kind = 'send_receipt' AND args->>'invoice_id' = $1", invoice).Scan(&got)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("invoice %s has %d receipt jobs, want %d", invoice, got, want)
		}
	}
	wantRequested := func(t *testing.T, invoice string, want bool) {
		t.Helper()
		var got bool
		if err := db.QueryRow(t.Context(), "SELECT receipt_requested FROM invoices WHERE id = $1", invoice).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("invoice %s has receipt_requested = %t, want %t", invoice, got, want)
		}
	}

	t.Run("a missing invoice is not found and enqueues nothing", func(t *testing.T) {
		if got := request(t, "missing"); got != http.StatusNotFound {
			t.Errorf("status = %d, want 404", got)
		}
		wantJobs(t, "missing", 0)
	})

	// The second call is also the retry of a client that lost the response.
	t.Run("a repeated call answers the same and enqueues once", func(t *testing.T) {
		for range 2 {
			if got := request(t, "repeated"); got != http.StatusAccepted {
				t.Errorf("status = %d, want 202", got)
			}
			wantRequested(t, "repeated", true)
			wantJobs(t, "repeated", 1)
		}
	})

	t.Run("a failed insert leaves the invoice as it was", func(t *testing.T) {
		execute(t, "ALTER TABLE river_job ADD CONSTRAINT reject_failing CHECK (args->>'invoice_id' IS DISTINCT FROM 'failing')")
		if got := request(t, "failing"); got != http.StatusInternalServerError {
			t.Errorf("status = %d, want 500", got)
		}
		wantRequested(t, "failing", false)
		wantJobs(t, "failing", 0)

		execute(t, "ALTER TABLE river_job DROP CONSTRAINT reject_failing")
		if got := request(t, "failing"); got != http.StatusAccepted {
			t.Errorf("status of the retry = %d, want 202", got)
		}
		wantRequested(t, "failing", true)
		wantJobs(t, "failing", 1)
	})

	// Holding the row makes every request reach it before any can finish.
	t.Run("concurrent calls enqueue once", func(t *testing.T) {
		const callers = 2
		barrier, err := db.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		defer wg.Wait() // after the rollback, which lets the requests finish
		defer func() { _ = barrier.Rollback(context.Background()) }()
		var pid int
		err = barrier.QueryRow(t.Context(), "SELECT pg_backend_pid() FROM invoices WHERE id = 'concurrent' FOR UPDATE").Scan(&pid)
		if err != nil {
			t.Fatal(err)
		}

		statuses := make([]int, callers)
		for i := range statuses {
			wg.Go(func() { statuses[i] = request(t, "concurrent") })
		}
		// The first waiter is blocked by the barrier and the next one by the
		// waiter ahead of it, so count both.
		eventually(t, "both requests to wait for the invoice", func() bool {
			var waiting int
			err := db.QueryRow(t.Context(), `
				WITH RECURSIVE blocked AS (
					SELECT $1::int AS pid
					UNION
					SELECT a.pid FROM pg_stat_activity a JOIN blocked b ON b.pid = ANY (pg_blocking_pids(a.pid))
				)
				SELECT count(*) - 1 FROM blocked`, pid).Scan(&waiting)
			if err != nil {
				t.Fatal(err)
			}
			return waiting == callers
		})
		if err := barrier.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		wg.Wait()

		for _, got := range statuses {
			if got != http.StatusAccepted {
				t.Errorf("status = %d, want 202", got)
			}
		}
		wantRequested(t, "concurrent", true)
		wantJobs(t, "concurrent", 1)
	})
}

var recipeMain = regexp.MustCompile("(?ms)^```go path=main\\.go\n(.*?)^```")

// runRecipe builds the main.go of docs/recipes/<name>.md, runs it as the
// service "shop" until the test ends, and returns its base URL once ready.
func runRecipe(t *testing.T, name, databaseURL string) string {
	t.Helper()
	doc, err := os.ReadFile(filepath.Join("..", "docs", "recipes", name+".md"))
	if err != nil {
		t.Fatal(err)
	}
	block := recipeMain.FindSubmatch(doc)
	if block == nil {
		t.Fatalf("recipe %s has no main.go block", name)
	}
	dir := t.TempDir()
	src, bin := filepath.Join(dir, "main.go"), filepath.Join(dir, "shop")
	if err := os.WriteFile(src, block[1], 0o600); err != nil {
		t.Fatal(err)
	}
	// Built from this directory, so go.work picks the working tree's modules.
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", bin, src).CombinedOutput(); err != nil {
		t.Fatalf("build recipe %s: %v\n%s", name, err, out)
	}

	addr := freeAddr(t)
	var output bytes.Buffer
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(),
		"SHOP_HTTP_ADDR="+addr,
		"SHOP_ADMIN_ADDR="+freeAddr(t),
		"SHOP_POSTGRES_URL="+databaseURL,
		"SHOP_JOBS_WORK=false", // the queue is what the test reads
	)
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case err := <-exited:
			if err != nil {
				t.Errorf("recipe %s: %v", name, err)
			}
		case <-time.After(30 * time.Second):
			_ = cmd.Process.Kill()
			<-exited
			t.Errorf("recipe %s did not stop", name)
		}
		if t.Failed() {
			t.Logf("output of recipe %s:\n%s", name, output.String())
		}
	})

	base := "http://" + addr
	eventually(t, "the recipe to listen", func() bool {
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	})
	return base
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}
