package store

import (
	"context"
	"fmt"
	"log/slog"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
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

// ReportLimitReached logs that work which a transaction waits for was ended by its own limit. Its caller gets the answer of
// an outage, so this line alone shows a limit that is too short for the work. work says what the transaction waited for.
func ReportLimitReached(logger *slog.Logger, work string, limit time.Duration) {
	logger.Warn("dispatch: work that a transaction waits for reached its own limit", "work", work, "limit", limit, "place", placeOutsideStore())
}

// EndedSession is a session that Postgres ended for sitting idle in a transaction.
type EndedSession struct {
	// Application is the application_name of the session's pool.
	Application string
	// PID is the backend's process id, by which Postgres's own log names the session.
	PID uint32
	// Place is the code that sent the session's next statement, whose transaction sat idle.
	Place string
}

func reportIdleSessionEnds(config *pgx.ConnConfig, ended func(EndedSession)) {
	keepOpen := config.OnPgError
	config.OnPgError = func(conn *pgconn.PgConn, pgErr *pgconn.PgError) bool {
		if pgErr.Code == pgerrcode.IdleInTransactionSessionTimeout {
			ended(EndedSession{Application: conn.ParameterStatus("application_name"), PID: conn.PID(), Place: placeOutsideStore()})
		}
		return keepOpen(conn, pgErr)
	}
}

const storePackage = "github.com/sjawhar/envoy/internal/dispatch/store"

func placeOutsideStore() string {
	var calls [64]uintptr
	frames := runtime.CallersFrames(calls[:runtime.Callers(2, calls[:])])
	for {
		frame, more := frames.Next()
		if !strings.HasPrefix(frame.Function, storePackage) && !strings.HasPrefix(frame.Function, "github.com/jackc/") {
			return fmt.Sprintf("%s (%s:%d)", path.Base(frame.Function), filepath.Base(frame.File), frame.Line)
		}
		if !more {
			return "unknown"
		}
	}
}
