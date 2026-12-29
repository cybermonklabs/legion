package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func waitsForDeferredIndex(m pgmigrate.Migration, recorded map[int]bool) bool {
	if m.Baseline == nil {
		return false
	}
	for _, c := range m.Baseline.Covers {
		if deferredIndexVersion(c.Version) && !recorded[c.Version] {
			return true
		}
	}
	return false
}

func coversDeferredIndex(m pgmigrate.Migration) bool {
	return waitsForDeferredIndex(m, nil)
}

func servingSelection(migrations []pgmigrate.Migration, recorded map[int]bool) func(version int) bool {
	if len(recorded) == 0 {
		var newest *pgmigrate.Baseline
		for _, m := range migrations {
			if m.Baseline != nil {
				newest = m.Baseline
			}
		}
		covered := map[int]bool{}
		if newest != nil {
			for _, c := range newest.Covers {
				covered[c.Version] = true
			}
		}
		return func(version int) bool { return !deferredIndexVersion(version) || covered[version] }
	}
	waiting := map[int]bool{}
	for _, m := range migrations {
		if waitsForDeferredIndex(m, recorded) {
			waiting[m.Version] = true
		}
	}
	return func(version int) bool { return !deferredIndexVersion(version) && !waiting[version] }
}

func (s *Store) executeBaselineWith(ctx context.Context, locking pgmigrate.Locking, migrations []pgmigrate.Migration, baseline pgmigrate.Migration) (rewritten []pgx.Identifier, recorded []int, err error) {
	err = locking.RetryLockTimeouts(ctx, baseline.Name, func(ctx context.Context) error {
		rewritten, recorded = nil, nil
		return s.inMigrationLockTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			if err := locking.Pin(ctx, tx); err != nil {
				return fmt.Errorf("pin the runner's settings: %w", err)
			}
			var recordsAny bool
			if err := tx.QueryRow(ctx, "select exists (select from schema_migrations)", pgx.QueryExecModeExec).Scan(&recordsAny); err != nil {
				return fmt.Errorf("check that schema_migrations records no version: %w", err)
			}
			if recordsAny {
				return nil
			}
			if err := locking.ExecBaseline(ctx, tx, baseline, s.Pool.Config().BeforeConnect); err != nil {
				return executeError{err}
			}
			versions, err := pgmigrate.RecordBaseline(ctx, tx, versionTable, migrations, baseline)
			if err != nil {
				return err
			}
			tables, err := rewrittenTables(ctx, tx)
			if err != nil {
				return fmt.Errorf("read the tables the baseline rewrote: %w", err)
			}
			rewritten, recorded = tables, versions
			if s.inBaseline != nil {
				return s.inBaseline(ctx)
			}
			return nil
		})
	})
	if err != nil {
		return nil, nil, err
	}
	return rewritten, recorded, nil
}

func rewrittenTables(ctx context.Context, tx pgx.Tx) ([]pgx.Identifier, error) {
	var counts string
	if err := tx.QueryRow(ctx, "select current_setting('track_counts')", pgx.QueryExecModeExec).Scan(&counts); err != nil {
		return nil, err
	}
	if counts != "on" {
		return nil, fmt.Errorf("track_counts is %s, so pg_stat_xact_user_tables counts no row the baseline rewrote", counts)
	}
	rows, err := tx.Query(ctx, "select schemaname::text, relname::text from pg_stat_xact_user_tables where n_tup_upd + n_tup_del > 0 order by schemaname, relname", pgx.QueryExecModeExec)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (pgx.Identifier, error) {
		var schema, table string
		err := row.Scan(&schema, &table)
		return pgx.Identifier{schema, table}, err
	})
}

func (s *Store) vacuumRewritten(ctx context.Context, locking pgmigrate.Locking, tables []pgx.Identifier) error {
	for _, table := range tables {
		name := table.Sanitize()
		err := locking.RetryTableLockTimeouts(ctx, "a runner's vacuum of a table a baseline rewrote", name, func(ctx context.Context) error {
			return s.withSessionKey(ctx, advisorystore.LockMigration(), migrationLockKey, migrationLockName, func(ctx context.Context, conn *pgxpool.Conn) error {
				if err := locking.PinSession(ctx, conn.Conn()); err != nil {
					return fmt.Errorf("pin the runner's settings: %w", err)
				}
				var exists bool
				if err := conn.QueryRow(ctx, "select to_regclass($1) is not null", pgx.QueryExecModeExec, name).Scan(&exists); err != nil {
					return err
				}
				if !exists {
					return nil
				}
				if _, err := conn.Exec(ctx, "select "+pgmigrate.ClearTimeoutsSQL, pgx.QueryExecModeExec); err != nil {
					return fmt.Errorf("clear the session's statement and transaction timeouts: %w", err)
				}
				_, err := conn.Exec(ctx, "vacuum (index_cleanup on) "+name, pgx.QueryExecModeSimpleProtocol)
				return err
			})
		})
		if err != nil {
			return fmt.Errorf("vacuum %s: %w", name, err)
		}
	}
	return nil
}
