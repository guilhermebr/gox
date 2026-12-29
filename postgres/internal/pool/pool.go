// Package pool holds what opening a pool at startup needs wherever it is
// done: the first ping and the way out when it fails.
package pool

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/guilhermebr/gox/postgres/internal/connerr"
)

// Ping checks that p reaches its server within timeout. A lazy pool must
// never pass for a working one. what names the setting to check in the
// error, which holds the cause and never the password.
func Ping(ctx context.Context, p *pgxpool.Pool, timeout time.Duration, what string) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := p.Ping(ctx); err != nil {
		return fmt.Errorf("postgres: ping: %w", connerr.Connect(what, p.Config().ConnConfig, err))
	}
	return nil
}

// abandonWait bounds how long a failed startup waits for the pool to close.
const abandonWait = time.Second

// Abandon closes p after a failed startup. Close refuses new work at once,
// then waits for pending dials (up to the connect timeout) and for
// connections the caller still holds, which may be forever. The wait goes
// on in the background so that it cannot hide the startup error.
func Abandon(p *pgxpool.Pool) {
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		p.Close()
	}()
	select {
	case <-closed:
	case <-time.After(abandonWait):
	}
}
