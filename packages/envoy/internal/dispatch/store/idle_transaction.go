package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"path/filepath"
	"runtime"
	"slices"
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

// CommandReadIdle is AllowIdle's limit for an operator's command that computes over one read-only snapshot, or writes it out,
// between its reads. The snapshot holds no lock that a write waits for.
const CommandReadIdle = 5 * time.Minute

const idleTransactionSetting = "idle_in_transaction_session_timeout"

// AllowIdle lets tx sit idle until it ends while it waits for work that ends by its own limit. The session outlives the
// work by IdleTransactionTimeout: were the session to end first, its locks would go while the work went on.
func AllowIdle(ctx context.Context, tx pgx.Tx, limit time.Duration) error {
	if _, err := tx.Exec(ctx, AllowIdleSetting(limit)); err != nil {
		return fmt.Errorf("let the transaction wait for %s: %w", limit, err)
	}
	return nil
}

// AllowIdleSetting is AllowIdle's statement, for a transaction whose begin sends it along (pgx.TxOptions.BeginQuery) and so
// pays no round trip for it. A limit that has passed counts as 0, because Postgres takes a bound of 0 for none.
func AllowIdleSetting(limit time.Duration) string {
	return "set local " + idleTransactionSetting + " = " + idleBound(limit)
}

func idleBound(limit time.Duration) string {
	return strconv.FormatInt((max(limit, 0) + IdleTransactionTimeout).Milliseconds(), 10)
}

// OpenTransaction is a transaction that has begun: a pgx.Tx, or a connection whose holder began one on it.
type OpenTransaction interface {
	Queryer
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// AllowIdleDuring is AllowIdle for the time of one wait. The bound that tx had holds again once wait returns. Its error is
// the transaction's own, and says nothing of what wait found.
func AllowIdleDuring(ctx context.Context, tx OpenTransaction, limit time.Duration, wait func()) error {
	var before string
	if err := tx.QueryRow(ctx, `
		with before as materialized (select current_setting('`+idleTransactionSetting+`') as bound)
		select bound, set_config('`+idleTransactionSetting+`', $1, true) from before`, idleBound(limit)).Scan(&before, nil); err != nil {
		return fmt.Errorf("let the transaction wait for %s: %w", limit, err)
	}
	wait()
	// The bound read back from the server is bound as a parameter, so no text of it is SQL.
	if _, err := tx.Exec(ctx, `select set_config('`+idleTransactionSetting+`', $1, true)`, before); err != nil {
		return fmt.Errorf("put the transaction's idle bound back: %w", err)
	}
	return nil
}

// ErrLimitReached is Within's answer for work that its limit ended.
var ErrLimitReached = errors.New("work reached its own limit")

// Within runs run, work that a transaction waits for, for limit at most. Where the limit ends it while ctx still runs, the
// answer is ErrLimitReached and one line in the log names the work and the caller of Within. Whoever waits for the work gets
// the answer of an outage, so that line alone shows a limit that is too short.
func Within(ctx context.Context, logger *slog.Logger, limit time.Duration, work string, run func(context.Context) error) error {
	limited, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	err := run(limited)
	if err == nil || limited.Err() == nil || ctx.Err() != nil {
		return err
	}
	ReportDeadline(limited, logger, limit, work)
	return fmt.Errorf("%w: %s did not end within %s: %w", ErrLimitReached, work, limit, err)
}

// ReportDeadline is the report of Within for a caller that got ctx with its limit already set. It logs only once ctx has
// reached its deadline, so it can be deferred.
func ReportDeadline(ctx context.Context, logger *slog.Logger, limit time.Duration, work string) {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		logger.Warn("dispatch: work that a transaction waits for reached its own limit", "work", work, "limit", limit, "place", placeOutsideStore())
	}
}

// EndedSession is a session that Postgres ended for sitting idle in a transaction.
type EndedSession struct {
	// Pool is the session's pool, by its name in PoolTable or the one given to Pool.ConfigNamed.
	Pool string
	// PID is the backend's process id, by which Postgres's own log names the session.
	PID uint32
	// Place is the code that sent the session's next statement, whose transaction sat idle.
	Place string
}

func reportingIdleSessionEnds(pool string, next pgconn.PgErrorHandler, ended func(EndedSession)) pgconn.PgErrorHandler {
	return func(conn *pgconn.PgConn, pgErr *pgconn.PgError) bool {
		if SQLStateOf(pgErr.Code).Is(pgerrcode.IdleInTransactionSessionTimeout) {
			ended(EndedSession{Pool: pool, PID: conn.PID(), Place: placeOutsideStore()})
		}
		return next(conn, pgErr)
	}
}

var belowCallers = []string{
	"github.com/sjawhar/envoy/internal/dispatch/store",
	"github.com/sjawhar/envoy/internal/dispatch/asof.",
	"github.com/jackc/",
}

func placeOutsideStore() string {
	var calls [64]uintptr
	frames := runtime.CallersFrames(calls[:runtime.Callers(2, calls[:])])
	for {
		frame, more := frames.Next()
		if !slices.ContainsFunc(belowCallers, func(prefix string) bool { return strings.HasPrefix(frame.Function, prefix) }) {
			return fmt.Sprintf("%s (%s:%d)", path.Base(frame.Function), filepath.Base(frame.File), frame.Line)
		}
		if !more {
			return "unknown"
		}
	}
}
