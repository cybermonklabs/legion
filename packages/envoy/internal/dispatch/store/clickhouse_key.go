package store

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/poolguard"
)

// ClickHouseMigrationLockKey is the session-level advisory key Dispatch's ClickHouse migration
// runner (internal/dispatch/telemetry) holds while it reads the store's applied versions and
// applies the rest: "CHSCHEMA" as a 64-bit key, which no hashtext key reaches, for the reason
// processes.registryLock gives. It is a key of its own, not migrationLockKey, so a ClickHouse
// that is slow or down never holds Dispatch's Postgres migrations, nor the auto-deployer's read
// of them, behind it. Exported for a test that holds it to keep a runner waiting.
const ClickHouseMigrationLockKey int64 = 0x4348534348454D41

// clickHouseKeyName is how the log lines and errors name ClickHouseMigrationLockKey.
const clickHouseKeyName = "the ClickHouse migration advisory lock"

// WithClickHouseMigrationKey runs fn while this process holds ClickHouseMigrationLockKey, so two
// replicas that boot at once never apply ClickHouse's migrations together. It takes the key as
// the Postgres runner takes its own: on one connection of the shared pool, session-level, by
// polling (pollSessionKey), and it gives the key and the connection back through
// unlockSessionKey, which returns the connection to the pool only once Postgres answers the
// unlock true. fn holds no transaction: what it does is ClickHouse's, over HTTP. A lock that
// fails closes the connection, as inMigrationLockTx's does, since the failed statement may be
// the one that took the key.
func (s *Store) WithClickHouseMigrationKey(ctx context.Context, fn func(context.Context) error) error {
	if s == nil || s.Pool == nil {
		return errors.New("take " + clickHouseKeyName + ": store pool required")
	}
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	ctx, unmark := poolguard.HoldsConnection(ctx)
	defer unmark()
	if err := s.pollSessionKey(ctx, conn.Conn(), ClickHouseMigrationLockKey, clickHouseKeyName); err != nil {
		s.closeAndDrop(ctx, conn)
		return err
	}
	defer unlockSessionKey(conn, ClickHouseMigrationLockKey, clickHouseKeyName)
	return fn(ctx)
}
