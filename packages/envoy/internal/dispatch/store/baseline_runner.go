package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// waitsForDeferredIndex is whether m is a baseline that covers an optional index migration
// (deferredIndexVersion) that recorded lacks. On a table that records versions, the serving start
// applies the files such a baseline covers one by one and leaves that index to the background
// build, so the baseline's record waits for that build: the serving start's selection
// (servingSelection), the deferred build's record of the baseline (MigrateDeferredIndexes) and the
// readers that need only the schema a step-off boot serves with (requiredUnrecorded) all read it
// here.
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

// coversDeferredIndex is whether m is a baseline that covers an optional index migration: a
// baseline whose record the serving start can hold back (waitsForDeferredIndex).
func coversDeferredIndex(m pgmigrate.Migration) bool {
	return waitsForDeferredIndex(m, nil)
}

// servingSelection is what the serving start (MigrateForServing) admits of migrations, a whole set
// in version order, over a version table that records recorded.
//
// On a table that records no version, it admits every version but the optional index migrations
// (deferredIndexVersion) the newest baseline does not cover, so pgmigrate.PlanRun starts from that
// baseline, which builds the indexes it covers in its own transaction. A newer baseline covers every
// file an older one covers (pgmigrate's checkBaselines refuses a set where it does not), so the
// newest's covers are enough. A selection without the covered indexes would pass that baseline over:
// the run would apply the files it covers one by one and fail at its step, since the indexes stay
// unrecorded.
//
// On a table that records any version, it admits every version but the optional index migrations
// and each baseline that waits for one (waitsForDeferredIndex), which MigrateDeferredIndexes records
// once it has built them.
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

// executeBaselineWith runs baseline, the plan's for a version table the preparation read empty,
// in one transaction under the migration key (inMigrationLockTx), tried again on a lock timeout as
// a migration is (applyMigrationWith): it pins the transaction, reads whether schema_migrations
// records any version, and, where it records none, runs the baseline's statements
// (pgmigrate.Locking.ExecBaseline) and records every file it covers, each older baseline and itself
// (pgmigrate.RecordBaseline), so its statements and every record commit or roll back together. A
// table that records a version, which another boot wrote after this one's preparation, writes
// nothing here: the caller plans again. The read under the key decides, never the preparation's.
//
// It answers the tables the baseline's transaction updated or deleted rows of, read in that
// transaction (rewrittenTables), or none where it ran no baseline, for the caller to vacuum once
// the transaction has committed.
func (s *Store) executeBaselineWith(ctx context.Context, locking pgmigrate.Locking, migrations []pgmigrate.Migration, baseline pgmigrate.Migration) (rewritten []pgx.Identifier, err error) {
	err = locking.RetryLockTimeouts(ctx, baseline.Name, func(ctx context.Context) error {
		rewritten = nil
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
			if err := pgmigrate.RecordBaseline(ctx, tx, versionTable, migrations, baseline); err != nil {
				return err
			}
			tables, err := rewrittenTables(ctx, tx)
			if err != nil {
				return fmt.Errorf("read the tables the baseline rewrote: %w", err)
			}
			rewritten = tables
			if s.inBaseline != nil {
				return s.inBaseline(ctx)
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	return rewritten, nil
}

// rewrittenTables answers the tables whose rows tx updated or deleted, in name order, as
// pg_stat_xact_user_tables counts them: a baseline's are the tables of its UPDATE statements, which
// compute a varying column again in its load's transaction. The view also holds an earlier
// transaction's counts of the same session until the session flushes them, which can add a table
// the baseline did not rewrite, at the cost of a vacuum. The view counts nothing where track_counts
// is off, so it refuses such a session rather than answer none.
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

// vacuumRewritten vacuums each of tables, the tables a baseline's committed transaction rewrote,
// with INDEX_CLEANUP ON and no ANALYZE, before the runner plans again. A row the baseline set anew
// by an update that is not HOT, one that changes an indexed column or finds no room on the row's
// page, leaves a dead version, which pruning makes a dead item that only a vacuum that also
// vacuums the table's indexes frees. Once a table has grown so that those items sit on fewer than
// 2% of its pages, a plain VACUUM (INDEX_CLEANUP AUTO) skips index vacuuming and leaves them, and
// a page that holds one is not set all-visible.
//
// VACUUM cannot run in a transaction, so each runs on a connection outside one, under the
// migration key, taken again after the baseline's transaction (withSessionKey), so no other runner
// applies a step that takes that key while it runs, though an optional index build, which takes
// deferredIndexKey, can. Its lock wait is bounded by the store's Timeout
// (pgmigrate.Locking.PinSession) and tried again within the run's retry budget
// (pgmigrate.Locking.RetryTableLockTimeouts). Its statement and transaction timeouts are cleared
// for the session (pgmigrate.ClearTimeoutsSQL), which the key's release resets (unlockSessionKey):
// a role or database default shorter than the VACUUM would end it. A table another runner dropped
// in between is passed by. An error names the table and fails the run. A vacuum the run does not
// complete after the baseline's commit, because it or one before it failed, the process stopped or
// the run was cancelled, or the commit's answer was lost, is not done again: the next run finds
// versions recorded and runs no baseline, and the dead items stay until a vacuum of the table with
// index cleanup frees them.
func (s *Store) vacuumRewritten(ctx context.Context, locking pgmigrate.Locking, tables []pgx.Identifier) error {
	for _, table := range tables {
		name := table.Sanitize()
		err := locking.RetryTableLockTimeouts(ctx, "a runner's vacuum of a table a baseline rewrote", name, func(ctx context.Context) error {
			return s.withSessionKey(ctx, migrationLockKey, migrationLockName, func(ctx context.Context, conn *pgxpool.Conn) error {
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
