// Package pgpool opens a pgx connection pool for a program that owns its
// startup. It needs nothing from the gox framework and reads no environment
// variable: the caller passes the URL or a parsed configuration. A pool it
// returns has reached the server, a pool that could not is closed before
// the error comes back, and no error carries the URL or the password.
//
// A service built with gox.New passes postgres.Enable instead, which adds
// the configuration section, readiness, tracing and metrics.
package pgpool

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/guilhermebr/gox/postgres/internal/connerr"
	"github.com/guilhermebr/gox/postgres/internal/pool"
)

// what names the setting to fix in the errors.
const what = "the database URL"

// DefaultPingTimeout is how long Open and OpenConfig wait for the first
// ping unless WithPingTimeout says otherwise.
const DefaultPingTimeout = 10 * time.Second

// Open parses url, builds the pool and pings the server. It is ParseConfig
// followed by OpenConfig, for a program that sizes the pool in the URL
// (pool_max_conns and the like) or keeps the pgx defaults.
func Open(ctx context.Context, url string, opts ...Option) (*pgxpool.Pool, error) {
	cfg, err := ParseConfig(url)
	if err != nil {
		return nil, err
	}
	return OpenConfig(ctx, cfg, opts...)
}

// ParseConfig reads url as pgxpool.ParseConfig does, pool parameters
// included, for a program that changes the configuration before OpenConfig.
// Unlike the pgx error, the one it returns never holds the connection
// string: it names what to check and keeps only an unreadable certificate
// or key file as the cause.
func ParseConfig(url string) (*pgxpool.Config, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("postgres: %w", connerr.Parse(what, url, err))
	}
	return cfg, nil
}

// OpenConfig builds the pool from cfg, which comes from ParseConfig or
// pgxpool.ParseConfig, and pings the server. Everything set on cfg is kept
// and cfg itself is not changed. When the ping fails or ctx ends first, the
// pool is closed before OpenConfig returns the cause.
func OpenConfig(ctx context.Context, cfg *pgxpool.Config, opts ...Option) (*pgxpool.Pool, error) {
	if cfg == nil {
		return nil, errors.New("postgres: open pool: nil config: pass the result of pgpool.ParseConfig")
	}
	o := open(ctx, cfg, opts)
	if o.err != nil {
		return nil, o.err
	}
	return o.pool, nil
}

// opened is the outcome of open. On an error the pool, when one was built,
// is already closed; it is kept so that tests can see that.
type opened struct {
	pool *pgxpool.Pool
	err  error
}

func open(ctx context.Context, cfg *pgxpool.Config, opts []Option) opened {
	o := options{pingTimeout: DefaultPingTimeout}
	for _, opt := range opts {
		opt(&o)
	}
	cfg = cfg.Copy()
	if o.tracer != nil {
		cfg.ConnConfig.Tracer = o.tracer
	}
	p, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return opened{err: fmt.Errorf("postgres: create pool: %w", err)}
	}
	if err := pool.Ping(ctx, p, o.pingTimeout, what); err != nil {
		pool.Abandon(p)
		return opened{pool: p, err: err}
	}
	return opened{pool: p}
}

// Option configures Open and OpenConfig.
type Option func(*options)

type options struct {
	pingTimeout time.Duration
	tracer      pgx.QueryTracer
}

// WithPingTimeout bounds the first ping, connecting included, in place of
// DefaultPingTimeout. The context passed to Open bounds it as well.
func WithPingTimeout(d time.Duration) Option {
	return func(o *options) { o.pingTimeout = d }
}

// WithTracer traces every query of the pool with t, replacing the tracer of
// the configuration. The package brings no tracer of its own: pass one built
// on the telemetry the program already uses.
func WithTracer(t pgx.QueryTracer) Option {
	return func(o *options) { o.tracer = t }
}
