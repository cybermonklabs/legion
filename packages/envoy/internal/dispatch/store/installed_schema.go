package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// WithInstalledSchemaGuard refuses recorded migrations this image does not cover
// before migration effects. Ordinary stores keep their rolling-release policy.
func WithInstalledSchemaGuard() OpenOption {
	return func(options *openOptions) {
		options.installedSchemaGuard = true
	}
}

// WithInstalledSchemaReady checks a guarded store's recorded schema under the
// migration session key and calls ready while still holding that key. It gives up
// with context.DeadlineExceeded where the key and the check take longer than
// pgmigrate.LockTimeout, and then does not call ready. The callback must return after
// opening readiness or serving, not run the serving loop. An ordinary store calls
// ready without acquiring the key or checking the schema.
func (s *Store) WithInstalledSchemaReady(ctx context.Context, ready func() error) error {
	if !s.installedSchemaGuard {
		return ready()
	}
	migrations, err := s.loadSet(embeddedMigrations)
	if err != nil {
		return err
	}
	ctx, cancel := clock.Deadline{}.WithTimeout(s.clk(), ctx, pgmigrate.LockTimeout)
	defer cancel()
	return s.withSessionKey(ctx, migrationLockKey, migrationLockName, func(ctx context.Context, conn *pgxpool.Conn) error {
		if err := s.locking.PinSession(ctx, conn.Conn()); err != nil {
			return fmt.Errorf("pin the runner's settings: %w", err)
		}
		if err := pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			if err := refuseAnotherSchema(ctx, tx); err != nil {
				return err
			}
			return s.checkInstalledSchema(ctx, tx, migrations, true)
		}); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return ready()
	})
}

func (s *Store) checkInstalledSchema(ctx context.Context, q pgmigrate.Querier, migrations []pgmigrate.Migration, requireRecorded bool) error {
	if !s.installedSchemaGuard {
		return nil
	}
	recorded, err := pgmigrate.ReadRecorded(ctx, q, versionTable)
	if err != nil {
		return fmt.Errorf("installed schema check: %w", err)
	}
	check := pgmigrate.CheckRecorded(migrations, recorded)
	if requireRecorded && check.Recorded == 0 {
		return fmt.Errorf("installed schema check refused: %s records no version or does not exist; no schema compatibility was established", versionTable)
	}
	var failures []error
	for _, version := range check.NoFile {
		failures = append(failures, fmt.Errorf("NO FILE version %d: this build has no migration of that version", version))
	}
	failures = append(failures, check.Refusals...)
	if len(failures) != 0 {
		return fmt.Errorf("installed schema check refused: %w", errors.Join(failures...))
	}
	return nil
}
