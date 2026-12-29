package postgres

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"time"

	"github.com/guilhermebr/gox/postgres/internal/connerr"
)

// Config is the POSTGRES config section: BILLING_POSTGRES_URL and friends
// under a service prefixed BILLING.
//
// A pool setting written in the URL (pool_max_conns, pool_min_conns,
// pool_max_conn_lifetime, pool_max_conn_lifetime_jitter,
// pool_max_conn_idle_time, pool_health_check_period, connect_timeout) is
// accepted and then replaced by the field for it, default included: size
// the pool with the fields.
type Config struct {
	URL               string        `conf:"required,mask,help:postgres://user:pass@host:5432/db?sslmode=require"`
	MaxConns          int32         `conf:"default:10"`
	MinConns          int32         `conf:"default:2"`
	MaxConnLifetime   time.Duration `conf:"default:1h,help:jittered so a fleet does not recycle in lockstep"`
	MaxConnIdleTime   time.Duration `conf:"default:15m"`
	HealthCheckPeriod time.Duration `conf:"default:1m"`
	ConnectTimeout    time.Duration `conf:"default:10s"`
	Migrate           bool          `conf:"default:true,help:run embedded migrations at boot (WithMigrations)"`
	MigrationsTable   string        `conf:"default:schema_migrations,help:table recording applied migrations; rename it when another framework owns schema_migrations"`
}

var identifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)

// Validate checks the section after loading.
func (c *Config) Validate() error {
	var errs []error
	if !identifier.MatchString(c.MigrationsTable) {
		errs = append(errs, fmt.Errorf("POSTGRES_MIGRATIONS_TABLE must be a plain identifier (letters, digits, underscore), got %q", c.MigrationsTable))
	}
	if u, err := url.Parse(c.URL); err != nil || !connerr.IsURL(c.URL) || u.Host == "" {
		errs = append(errs, errors.New("POSTGRES_URL must be a URL like postgres://user:pass@host:5432/db?sslmode=require; percent-encode reserved characters in the password (value omitted: it can hold the password)"))
	}
	if c.MaxConns <= 0 {
		errs = append(errs, fmt.Errorf("POSTGRES_MAX_CONNS must be > 0, got %d", c.MaxConns))
	}
	if c.MinConns < 0 || c.MinConns > c.MaxConns {
		errs = append(errs, fmt.Errorf("POSTGRES_MIN_CONNS must be between 0 and MAX_CONNS (%d), got %d", c.MaxConns, c.MinConns))
	}
	if c.MaxConnLifetime <= 0 {
		errs = append(errs, fmt.Errorf("POSTGRES_MAX_CONN_LIFETIME must be > 0, got %v", c.MaxConnLifetime))
	}
	return errors.Join(errs...)
}
