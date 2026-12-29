// Package connerr builds the errors for a connection string that could not
// be parsed or a server that could not be reached, without the password.
package connerr

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Parse describes a connection string pgx could not parse. what names
// the setting to fix. The pgx error is not wrapped: it holds the raw
// connection string, password included, and masks it only on a best-effort
// basis. An unreadable certificate or key file is the one cause that is kept.
func Parse(what, connString string, err error) error {
	const hint = "check the host, port, sslmode and the other parameters"
	var file *fs.PathError
	if errors.As(err, &file) && !ambiguous(connString) {
		return fmt.Errorf("parse %s: %s: %w", what, hint, file)
	}
	return fmt.Errorf("parse %s: %s (details omitted: they can hold the password)", what, hint)
}

// Connect describes a failed connection to the server cc points at.
// what names the setting to check. It keeps the cause (a *pgconn.PgError, a
// network or a context error) but drops the *pgconn.ConnectError around it,
// whose Config holds the password.
func Connect(what string, cc *pgx.ConnConfig, err error) error {
	if ambiguous(cc.ConnString()) {
		return fmt.Errorf("connect to %s: it has an unencoded @ after the host, so part of the password may be read as the host or the database: write @ as %%40 and / as %%2F to see the cause", what)
	}
	var connect *pgconn.ConnectError
	if errors.As(err, &connect) {
		err = connect.Unwrap()
	}
	return fmt.Errorf("connect to %s (user=%s database=%s host=%s port=%d): %w", what, cc.User, cc.Database, cc.Host, cc.Port, err)
}

// IsURL reports whether pgx reads connString as a URL. It takes anything
// else for keyword/value settings, whatever the scheme.
func IsURL(connString string) bool {
	return strings.HasPrefix(connString, "postgres://") || strings.HasPrefix(connString, "postgresql://")
}

// ambiguous reports whether a piece of the password may have been parsed as
// another component. pgx ends the user and password at the first @ before
// any /, so an unencoded @ or / in the password leaves an @ further on.
func ambiguous(connString string) bool {
	_, rest, ok := strings.Cut(connString, "://")
	if !IsURL(connString) {
		return ok
	}
	if i := strings.IndexAny(rest, "@/"); i >= 0 && rest[i] == '@' {
		rest = rest[i+1:]
	}
	return strings.Contains(rest, "@")
}
