package store

import (
	"context"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// SessionLockTry is the longest one try for a session-level advisory lock waits before Postgres
// ends the statement at its lock_timeout (SQLSTATE 55P03) and the waiter tries again. Each try is
// its own implicit transaction, so two seconds keeps a long wait from holding one transaction
// open for the holder's whole lifetime. This bounds the lock wait, not the caller's later work.
//
// While a try waits the waiter is queued behind the holder in Postgres's own lock queue, as
// pg_locks shows. A try that ends at its lock_timeout leaves that queue, and the next try queues
// again behind every waiter that arrived meanwhile, so waiters keep their order of arrival only
// within one try.
const SessionLockTry = 2 * time.Second

// sessionLockTryTimeout is SessionLockTry as the server reads lock_timeout, in milliseconds.
var sessionLockTryTimeout = strconv.FormatInt(SessionLockTry.Milliseconds(), 10)

// sessionLockTryBound is the statement that holds the try sent with it in one batch to
// SessionLockTry: set_config's third argument makes lock_timeout local to the batch's transaction,
// so the session's own lock_timeout is back once the try ends, whatever it answers, and the
// connection goes back to its pool as it came.
const sessionLockTryBound = `select set_config('lock_timeout', $1, true)`

// WaitForSessionLock takes the session-level advisory lock that lock, a pg_advisory_lock call,
// takes on conn with args, waiting for it while ctx lasts, in tries of at most SessionLockTry
// each. Each try is one batch, sessionLockTryBound and then lock, and so one implicit transaction
// of its own that ends when the try does: the wait that succeeds is no part of any transaction the
// caller opens after it. A try Postgres ends at its lock_timeout (SQLSTATE 55P03) took nothing, and
// is followed at once by the next while ctx has not ended; every other error ends the wait.
//
// It answers nil once conn holds the lock. Otherwise held says whether conn may hold it: false
// only where every try ended at its lock_timeout and ctx ended between two tries, so nothing was
// granted; true where a try failed in any other way, since a server error can arrive after the
// grant (a pg_cancel_backend caught after the lock function returned, say) and a session-level lock
// outlives the transaction that error rolls back, and true too where the lock was granted but ctx
// had ended by then, so a caller that has gone takes nothing on with it. A caller gives back a lock
// conn may hold as it gives back one it holds, through duty.FreeSessionLock, which closes the
// connection out of its pool where Postgres does not answer that the unlock freed it; a try whose
// context ended inside its statement has had its connection closed by pgx already, and the
// session's end frees whatever it held.
func WaitForSessionLock(ctx context.Context, conn *pgxpool.Conn, lock string, args ...any) (held bool, err error) {
	return waitForSessionLockUntil(ctx, conn, time.Time{}, "", lock, args...)
}

// sessionLockTryName is the statement that names the try sent with it in one batch
// (WithHoldApplicationName): set_config's third argument makes application_name local to the
// batch's transaction, so pg_stat_activity shows the name while the try waits and the
// connection's own name again the moment the try ends, whatever it answers.
const sessionLockTryName = `select set_config('application_name', $1, true)`

// waitForSessionLockUntil is WaitForSessionLock, ending also at deadline where one is given: the
// last try waits no longer than what is left before it, at least a millisecond, since a
// lock_timeout of 0 waits for ever, and a try that ends at its lock_timeout at or past the
// deadline answers that try's own error, having taken nothing. A name that is not empty is the
// application_name each try shows while it waits (sessionLockTryName).
func waitForSessionLockUntil(ctx context.Context, conn *pgxpool.Conn, deadline time.Time, name, lock string, args ...any) (held bool, err error) {
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		timeout := sessionLockTryTimeout
		if !deadline.IsZero() {
			if left := max(time.Until(deadline), time.Millisecond); left < SessionLockTry {
				timeout = strconv.FormatInt(left.Milliseconds(), 10)
			}
		}
		try := &pgx.Batch{}
		try.Queue(sessionLockTryBound, timeout)
		if name != "" {
			try.Queue(sessionLockTryName, name)
		}
		try.Queue(lock, args...)
		err := conn.SendBatch(ctx, try).Close()
		if err == nil {
			if err := ctx.Err(); err != nil {
				return true, err
			}
			return true, nil
		}
		if !isLockNotAvailable(err) {
			return true, err
		}
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			return false, err
		}
	}
}
