package store

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// IdleTransactionTimeout is how long a session may sit idle inside a transaction before Postgres ends it. A frozen process
// or a cut link keeps its transactions open, and their locks hold up each write that needs the same rows. A session that
// waits for a lock runs a statement, so it is not idle. Postgres counts each gap between two statements by itself.
const IdleTransactionTimeout = 15 * time.Second

const idleTransactionSetting = "idle_in_transaction_session_timeout"

// AllowIdle lets tx sit idle until it ends while it waits for work that ends by its own limit. The session outlives the
// work by IdleTransactionTimeout: were the session to end first, its locks would go while the work went on.
func AllowIdle(ctx context.Context, tx pgx.Tx, limit time.Duration) error {
	bound := strconv.FormatInt((limit + IdleTransactionTimeout).Milliseconds(), 10)
	if _, err := tx.Exec(ctx, "set local "+idleTransactionSetting+" = "+bound); err != nil {
		return fmt.Errorf("let the transaction wait for %s: %w", limit, err)
	}
	return nil
}

// AllowIdleDuring is AllowIdle for the time of one wait. The bound that tx had holds again once wait returns.
func AllowIdleDuring(ctx context.Context, tx pgx.Tx, limit time.Duration, wait func() error) error {
	var before string
	if err := tx.QueryRow(ctx, "select current_setting('"+idleTransactionSetting+"')").Scan(&before); err != nil {
		return fmt.Errorf("read the transaction's idle bound: %w", err)
	}
	if err := AllowIdle(ctx, tx, limit); err != nil {
		return err
	}
	waited := wait()
	if _, err := tx.Exec(ctx, "set local "+idleTransactionSetting+" = '"+before+"'"); err != nil && waited == nil {
		return fmt.Errorf("put the transaction's idle bound back: %w", err)
	}
	return waited
}

func reportIdleSessionEnds(config *pgx.ConnConfig, ended func(application string, pid uint32)) {
	keepOpen := config.OnPgError
	config.OnPgError = func(conn *pgconn.PgConn, pgErr *pgconn.PgError) bool {
		if pgErr.Code == pgerrcode.IdleInTransactionSessionTimeout {
			ended(conn.ParameterStatus("application_name"), conn.PID())
		}
		return keepOpen(conn, pgErr)
	}
}
