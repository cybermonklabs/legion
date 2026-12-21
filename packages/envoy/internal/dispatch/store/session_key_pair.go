package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/poolguard"
)

// FollowRemovalLockNamespace is the first key of a follow removal's legacy lock ("FRML"), which
// api takes for the legacy part of one removal record, with the hashtext of the record's event id
// as text for the second key, so a request and the maintenance sweep never run the legacy part of
// one record at once. It is a namespace of its own among the module's two-key locks
// (OwnerLockNamespace's list), so it shares no key with an owner lock, a lease, the native removal
// step's gate or a room, whatever an event id hashes to.
const FollowRemovalLockNamespace int32 = 0x46524D4C

// ErrSessionKeyPairHeld is WithSessionKeyPair's answer where another session holds the key past
// the caller's wait, or at its one try: fn did not run.
var ErrSessionKeyPairHeld = errors.New("another session holds the advisory key")

// sessionKeyPairLock and sessionKeyPairUnlock take and free a two-key session advisory lock whose
// second key is the hashtext of a text, as the owner locks key theirs (ownerLock).
const (
	sessionKeyPairLock   = "select pg_try_advisory_lock($1, hashtext($2::text))"
	sessionKeyPairUnlock = "select pg_advisory_unlock($1, hashtext($2::text))"
)

// WithSessionKeyPair runs fn while a connection of the shared pool holds the two-key session
// advisory lock (namespace, hashtext(key)), in withSessionKey's order: acquire a pooled
// connection, mark the context as holding it (poolguard.HoldsConnection), so the pool refuses its
// caller a second one, take the key, run fn on that connection, then free the key and reset the
// session before the connection goes back (duty.FreeSessionLockThenReset, pgmigrate.ResetSession),
// or close it out of the pool where its lock state is unknown. The key is never taken by a
// blocking call: with wait above zero it is polled, pg_try_advisory_lock with a pause between two
// tries on the store's clock, until wait has passed; with wait zero it is tried once. A key still
// held then answers ErrSessionKeyPairHeld at once, with the connection given back, since a refused
// try leaves the session as it found it. A try that fails closes the connection, as
// withSessionKey's does: a server-side error can come after the grant.
func (s *Store) WithSessionKeyPair(
	ctx context.Context, namespace int32, key string, wait time.Duration, fn func(context.Context, *pgxpool.Conn) error,
) error {
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	ctx, unmark := poolguard.HoldsConnection(ctx)
	defer unmark()
	granted, err := s.pollSessionKeyPair(ctx, conn.Conn(), namespace, key, wait)
	if err != nil {
		closeAndDrop(ctx, conn, s.lockTimeout())
		return err
	}
	if !granted {
		conn.Release()
		return ErrSessionKeyPairHeld
	}
	defer freeSessionKeyPair(conn, namespace, key)
	return fn(ctx, conn)
}

// pollSessionKeyPair tries the key on conn until it is granted or wait has passed on the store's
// clock, pausing as pollSessionKey does (migrationLockBackoff) but never past the wait's end; a
// wait of zero is one try. The try goes in exec mode, as pollSessionKey's does, since the session's
// reset empties the connection's statement cache.
func (s *Store) pollSessionKeyPair(ctx context.Context, conn *pgx.Conn, namespace int32, key string, wait time.Duration) (bool, error) {
	clk := s.clk()
	until := clk.Now().Add(wait)
	pause := migrationLockBackoff.Next(0)
	for {
		var granted bool
		if err := conn.QueryRow(ctx, sessionKeyPairLock, pgx.QueryExecModeExec, namespace, key).Scan(&granted); err != nil {
			return false, fmt.Errorf("take the advisory key (%d, %q): %w", namespace, key, err)
		}
		left := until.Sub(clk.Now())
		if granted || left <= 0 {
			return granted, nil
		}
		if err := clk.Sleep(ctx, min(pause, left)); err != nil {
			return false, err
		}
		pause = migrationLockBackoff.Next(pause)
	}
}

// freeSessionKeyPair frees the key WithSessionKeyPair took on conn and gives conn back once its
// session is reset, or closes it where the unlock or the reset did not answer (unlockSessionKey's
// rule).
func freeSessionKeyPair(conn *pgxpool.Conn, namespace int32, key string) {
	err := duty.FreeSessionLockThenReset(conn, pgmigrate.ResetSession, sessionKeyPairUnlock, namespace, key)
	switch {
	case err == nil:
	case errors.Is(err, duty.ErrSessionClosed):
		slog.Info("dispatch: an advisory key's connection was closed before the unlock; its session ended the key",
			"namespace", namespace, "key", key, "error", err)
	default:
		slog.Error("dispatch: an advisory key was not released; its connection leaves the pool",
			"namespace", namespace, "key", key, "error", err)
	}
}
