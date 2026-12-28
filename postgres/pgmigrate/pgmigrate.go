// Package pgmigrate applies SQL migrations to a Postgres database. It needs
// nothing from the gox framework: a deploy command, a test bootstrap or a
// service with its own startup calls Up with a URL and the migration files.
// A service built with gox.New passes postgres.WithMigrations to
// postgres.Enable instead, which runs the same code at boot.
package pgmigrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"

	"github.com/golang-migrate/migrate/v4"
	pgxmigrate "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/guilhermebr/gox/postgres/internal/connerr"
)

// Up applies every pending up migration in fsys to the database at url and
// returns nil when there is nothing left to apply. The files follow the
// golang-migrate layout (NNNN_name.up.sql and .down.sql) and sit at the root
// of fsys or under a single chain of subdirectories, so an embed.FS of
// migrations/*.sql works as it is.
//
// It opens one dedicated connection and closes it when done. golang-migrate
// holds an advisory lock on the connection it is given for as long as that
// connection lives; running it over the shared pool starved a service under
// a rolling deploy.
//
// url is the one the pool takes: its pool parameters (pool_max_conns and the
// like) are accepted and do not apply to that single connection. No error
// carries the URL or the password.
func Up(ctx context.Context, url string, fsys fs.FS, opts ...Option) error {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	if fsys == nil {
		return errors.New("postgres: migrate: nil filesystem")
	}
	root, err := migrationRoot(fsys)
	if err != nil {
		return err
	}
	src, err := iofs.New(fsys, root)
	if err != nil {
		return fmt.Errorf("postgres: migrations: %w", err)
	}

	cc, err := connConfig(url)
	if err != nil {
		return fmt.Errorf("postgres: migrate: %w", connerr.Parse("the database URL", url, err))
	}
	db := sql.OpenDB(stdlib.GetConnector(*cc))
	db.SetMaxOpenConns(1)
	defer func() { _ = db.Close() }()
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("postgres: migrate: %w", connerr.Connect("the database URL", cc, err))
	}
	driver, err := pgxmigrate.WithInstance(db, &pgxmigrate.Config{MigrationsTable: o.table})
	if err != nil {
		return fmt.Errorf("postgres: migrate: driver: %w", err)
	}
	m, err := migrate.NewWithInstance("iofs", src, "pgx5", driver)
	if err != nil {
		return fmt.Errorf("postgres: migrate: %w", err)
	}
	defer func() { _, _ = m.Close() }()

	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("postgres: migrate: %w", err)
	}
	return nil
}

// connConfig reads url the way the pool does. pgx alone takes
// pool_max_conns and the other pool parameters for session parameters and
// sends them to the server, which refuses the connection.
func connConfig(url string) (*pgx.ConnConfig, error) {
	pc, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	return pc.ConnConfig, nil
}

// Option configures Up.
type Option func(*options)

type options struct {
	table string
}

// WithTable stores the applied versions in another table than
// schema_migrations, for a database where another framework already owns
// that name. The name is a plain identifier.
func WithTable(name string) Option {
	return func(o *options) { o.table = name }
}

// migrationRoot finds the directory holding the .sql files: the root of
// fsys, or its single subdirectory (embed.FS keeps "migrations/" as a
// prefix), so both `//go:embed migrations/*.sql` and a fs.Sub work.
func migrationRoot(fsys fs.FS) (string, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return "", fmt.Errorf("postgres: migrations: %w", err)
	}
	dir := "."
	for {
		var dirs []fs.DirEntry
		hasSQL := false
		for _, e := range entries {
			if e.IsDir() {
				dirs = append(dirs, e)
			} else if len(e.Name()) > 4 && e.Name()[len(e.Name())-4:] == ".sql" {
				hasSQL = true
			}
		}
		if hasSQL {
			return dir, nil
		}
		if len(dirs) != 1 {
			return "", fmt.Errorf("postgres: migrations: no .sql files found under %q", dir)
		}
		if dir == "." {
			dir = dirs[0].Name()
		} else {
			dir += "/" + dirs[0].Name()
		}
		if entries, err = fs.ReadDir(fsys, dir); err != nil {
			return "", fmt.Errorf("postgres: migrations: %w", err)
		}
	}
}
