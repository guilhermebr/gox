# Add a background job (Postgres queue, retries, schedules)

```go path=main.go
package main

import (
	"context"
	"errors"
	"net/http"
	"os"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/guilhermebr/gox"
	"github.com/guilhermebr/gox/jobs"
	"github.com/guilhermebr/gox/postgres"
)

// SendReceipt is the job: its fields are the arguments, stored as JSON.
type SendReceipt struct {
	InvoiceID string `json:"invoice_id"`
}

// Kind names the job in the queue; never change it once jobs exist.
func (SendReceipt) Kind() string { return "send_receipt" }

// receipts works SendReceipt jobs. A returned error retries with backoff
// (25 attempts by default); the context is cancelled on shutdown.
type receipts struct {
	river.WorkerDefaults[SendReceipt]
	a *gox.App
}

func (w *receipts) Work(ctx context.Context, job *river.Job[SendReceipt]) error {
	w.a.Log().InfoContext(ctx, "sending receipt", "invoice", job.Args.InvoiceID, "attempt", job.Attempt)
	return nil
}

// PurgeExports runs on a schedule.
type PurgeExports struct{}

func (PurgeExports) Kind() string { return "purge_exports" }

type purger struct {
	river.WorkerDefaults[PurgeExports]
}

func (purger) Work(context.Context, *river.Job[PurgeExports]) error { return nil }

func main() {
	// SHOP_POSTGRES_URL. River's tables are created at boot (SHOP_JOBS_MIGRATE).
	// An API next to a separate worker process sets SHOP_JOBS_WORK=false: it
	// inserts jobs, and leaves working and scheduling them to the worker.
	a := gox.MustNew("shop", gox.HTTP(), postgres.Enable(), jobs.Enable(postgres.From))

	jobs.Register(a, &receipts{a: a})
	jobs.Register(a, purger{})
	// Cron, optionally with a zone ("CRON_TZ=America/New_York 0 0 * * *"), or "@every 5m".
	if err := jobs.Schedule(a, "0 3 * * *", PurgeExports{}); err != nil {
		os.Exit(1)
	}

	a.HandleFunc("POST /invoices/{id}/receipt", func(w http.ResponseWriter, r *http.Request) {
		ctx, id := r.Context(), r.PathValue("id")
		// InsertTx: the job exists only if the change that needs it commits.
		err := pgx.BeginFunc(ctx, postgres.From(a), func(tx pgx.Tx) error {
			// FOR UPDATE makes concurrent requests for one invoice take turns,
			// so only the first finds the receipt not requested yet.
			var requested bool
			err := tx.QueryRow(ctx, "SELECT receipt_requested FROM invoices WHERE id = $1 FOR UPDATE", id).Scan(&requested)
			if errors.Is(err, pgx.ErrNoRows) {
				return gox.NotFound("invoice %s", id)
			}
			if err != nil || requested {
				return err // nil when already requested: the answer is 202 again
			}
			if _, err := tx.Exec(ctx, "UPDATE invoices SET receipt_requested = true WHERE id = $1", id); err != nil {
				return err
			}
			_, err = jobs.From(a).InsertTx(ctx, tx, SendReceipt{InvoiceID: id}, nil)
			return err
		})
		if err != nil {
			gox.Error(w, r, err)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})

	if err := a.Run(); err != nil {
		os.Exit(1)
	}
}
```

The route needs `receipt_requested boolean NOT NULL DEFAULT false` on
`invoices`. An invoice that does not exist gets a 404 and no job. Each invoice
gets one job however many times the route is called: a repeated call answers
202 like the first, so a client that lost the response can call again. River
retries a failed job, so one job can still run its worker more than once:
make the work safe to repeat, for example by passing the email provider an
idempotency key.

Every process registers the same workers, whether it works jobs or only
inserts them: a kind nobody registered cannot be enqueued. A process with no
worker at all still boots, and says so in its log.

The API and the worker can be the same binary. `jobs.Schedule` checks the
cron expression in both, but only a process that works jobs enqueues the
runs. With `SHOP_JOBS_WORK=false` everywhere, nothing is scheduled: keep at
least one process working jobs. An insert-only process logs how many
schedules it leaves out as `schedules_not_run`.

`jobs.From(a)` is the River client; everything River offers (unique jobs,
priorities, per-job timeouts, the River UI) works as documented upstream.
