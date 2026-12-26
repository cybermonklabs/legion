package duty

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

var ErrSessionClosed = errors.New("the connection was closed before the unlock; its locks go with its session")

var errLockNotHeld = errors.New("the unlock reports this session did not hold the lock")

type sessionLockConnection interface {
	LeaseReader
	Conn() *pgx.Conn
	Release()
	Hijack() *pgx.Conn
}

func FreeSessionLock[U sessionUnlock](conn *pgxpool.Conn, unlock U, args ...any) error {
	return FreeSessionLockOn(clock.Real(), conn, unlock, args...)
}

func FreeSessionLockOn[U sessionUnlock](c clock.Clock, conn *pgxpool.Conn, unlock U, args ...any) error {
	return freeSessionLock(c, conn, nil, unlock, args...)
}

type sessionUnlock interface {
	advisorystore.Unlock | string
}

func FreeSessionLockThenReset(conn *pgxpool.Conn, reset func(context.Context, *pgx.Conn) error, unlock advisorystore.Unlock) error {
	return freeSessionLock(clock.Real(), conn, reset, unlock)
}

func freeSessionLock[U sessionUnlock](c clock.Clock, conn sessionLockConnection, reset func(context.Context, *pgx.Conn) error, unlock U, args ...any) error {
	if conn.Conn().IsClosed() {
		advisorystore.ReportClosed(conn.Conn())
		conn.Release()
		return ErrSessionClosed
	}
	ctx, cancel := LeaseCallOn(c)
	defer cancel()
	var freed bool
	var err error
	switch unlock := any(unlock).(type) {
	case advisorystore.Unlock:
		freed, err = unlock.Try(ctx, conn)
	case string:
		err = conn.QueryRow(ctx, unlock, args...).Scan(&freed)
	}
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
