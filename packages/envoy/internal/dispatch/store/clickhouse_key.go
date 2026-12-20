package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// clickHouseMigrationLockKey is the session-level advisory key Dispatch's ClickHouse migration
// runner (internal/dispatch/telemetry) holds while it reads the store's applied versions and
// applies the rest: "CHSCHEMA" as a 64-bit key, which no hashtext key reaches, for the reason
// processes.registryLock gives. It is a key of its own, not migrationLockKey, so a ClickHouse
// that is slow or down never holds Dispatch's Postgres migrations, nor the auto-deployer's read
// of them, behind it.
const clickHouseMigrationLockKey int64 = 0x4348534348454D41

// clickHouseKeyName is how the log lines and errors name clickHouseMigrationLockKey.
const clickHouseKeyName = "the ClickHouse migration advisory lock"

// WithClickHouseMigrationKey runs fn while this process holds clickHouseMigrationLockKey, so two
// replicas that boot at once never apply ClickHouse's migrations together. It takes the key as
// the Postgres runner takes its own (withSessionKey). fn holds no transaction: what it does is
// ClickHouse's, over HTTP.
func (s *Store) WithClickHouseMigrationKey(ctx context.Context, fn func(context.Context) error) error {
	if s == nil || s.Pool == nil {
		return errors.New("take " + clickHouseKeyName + ": store pool required")
	}
	return s.withSessionKey(ctx, clickHouseMigrationLockKey, clickHouseKeyName, func(ctx context.Context, conn *pgxpool.Conn) error {
		return pgx.BeginFunc(ctx, conn, func(pgx.Tx) error { return fn(ctx) })
	})
}
