package postgres

import (
	"context"
	"io/fs"

	"github.com/guilhermebr/gox/postgres/pgmigrate"
)

// Migrate applies every pending up migration in fsys to the database at
// url. It is what Enable runs at boot. It is pgmigrate.Up, which a deploy
// script, a test bootstrap or a program that does not use gox.New calls
// without importing this package.
func Migrate(ctx context.Context, url string, fsys fs.FS, opts ...MigrateOption) error {
	return pgmigrate.Up(ctx, url, fsys, opts...)
}

// MigrateOption configures Migrate.
type MigrateOption = pgmigrate.Option

// WithMigrationsTable stores the applied versions in another table than
// schema_migrations, for a database where another framework already owns
// that name. Enable reads the same setting from POSTGRES_MIGRATIONS_TABLE.
func WithMigrationsTable(name string) MigrateOption {
	return pgmigrate.WithTable(name)
}
