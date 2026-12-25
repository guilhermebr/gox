package jobs

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"
	"github.com/riverqueue/river/rivertype"
	"github.com/robfig/cron/v3"

	"github.com/guilhermebr/gox"
	"github.com/guilhermebr/gox/pkg/lifecycle"
)

type (
	clientKey  struct{}
	featureKey struct{}
)

type feature struct {
	cfg     *Config
	workers *river.Workers
	client  *river.Client[pgx.Tx]
	log     *slog.Logger

	mu         sync.Mutex
	registered int
	schedules  int
}

func (f *feature) add(fn func(*river.Workers)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f.workers)
	f.registered++
}

func (f *feature) hasWorkers() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.registered > 0
}

func (f *feature) addSchedule() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.schedules++
}

func (f *feature) scheduleCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.schedules
}

// Enable declares the job queue on the pool that pool returns; pass
// postgres.From. It registers the JOBS config section and a component that
// migrates River's tables, works jobs with the app (after the datastores are
// up, before the HTTP server), and drains them on shutdown: running jobs get
// the shutdown budget to finish, then their contexts are cancelled.
//
// Register workers and schedules after New and before Run:
//
//	jobs.Register(a, &SendReceipt{})
//	jobs.Schedule(a, "0 3 * * *", PurgeExports{})
func Enable(pool func(*gox.App) *pgxpool.Pool) gox.Option {
	return func(b *gox.Builder) error {
		cfg := &Config{}
		b.ConfigSection("JOBS", cfg, "jobs.Enable()")
		f := &feature{cfg: cfg, workers: river.NewWorkers()}
		b.Component(gox.StageUser, func(a *gox.App) (lifecycle.Component, error) {
			p := pool(a)
			if p == nil {
				return nil, fmt.Errorf("jobs: Enable got a nil pool; pass postgres.From and add postgres.Enable() to gox.New")
			}
			f.log = a.Log().With(slog.String("component", "jobs"))
			rc := &river.Config{
				Workers:      f.workers,
				Logger:       f.log,
				ErrorHandler: &errorLogger{log: a.Log()},
			}
			if cfg.Work {
				rc.Queues = map[string]river.QueueConfig{river.QueueDefault: {MaxWorkers: cfg.MaxWorkers}}
			}
			client, err := river.NewClient(riverpgxv5.New(p), rc)
			if err != nil {
				return nil, fmt.Errorf("jobs: %w", err)
			}
			f.client = client
			b.Set(clientKey{}, client)
			b.Set(featureKey{}, f)
			return &component{f: f, pool: p}, nil
		})
		return nil
	}
}

// From returns the River client: Insert and InsertTx enqueue jobs, the
// latter inside the caller's transaction so a job exists only if the change
// that needs it committed. It panics if Enable was not passed to gox.New.
func From(a *gox.App) *river.Client[pgx.Tx] {
	return gox.MustValue[*river.Client[pgx.Tx]](a, clientKey{}, "jobs.From", "jobs.Enable()")
}

// Register adds the worker for one kind of job. Call it after New and
// before Run; a kind registered twice panics.
func Register[T river.JobArgs](a *gox.App, w river.Worker[T]) {
	gox.MustValue[*feature](a, featureKey{}, "jobs.Register", "jobs.Enable()").
		add(func(workers *river.Workers) { river.AddWorker(workers, w) })
}

// Schedule enqueues args on a schedule: a cron expression ("0 3 * * *",
// optionally prefixed with a zone, "CRON_TZ=America/New_York 0 0 * * *") or
// an interval ("@every 5m"). Only one process of a fleet enqueues each run.
//
// Only a process that works jobs enqueues them on a schedule. With
// JOBS_WORK=false the expression is still checked, so an API and its worker
// share the same calls, but the schedule does not run there: some other
// process has to work jobs.
func Schedule(a *gox.App, spec string, args river.JobArgs) error {
	f := gox.MustValue[*feature](a, featureKey{}, "jobs.Schedule", "jobs.Enable()")
	schedule, err := cron.ParseStandard(spec)
	if err != nil {
		return fmt.Errorf("jobs: schedule %q: %w", spec, err)
	}
	f.addSchedule()
	// River panics when a client that cannot work jobs is given a periodic one.
	if !f.cfg.Work {
		return nil
	}
	f.client.PeriodicJobs().Add(river.NewPeriodicJob(schedule, func() (river.JobArgs, *river.InsertOpts) { return args, nil }, nil))
	return nil
}

type component struct {
	f       *feature
	pool    *pgxpool.Pool
	started bool
}

func (c *component) Name() string { return "jobs" }

func (c *component) Start(ctx context.Context) error {
	if c.f.cfg.Migrate {
		m, err := rivermigrate.New(riverpgxv5.New(c.pool), nil)
		if err != nil {
			return fmt.Errorf("jobs: migrate: %w", err)
		}
		if _, err := m.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
			return fmt.Errorf("jobs: migrate: %w", err)
		}
	}
	// A service with no worker registered yet (jobs enabled before the first
	// one is written, or a process that only inserts) still boots and
	// enqueues; River refuses to start a worker loop with an empty bundle.
	// Neither runs its schedules, which the log says.
	notRun := slog.Int("schedules_not_run", c.f.scheduleCount())
	if !c.f.cfg.Work {
		c.f.log.InfoContext(ctx, "JOBS_WORK=false: this process only inserts jobs", notRun)
		return nil
	}
	if !c.f.hasWorkers() {
		c.f.log.WarnContext(ctx, "no job workers registered: this process only inserts jobs", notRun)
		return nil
	}
	// Jobs outlive the start-up context; Stop ends them.
	if err := c.f.client.Start(context.WithoutCancel(ctx)); err != nil {
		return fmt.Errorf("jobs: start: %w", err)
	}
	c.started = true
	return nil
}

func (c *component) Stop(ctx context.Context) error {
	if !c.started {
		return nil
	}
	if err := c.f.client.Stop(ctx); err != nil {
		hard, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = c.f.client.StopAndCancel(hard)
		return fmt.Errorf("jobs: stop: %w (running jobs were cancelled)", err)
	}
	return nil
}

// errorLogger reports failed attempts and panics with the service logger;
// River retries them either way.
type errorLogger struct{ log *slog.Logger }

func (e *errorLogger) HandleError(ctx context.Context, job *rivertype.JobRow, err error) *river.ErrorHandlerResult {
	e.log.WarnContext(ctx, "job failed", slog.String("kind", job.Kind), slog.Int64("job_id", job.ID),
		slog.Int("attempt", job.Attempt), slog.Int("max_attempts", job.MaxAttempts), slog.String("error", err.Error()))
	return nil
}

func (e *errorLogger) HandlePanic(ctx context.Context, job *rivertype.JobRow, panicVal any, trace string) *river.ErrorHandlerResult {
	e.log.ErrorContext(ctx, "job panicked", slog.String("kind", job.Kind), slog.Int64("job_id", job.ID),
		slog.Int("attempt", job.Attempt), slog.Any("panic", panicVal), slog.String("trace", trace))
	return nil
}
