package postgres

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"regexp"
	"time"

	"github.com/guilhermebr/gox/postgres/internal/connerr"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/guilhermebr/gox"
	"github.com/guilhermebr/gox/pkg/lifecycle"
)

type key struct{}

type options struct {
	migrations fs.FS
	hasMigrate bool
}

// Option configures Enable.
type Option func(*options)

// WithMigrations runs the SQL migrations in fsys (golang-migrate layout:
// NNNN_name.up.sql / .down.sql, anywhere in the tree) at boot, before the
// app reports ready. POSTGRES_MIGRATE=false skips them for deployments that
// migrate as a separate step; Migrate runs them standalone.
func WithMigrations(fsys fs.FS) Option {
	return func(o *options) {
		o.migrations = fsys
		o.hasMigrate = true
	}
}

// Enable declares a Postgres pool: it registers the POSTGRES config
// section and a component at StageDatastore that connects and pings on
// Start (a lazy pool must never report healthy), runs migrations, exposes
// readiness, closes on Stop, and traces queries and pool stats.
func Enable(opts ...Option) gox.Option {
	return func(b *gox.Builder) error {
		o := options{}
		for _, opt := range opts {
			opt(&o)
		}
		if o.hasMigrate && o.migrations == nil {
			return errors.New("postgres: WithMigrations(nil): pass an embed.FS with the migration files")
		}
		cfg := &Config{}
		b.ConfigSection("POSTGRES", cfg, "postgres.Enable()")
		b.Component(gox.StageDatastore, func(a *gox.App) (lifecycle.Component, error) {
			pool, err := newPool(cfg, a)
			if err != nil {
				return nil, err
			}
			c := &component{cfg: cfg, pool: pool, log: a.Log(), migrations: o.migrations}
			b.Set(key{}, pool)
			return c, nil
		})
		return nil
	}
}

// From returns the pool. It panics if Enable was not passed to gox.New.
func From(a *gox.App) *pgxpool.Pool {
	return gox.MustValue[*pgxpool.Pool](a, key{}, "postgres.From", "postgres.Enable()")
}

func newPool(cfg *Config, a *gox.App) (*pgxpool.Pool, error) {
	pc, err := pgxpool.ParseConfig(cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("postgres: %w", connerr.Parse("POSTGRES_URL", cfg.URL, err))
	}
	pc.MaxConns = cfg.MaxConns
	pc.MinConns = cfg.MinConns
	pc.MaxConnLifetime = cfg.MaxConnLifetime
	pc.MaxConnLifetimeJitter = jitter(cfg.MaxConnLifetime)
	pc.MaxConnIdleTime = cfg.MaxConnIdleTime
	pc.HealthCheckPeriod = cfg.HealthCheckPeriod
	pc.ConnConfig.ConnectTimeout = cfg.ConnectTimeout
	pc.ConnConfig.Tracer = newTracer(a)
	pool, err := pgxpool.NewWithConfig(context.Background(), pc)
	if err != nil {
		return nil, fmt.Errorf("postgres: create pool: %w", err)
	}
	return pool, nil
}

// jitter spreads connection recycling over a window so a fleet of pools
// started together does not drop every connection at the same instant.
func jitter(lifetime time.Duration) time.Duration {
	j := lifetime / 10
	if j > 5*time.Minute {
		j = 5 * time.Minute
	}
	if j <= 0 {
		j = time.Second
	}
	return j
}

type component struct {
	cfg        *Config
	pool       *pgxpool.Pool
	log        *slog.Logger
	migrations fs.FS
	metrics    func()
}

func (c *component) Name() string { return "postgres" }

// Start pings, then migrates on a dedicated short-lived connection: the
// migration lock lives on that connection, not in the shared pool. The
// lifecycle manager stops only components whose Start succeeded, so a failed
// Start closes the pool itself.
func (c *component) Start(ctx context.Context) error {
	if err := c.start(ctx); err != nil {
		c.abandon()
		return err
	}
	return nil
}

func (c *component) start(ctx context.Context) error {
	pingCtx, cancel := context.WithTimeout(ctx, c.cfg.ConnectTimeout)
	defer cancel()
	if err := c.pool.Ping(pingCtx); err != nil {
		return fmt.Errorf("postgres: ping: %w", connerr.Connect("POSTGRES_URL", c.pool.Config().ConnConfig, err))
	}
	c.log.Info("postgres connected", slog.String("database", c.pool.Config().ConnConfig.Database))
	if c.migrations != nil {
		if !c.cfg.Migrate {
			c.log.Info("postgres migrations skipped (POSTGRES_MIGRATE=false)")
		} else if err := Migrate(ctx, c.cfg.URL, c.migrations, WithMigrationsTable(c.cfg.MigrationsTable)); err != nil {
			return err
		}
	}
	c.metrics = registerPoolMetrics(c.pool)
	return nil
}

// Discard closes the pool when the app fails before Start: the pool dials its
// idle connections from the moment it is built.
func (c *component) Discard(context.Context) error {
	c.abandon()
	return nil
}

// abandonWait bounds how long a failed startup waits for the pool to close.
const abandonWait = time.Second

// abandon closes the pool after a failed startup. Close refuses new work at
// once, then waits for pending dials (up to the connect timeout) and for
// connections the service still holds, which may be forever. The wait goes
// on in the background so that it cannot hide the startup error.
func (c *component) abandon() {
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		c.pool.Close()
	}()
	select {
	case <-closed:
	case <-time.After(abandonWait):
	}
}

func (c *component) Stop(context.Context) error {
	if c.metrics != nil {
		c.metrics()
	}
	c.pool.Close()
	return nil
}

// Ready pings the database for /readyz.
func (c *component) Ready(ctx context.Context) error {
	return c.pool.Ping(ctx)
}

// Tx runs fn in a transaction: commit when fn returns nil, rollback
// otherwise (and on panic). The returned error is fn's error wrapped.
func Tx(ctx context.Context, pool *pgxpool.Pool, fn func(tx pgx.Tx) error) (err error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("postgres: begin: %w", err)
	}
	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback(ctx)
			panic(p)
		}
		if err != nil {
			_ = tx.Rollback(ctx)
		}
	}()
	if err = fn(tx); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return fmt.Errorf("postgres: commit: %w", err)
	}
	return nil
}

// TxWith is Tx with settings applied to the transaction first (SET LOCAL
// semantics): values that triggers, row-level security policies and
// functions read with current_setting(), such as the acting user for an
// audit trigger or the tenant for a policy. They exist only inside this
// transaction, on its connection, so nothing leaks through the pool. Names
// are "namespace.key"; values are passed as parameters.
func TxWith(ctx context.Context, pool *pgxpool.Pool, settings map[string]string, fn func(tx pgx.Tx) error) error {
	for name := range settings {
		if !settingName.MatchString(name) {
			return fmt.Errorf("postgres: setting %q must look like namespace.key", name)
		}
	}
	return Tx(ctx, pool, func(tx pgx.Tx) error {
		for name, value := range settings {
			if _, err := tx.Exec(ctx, "SELECT set_config($1, $2, true)", name, value); err != nil {
				return fmt.Errorf("postgres: set %s: %w", name, err)
			}
		}
		return fn(tx)
	})
}

var settingName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*\.[A-Za-z_][A-Za-z0-9_.]*$`)
