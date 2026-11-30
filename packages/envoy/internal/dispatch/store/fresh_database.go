package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// RecordsNoMigration answers whether schema_migrations records no version: a database no runner
// of Dispatch has migrated, which Migrate then creates from empty, so every row it will hold is one
// this build writes. It reads the recorded versions alone (pgmigrate.RecordedVersions), in a
// read-only transaction of its own on the pool, and no other table, so a boot reads it before
// Migrate at the cost of one catalog lookup and one read of the version table.
func (s *Store) RecordsNoMigration(ctx context.Context) (bool, error) {
	var recorded map[int]bool
	if err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		recorded, err = pgmigrate.RecordedVersions(ctx, tx, versionTable)
		return err
	}); err != nil {
		return false, fmt.Errorf("read the versions %s records: %w", versionTable, err)
	}
	return len(recorded) == 0, nil
}
