package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

const clickHouseMigrationLockKey = advisorystore.ClickHouseMigrationKey

const clickHouseKeyName = "the ClickHouse migration advisory lock"

// WithClickHouseMigrationKey runs fn while a Postgres session holds the key of the event store's
// migrations (telemetry.Lock). held asks that session, whose end frees the key.
func (s *Store) WithClickHouseMigrationKey(ctx context.Context, fn func(ctx context.Context, held func(context.Context) error) error) error {
	if s == nil || s.Pool == nil {
		return errors.New("take " + clickHouseKeyName + ": store pool required")
	}
	return s.withSessionKey(ctx, advisorystore.LockClickHouseMigration(), clickHouseMigrationLockKey, clickHouseKeyName, func(ctx context.Context, conn *pgxpool.Conn) error {
		return fn(ctx, func(ctx context.Context) error {
			check, cancel := s.clk().WithTimeout(ctx, s.lockTimeout())
			defer cancel()
			return conn.Ping(check)
		})
	})
}
