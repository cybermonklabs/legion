package duty

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
)

var ErrSessionClosed = errors.New("the connection was closed before the unlock; its locks go with its session")

var errLockNotHeld = errors.New("the unlock reports this session did not hold the lock")

func FreeSessionLock(conn *pgxpool.Conn, unlock string, args ...any) error {
	return FreeSessionLockOn(clock.Real(), conn, unlock, args...)
}

func FreeSessionLockOn(c clock.Clock, conn *pgxpool.Conn, unlock string, args ...any) error {
	return freeSessionLock(c, conn, nil, unlock, args...)
}

func FreeSessionLockThenReset(conn *pgxpool.Conn, reset func(context.Context, *pgx.Conn) error, unlock string, args ...any) error {
	return freeSessionLock(clock.Real(), conn, reset, unlock, args...)
}

// FreeSessionUnlock is FreeSessionLock for the session lock of a registry take. It frees the lock
// through unlock, so the take's hold timer stops at the unlock's answer.
func FreeSessionUnlock(conn *pgxpool.Conn, unlock advisorystore.Unlock) error {
	return FreeSessionUnlockOn(clock.Real(), conn, unlock)
}

func FreeSessionUnlockThenReset(conn *pgxpool.Conn, reset func(context.Context, *pgx.Conn) error, unlock advisorystore.Unlock) error {
	return freeSession(clock.Real(), conn, reset, unlock.Try)
}

func FreeSessionUnlockOn(c clock.Clock, conn *pgxpool.Conn, unlock advisorystore.Unlock) error {
	return freeSession(c, conn, nil, unlock.Try)
}

// CloseSession closes conn's session after err, the failure of a session-level take on conn, and
// answers err joined with the close's own failure. The server can grant the lock as the take
// fails, as when a cancel races the grant, and the pool keeps a connection whose request's client
// ended its statement, so the connection must not go back to the pool: pgxpool destroys a closed
// connection as its caller releases it, and the session's end frees the lock.
func CloseSession(conn *pgx.Conn, err error) error {
	ctx, cancel := LeaseCall()
	defer cancel()
	return errors.Join(err, conn.Close(ctx))
}

func freeSessionLock(c clock.Clock, conn *pgxpool.Conn, reset func(context.Context, *pgx.Conn) error, unlock string, args ...any) error {
	return freeSession(c, conn, reset, func(ctx context.Context, q advisorystore.RowQuerier) (bool, error) {
		freed := false
		err := q.QueryRow(ctx, unlock, args...).Scan(&freed)
		return freed, err
	})
}

func freeSession(c clock.Clock, conn *pgxpool.Conn, reset func(context.Context, *pgx.Conn) error, free func(context.Context, advisorystore.RowQuerier) (bool, error)) error {
	if conn.Conn().IsClosed() {
		advisorystore.ReportClosed(conn.Conn())
		conn.Release()
		return ErrSessionClosed
	}
	ctx, cancel := LeaseCallOn(c)
	defer cancel()
	freed, err := free(ctx, conn)
	if err == nil && !freed {
		err = errLockNotHeld
	}
	if err == nil && reset != nil {
		resetCtx, resetCancel := LeaseCallOn(c)
		defer resetCancel()
		err = reset(resetCtx, conn.Conn())
	}
	if err == nil {
		conn.Release()
		return nil
	}
	dead := conn.Hijack()
	closeCtx, closeCancel := LeaseCallOn(c)
	defer closeCancel()
	closeErr := dead.Close(closeCtx)
	advisorystore.ReportClosed(dead)
	if closeErr != nil {
		return fmt.Errorf("%w; close its connection: %v", err, closeErr)
	}
	return err
}
