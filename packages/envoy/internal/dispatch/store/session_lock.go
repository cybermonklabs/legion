package store

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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

// RowTryBound sets a bounded row try's bound, $1 milliseconds, as both its lock_timeout, which
// bounds each lock wait apart, and its statement_timeout, which bounds the whole statement with its
// table, tuple and transaction waits in turn. Both are local to the transaction the try runs in, so
// the connection's own settings are back once that transaction ends.
const RowTryBound = `select set_config('lock_timeout', $1, true), set_config('statement_timeout', $1, true)`

// WaitForSessionLock takes the session-level advisory lock that lock, a pg_advisory_lock call,
// takes on conn with args, waiting for it while ctx lasts, in tries of at most SessionLockTry
// each. Each try is one batch, sessionLockTryBound and then lock, and so one implicit transaction
// of its own that ends when the try does: the wait that succeeds is no part of any transaction the
// caller opens after it. A try Postgres ends at its lock_timeout (SQLSTATE 55P03) is followed by a
// read of whether this backend holds the lock anyway, in the try's mode (heldReadOf), then by
// unlock, the pg_advisory_unlock or pg_advisory_unlock_shared call of the same lock with the same
// args, only where the read finds the grant, and then at once by the next try while ctx has not
// ended; every other error ends the wait. A try that kept no grant runs no unlock, so Postgres
// logs no WARNING for it and sends the client no notice.
//
// The read is there because a try that ends at its lock_timeout can still have been granted the
// lock. Postgres reads the timeout's interrupt before it reads that a holder's release woke it
// with the grant, raises the timeout's error, and the error's cleanup keeps the grant
// (LockErrorCleanup's GrantAwaitedLock, src/backend/storage/lmgr/proc.c). A session-level lock
// outlives the try's aborted transaction, so the session then holds the lock once although the
// try answered 55P03, and the next try would take it a second time, which the caller's one unlock
// never gives back: the connection would go back to its pool holding the lock, and every other
// session would wait on it for as long as that connection lives.
//
// The grant the read finds is the one the try kept, and no earlier one. Postgres grants a session
// a further request of an advisory lock it already holds in the same mode at once, even while
// other sessions wait for that lock (PostgreSQL's documentation, "Advisory Locks"; LockAcquire
// finds the lock in the backend's own lock table and queues behind no waiter), so a try that
// waited and ended at its lock_timeout shows the session held no grant of the lock in that mode
// before it. The read and the unlock name the try's mode alone, so a hold of the lock in the other
// mode, which the session may have, is neither found nor given back.
//
// The read is derived from unlock (heldReadOf), which every wait does before its first try: an
// unlock of a shape the derivation does not know is refused there, with held false, so such a key
// fails wherever it is held, not only once a try first ends at its lock_timeout.
//
// It answers nil once conn holds the lock. Otherwise held says whether conn may hold it: false
// only where the unlock was refused before any try, or every try ended at its lock_timeout, its
// read answered and any grant it found was given back, and ctx ended between two tries, so the
// session holds nothing of the lock; true where a try, a read or an unlock failed in any other
// way, since a server error can arrive after the grant (a pg_cancel_backend caught after the lock
// function returned, say) and a session-level lock outlives the transaction that error rolls back,
// and true too where the lock was granted but ctx had ended by then, so a caller that has gone
// takes nothing on with it. A caller gives back a lock conn may hold as it gives back one it
// holds, through duty.FreeSessionLock, which closes the connection out of its pool where Postgres
// does not answer that the unlock freed it; a try whose context ended inside its statement has had
// its connection closed by pgx already, and the session's end frees whatever it held.
func WaitForSessionLock(ctx context.Context, conn *pgxpool.Conn, lock, unlock string, args ...any) (held bool, err error) {
	return waitForSessionLockUntil(ctx, conn, time.Time{}, "", lock, unlock, args...)
}

// heldReads holds heldReadOf's statements by the unlock statement each was derived from.
var heldReads sync.Map

// heldReadOf is the statement that answers whether this backend holds, granted, the advisory lock
// unlock gives back, in unlock's mode, from the row pg_locks shows for that lock; it takes unlock's
// own arguments. unlock is `select pg_advisory_unlock(<args>)`, whose mode is ExclusiveLock, or
// `select pg_advisory_unlock_shared(<args>)`, whose mode is ShareLock, and its args, split at their
// top-level commas (topLevelArguments), are one bigint key or two int4 keys. Postgres shows a lock
// of one bigint key with the key's high 32 bits as classid, its low 32 bits as objid and objsubid
// 1, and a lock of two int4 keys with the first as classid, the second as objid, each as an
// unsigned 32-bit number, and objsubid 2 (SET_LOCKTAG_INT64 and SET_LOCKTAG_INT32,
// src/include/storage/lock.h), in the database the lock was taken in. Any other unlock is refused.
func heldReadOf(unlock string) (string, error) {
	if read, ok := heldReads.Load(unlock); ok {
		return read.(string), nil
	}
	mode := "ShareLock"
	call, ok := strings.CutPrefix(unlock, "select pg_advisory_unlock_shared(")
	if !ok {
		mode = "ExclusiveLock"
		call, ok = strings.CutPrefix(unlock, "select pg_advisory_unlock(")
	}
	if !ok {
		return "", fmt.Errorf("the unlock %q is no pg_advisory_unlock or pg_advisory_unlock_shared call, whose grant a wait can read", unlock)
	}
	list, ok := strings.CutSuffix(call, ")")
	if !ok {
		return "", fmt.Errorf("the unlock %q holds more than its pg_advisory_unlock call, whose grant a wait can read", unlock)
	}
	args, err := topLevelArguments(list)
	if err != nil {
		return "", fmt.Errorf("the unlock %q: %w", unlock, err)
	}
	var classid, objid, objsubid string
	switch len(args) {
	case 1:
		key := "(" + args[0] + ")::bigint"
		classid = "((" + key + " >> 32) & 4294967295)::oid"
		objid = "(" + key + " & 4294967295)::oid"
		objsubid = "1"
	case 2:
		classid = "((" + args[0] + ")::int4::bigint & 4294967295)::oid"
		objid = "((" + args[1] + ")::int4::bigint & 4294967295)::oid"
		objsubid = "2"
	default:
		return "", fmt.Errorf("the unlock %q takes %d keys, where a pg_advisory_unlock call takes one bigint or two int4", unlock, len(args))
	}
	read := `select exists (select 1 from pg_catalog.pg_locks where locktype = 'advisory'` +
		` and pid = pg_catalog.pg_backend_pid() and granted and mode = '` + mode + `'` +
		` and database = (select oid from pg_catalog.pg_database where datname = pg_catalog.current_database())` +
		` and classid = ` + classid + ` and objid = ` + objid + ` and objsubid = ` + objsubid + `)`
	heldReads.Store(unlock, read)
	return read, nil
}

// topLevelArguments splits list, the arguments of one SQL call, at the commas outside every
// parenthesis and every single-quoted string (two quotes in a row inside a string stand for one
// quote it holds, and toggle the string closed and open again), and trims each argument. It refuses
// an unbalanced parenthesis or quote and an empty argument.
func topLevelArguments(list string) ([]string, error) {
	var args []string
	depth, quoted, start := 0, false, 0
	for i := range len(list) {
		switch c := list[i]; {
		case c == '\'':
			quoted = !quoted
		case quoted:
		case c == '(':
			depth++
		case c == ')':
			if depth--; depth < 0 {
				return nil, fmt.Errorf("its arguments close a parenthesis they never opened")
			}
		case c == ',' && depth == 0:
			args = append(args, strings.TrimSpace(list[start:i]))
			start = i + 1
		}
	}
	if depth != 0 || quoted {
		return nil, fmt.Errorf("its arguments leave a parenthesis or a quote open")
	}
	args = append(args, strings.TrimSpace(list[start:]))
	if slices.Contains(args, "") {
		return nil, fmt.Errorf("its arguments hold an empty one")
	}
	return args, nil
}

// sessionLockTryName is the statement that names a try (WithHoldApplicationName): set_config's
// third argument makes application_name local to the try's transaction, so pg_stat_activity shows
// the name while the try waits and the connection's own name again the moment the try ends,
// whatever it answers.
const sessionLockTryName = `select set_config('application_name', $1, true)`

// waitForSessionLockUntil is WaitForSessionLock, ending also at deadline where one is given: the
// last try waits no longer than what is left before it, at least a millisecond, since a
// lock_timeout of 0 waits for ever, and a try that ends at its lock_timeout at or past the
// deadline answers that try's own error once its read has answered and any grant it found has
// been given back, holding nothing. A name that is not empty is the application_name each try
// shows while it waits (sessionLockTryName).
func waitForSessionLockUntil(ctx context.Context, conn *pgxpool.Conn, deadline time.Time, name, lock, unlock string, args ...any) (held bool, err error) {
	read, err := heldReadOf(unlock)
	if err != nil {
		return false, err
	}
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		try := &pgx.Batch{}
		try.Queue(sessionLockTryBound, tryTimeout(deadline))
		if name != "" {
			try.Queue(sessionLockTryName, name)
		}
		try.Queue(lock, args...)
		tryErr := conn.SendBatch(ctx, try).Close()
		if tryErr == nil {
			return true, ctx.Err()
		}
		if !IsLockNotAvailable(tryErr) {
			return true, tryErr
		}
		// The grant a try ended at its lock_timeout may have kept (the comment above
		// WaitForSessionLock), read and given back where the read finds it, before the next try or
		// the answer.
		var kept bool
		if err := conn.QueryRow(ctx, read, args...).Scan(&kept); err != nil {
			return true, fmt.Errorf("read whether a try ended at its lock_timeout kept its grant: %w", err)
		}
		if kept {
			var freed bool
			if err := conn.QueryRow(ctx, unlock, args...).Scan(&freed); err != nil {
				return true, fmt.Errorf("give back the grant a try ended at its lock_timeout kept: %w", err)
			}
			if !freed {
				return true, fmt.Errorf("give back the grant a try ended at its lock_timeout kept: the unlock freed nothing")
			}
		}
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			return false, tryErr
		}
	}
}

// tryTimeout is the lock_timeout of a wait's next try: SessionLockTry, or less where deadline,
// where one is given, is nearer, at least a millisecond, since a lock_timeout of 0 waits for ever.
func tryTimeout(deadline time.Time) string {
	if !deadline.IsZero() {
		if left := max(time.Until(deadline), time.Millisecond); left < SessionLockTry {
			return strconv.FormatInt(left.Milliseconds(), 10)
		}
	}
	return sessionLockTryTimeout
}

// waitForSessionLocksUntil takes every key of keys at session level on conn, in the order given,
// each try one batch: sessionLockTryBound, the try's name where name is not empty
// (sessionLockTryName), and each key's lock. Keys no one holds cost one round trip however many
// there are. The batch is one implicit transaction, under one lock_timeout for each key's wait.
//
// A try Postgres ends at a key's lock_timeout (SQLSTATE 55P03) gives the whole set back before it
// waits again, in one round trip: the keys granted before the refused one, which a session-level
// lock keeps past the try's abort, and the refused key where its read finds the grant the try kept
// (the comment above WaitForSessionLock), which takes a second round trip. It then waits for the
// refused key alone (waitForSessionLockUntil), holding no key of the set, gives that key back once
// it holds it, and tries the set again. So no wait of it holds a key of the set, and keys given in
// one order every holder of several of them shares (HoldRooms) close no cycle.
//
// deadline and name are waitForSessionLockUntil's. It answers nil once conn holds every key.
// Otherwise held says whether conn may hold any of them: false only where an unlock was refused
// before any try, or ctx or deadline ended a wait once the set had been given back.
func waitForSessionLocksUntil(ctx context.Context, conn *pgxpool.Conn, deadline time.Time, name string, keys []AdvisoryKey) (held bool, err error) {
	reads := make([]string, len(keys))
	for index, key := range keys {
		if reads[index], err = heldReadOf(key.Unlock); err != nil {
			return false, fmt.Errorf("hold %s: %w", key.What, err)
		}
	}
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		try := &pgx.Batch{}
		try.Queue(sessionLockTryBound, tryTimeout(deadline))
		if name != "" {
			try.Queue(sessionLockTryName, name)
		}
		granted := 0
		for _, key := range keys {
			try.Queue(key.Session, key.Args...).Exec(func(pgconn.CommandTag) error {
				granted++
				return nil
			})
		}
		tryErr := conn.SendBatch(ctx, try).Close()
		if tryErr == nil {
			return true, ctx.Err()
		}
		failed := keys[min(granted, len(keys)-1)]
		if !IsLockNotAvailable(tryErr) || granted == len(keys) {
			return true, fmt.Errorf("hold %s: %w", failed.What, tryErr)
		}
		if err := giveBackRefusedTry(ctx, conn, keys[:granted], failed, reads[granted]); err != nil {
			return true, fmt.Errorf("hold %s: %w", failed.What, err)
		}
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			return false, fmt.Errorf("hold %s: %w", failed.What, tryErr)
		}
		if held, err := waitForSessionLockUntil(ctx, conn, deadline, name, failed.Session, failed.Unlock, failed.Args...); err != nil {
			return held, fmt.Errorf("hold %s: %w", failed.What, err)
		}
		back := &pgx.Batch{}
		queueGiveBack(back, failed)
		if err := conn.SendBatch(ctx, back).Close(); err != nil {
			return true, err
		}
	}
}

// giveBackRefusedTry gives back what a try of several keys that refused took: each of granted,
// whose unlocks must answer true, and refused only where read, its heldReadOf, finds the grant the
// try kept.
func giveBackRefusedTry(ctx context.Context, conn *pgxpool.Conn, granted []AdvisoryKey, refused AdvisoryKey, read string) error {
	back := &pgx.Batch{}
	for _, key := range granted {
		queueGiveBack(back, key)
	}
	var kept bool
	back.Queue(read, refused.Args...).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(&kept); err != nil {
			return fmt.Errorf("read whether a try ended at its lock_timeout kept its grant: %w", err)
		}
		return nil
	})
	if err := conn.SendBatch(ctx, back).Close(); err != nil || !kept {
		return err
	}
	back = &pgx.Batch{}
	queueGiveBack(back, refused)
	return conn.SendBatch(ctx, back).Close()
}

// queueGiveBack queues key's unlock on batch, which must answer true: the session held the key.
func queueGiveBack(batch *pgx.Batch, key AdvisoryKey) {
	batch.Queue(key.Unlock, key.Args...).QueryRow(func(row pgx.Row) error {
		var freed bool
		if err := row.Scan(&freed); err != nil {
			return fmt.Errorf("give back the hold of %s: %w", key.What, err)
		}
		if !freed {
			return fmt.Errorf("give back the hold of %s: the session did not hold it", key.What)
		}
		return nil
	})
}
