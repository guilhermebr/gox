# Run migrations without the framework

`postgres/pgmigrate` applies SQL migrations with a URL and the files, and
nothing else: no `gox.New`, no configuration loader, no pool. Use it from a
deploy command, from a test that prepares a database, or from a service
that has its own startup.

```sql path=migrations/000001_create_invoices.up.sql
CREATE TABLE IF NOT EXISTS invoices (
    id     TEXT PRIMARY KEY,
    amount INTEGER NOT NULL CHECK (amount > 0)
);
```

```sql path=migrations/000001_create_invoices.down.sql
DROP TABLE IF EXISTS invoices;
```

```go path=migrations/migrations.go
// Package migrations embeds the SQL files; //go:embed cannot reach outside
// its own directory, so the files live next to this file.
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
```

```go path=cmd/migrate/main.go
// Command migrate applies the pending migrations and exits: the step a
// deploy runs before it starts the new version.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/guilhermebr/gox/postgres/pgmigrate"

	"example.com/shop/migrations"
)

func main() {
	if err := run(); err != nil {
		// No error from pgmigrate carries the URL or the password, so this
		// is safe to print in a deploy log.
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	// The context bounds the whole run, and a signal cancels it.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	// The URL can be the one the service's pool takes: pool parameters such
	// as pool_max_conns are accepted and ignored here. Up opens one
	// connection of its own, holds the migration lock on it, and closes it.
	//
	// Up returns nil when there is nothing to apply, so running it again is
	// safe. Two runs at once do not apply a migration twice: the lock puts
	// one after the other.
	return pgmigrate.Up(ctx, os.Getenv("DATABASE_URL"), migrations.FS)
}
```

A service with its own startup calls the same function before it opens its
listeners:

```go path=internal/startup/startup.go
// Package startup is the part of a service's boot that prepares the database.
package startup

import (
	"context"
	"fmt"

	"github.com/guilhermebr/gox/postgres/pgmigrate"

	"example.com/shop/migrations"
)

// Migrate applies the pending migrations. A database where another tool
// already owns schema_migrations takes pgmigrate.WithTable.
func Migrate(ctx context.Context, url string) error {
	if err := pgmigrate.Up(ctx, url, migrations.FS, pgmigrate.WithTable("shop_migrations")); err != nil {
		return fmt.Errorf("startup: %w", err)
	}
	return nil
}
```

Only up migrations are applied. The `.down.sql` files are part of the
layout and are not run by this package.

A service built with `gox.New` does not call `pgmigrate`: it passes
`postgres.WithMigrations(migrations.FS)` to `postgres.Enable`, which runs
the same code at boot (`docs/recipes/add-migration.md`).
