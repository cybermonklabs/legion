package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const appendWriterEvent = `insert into events (seq, type, actor, payload, notify)
	values (0, 'message-id.writer', '{"kind":"system","id":"test"}', '{}', false)`

type messageIDMigrationLock struct {
	relation string
	mode     string
	granted  bool
}

func readMessageIDMigrationLocks(t *testing.T, ctx context.Context, database *Store, pid uint32) []messageIDMigrationLock {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select c.relname, l.mode, l.granted
		from pg_locks l join pg_class c on c.oid = l.relation
		where l.pid = $1 and l.locktype = 'relation'
			and l.relation in ('public.duty_holds'::regclass, 'public.events'::regclass)
		order by c.relname, l.mode
	`, pid)
	if err != nil {
		t.Fatal(err)
	}
	locks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (messageIDMigrationLock, error) {
		var lock messageIDMigrationLock
		err := row.Scan(&lock.relation, &lock.mode, &lock.granted)
		return lock, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return locks
}

func TestEachMessageIDMigrationLocksOnlyItsOwnRelation(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		migration pgmigrate.Migration
		relation  string
		mode      string
		hold      string
	}{
		{buildHolderMigration(t), "duty_holds", "AccessExclusiveLock", `select holder from duty_holds limit 1`},
		{messageIDValuesMigration(t), "events", "ShareRowExclusiveLock", appendWriterEvent},
	} {
		t.Run(row.relation, func(t *testing.T) {
			t.Parallel()
			database := openMigratedTestStore(t, row.migration.Version-1)
			ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
			defer cancel()

			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.WithoutCancel(ctx))
			if _, err := holder.Exec(ctx, row.hold); err != nil {
				t.Fatalf("hold a conflicting lock on %s: %v", row.relation, err)
			}
			holderPID := holder.Conn().PgConn().PID()

			migrationTx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer migrationTx.Rollback(context.WithoutCancel(ctx))
			migrationPID := migrationTx.Conn().PgConn().PID()
			migrated := make(chan error, 1)
			migrationDone := make(chan struct{})
			go func() {
				defer close(migrationDone)
				migrated <- database.locking.Exec(ctx, migrationTx, row.migration, database.Pool.Config().BeforeConnect)
			}()
			defer func() {
				cancel()
				testwait.Receive(t, "the migration to return during cleanup", migrationDone)
			}()

			requireOnlyItsLock := func(when string, locks []messageIDMigrationLock, granted bool) {
				t.Helper()
				if !slices.Contains(locks, messageIDMigrationLock{row.relation, row.mode, granted}) {
					t.Errorf("%s, backend %d has no %s on %s with granted = %t: %+v", when, migrationPID, row.mode, row.relation, granted, locks)
				}
				for _, lock := range locks {
					if lock.relation != row.relation || lock.mode == "AccessExclusiveLock" && lock.mode != row.mode {
						t.Errorf("%s, backend %d holds or waits for %s on %s: %+v", when, migrationPID, lock.mode, lock.relation, locks)
					}
				}
			}

			waiting := testwait.UntilBeforeAnswer(t,
				"the migration to wait for "+row.relation+" behind the holder", row.migration.Name, migrated,
				func() ([]messageIDMigrationLock, bool) {
					var blockedByHolder bool
					if err := database.Pool.QueryRow(ctx, `select $1 = any(pg_blocking_pids($2))`, holderPID, migrationPID).Scan(&blockedByHolder); err != nil {
						t.Fatal(err)
					}
					return readMessageIDMigrationLocks(t, ctx, database, migrationPID), blockedByHolder
				})
			requireOnlyItsLock("while it waits", waiting, false)

			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("release %s: %v", row.relation, err)
			}
			if err := testwait.Receive(t, "the migration's SQL to finish in its open transaction", migrated); err != nil {
				t.Fatalf("apply %s: %v", row.migration.Name, err)
			}
			requireOnlyItsLock("before its commit", readMessageIDMigrationLocks(t, ctx, database, migrationPID), true)
			if err := migrationTx.Commit(ctx); err != nil {
				t.Fatalf("commit %s: %v", row.migration.Name, err)
			}
			if locks := readMessageIDMigrationLocks(t, ctx, database, migrationPID); len(locks) != 0 {
				t.Errorf("backend %d keeps locks after its commit: %+v", migrationPID, locks)
			}
		})
	}
}

func openSettlingWriter(t *testing.T, ctx context.Context, database *Store) pgx.Tx {
	t.Helper()
	if _, err := database.Pool.Exec(ctx, `insert into duty_holds (name, holder, expires_at)
		values ('dispatch-outbox', gen_random_uuid(), now() + interval '1 hour')`); err != nil {
		t.Fatalf("add the publisher hold: %v", err)
	}
	writer, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
	if _, err := writer.Exec(ctx, appendWriterEvent); err != nil {
		t.Fatalf("append the writer's event: %v", err)
	}
	return writer
}

func finishSettling(t *testing.T, ctx context.Context, writer pgx.Tx) {
	t.Helper()
	var holder string
	if err := writer.QueryRow(ctx, `select holder::text from duty_holds where name = 'dispatch-outbox' for share`).Scan(&holder); err != nil {
		t.Fatalf("lock the publisher hold's row after the event: %v", err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the writer: %v", err)
	}
}

func TestTheBuildHolderMigrationCommitsWhileAWriterHoldsEvents(t *testing.T) {
	t.Parallel()
	buildHolder, messageIDs := buildHolderMigration(t), messageIDValuesMigration(t)
	database := openMigratedTestStore(t, buildHolder.Version-1)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	writer := openSettlingWriter(t, ctx, database)
	if err := database.migrate(ctx, migrationsThrough(t, buildHolder.Version)); err != nil {
		t.Fatalf("apply %s while the writer holds events: %v", buildHolder.Name, err)
	}
	finishSettling(t, ctx, writer)
	if err := database.migrate(ctx, migrationsThrough(t, messageIDs.Version)); err != nil {
		t.Fatalf("apply %s after the writer: %v", messageIDs.Name, err)
	}
}

func TestTheMessageIDMigrationWaitsForAWriterThatThenLocksItsHold(t *testing.T) {
	t.Parallel()
	buildHolder, messageIDs := buildHolderMigration(t), messageIDValuesMigration(t)
	database := openMigratedTestStore(t, buildHolder.Version-1)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	writer := openSettlingWriter(t, ctx, database)
	writerPID := writer.Conn().PgConn().PID()

	both := migrationsThrough(t, messageIDs.Version)
	migrated := make(chan error, 1)
	migrationDone := make(chan struct{})
	go func() {
		defer close(migrationDone)
		migrated <- database.migrate(ctx, both)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the migration run to return during cleanup", migrationDone)
	}()

	waiting := testwait.UntilBeforeAnswer(t,
		"the companion's foreign key to wait for events behind the writer", "the migration run", migrated,
		func() ([]messageIDMigrationLock, bool) {
			var pid uint32
			err := database.Pool.QueryRow(ctx, `
				select pid from pg_locks
				where database = (select oid from pg_database where datname = current_database())
					and relation = 'public.events'::regclass and mode = 'ShareRowExclusiveLock' and not granted
					and $1 = any(pg_blocking_pids(pid))
			`, writerPID).Scan(&pid)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, false
			}
			if err != nil {
				t.Fatal(err)
			}
			return readMessageIDMigrationLocks(t, ctx, database, pid), true
		})
	for _, lock := range waiting {
		if lock.relation == "duty_holds" {
			t.Errorf("while it waits for events, the migration holds or waits for %s on duty_holds: %+v", lock.mode, waiting)
		}
	}
	if got := schemaVersion(t, database); got != buildHolder.Version {
		t.Errorf("while %s waits, the schema is at version %d, want %d committed", messageIDs.Name, got, buildHolder.Version)
	}

	finishSettling(t, ctx, writer)
	if err := testwait.Receive(t, "the migration run to finish once the writer commits", migrated); err != nil {
		t.Fatalf("apply both migrations beside the writer: %v", err)
	}
	if got := schemaVersion(t, database); got != messageIDs.Version {
		t.Errorf("after the run, the schema is at version %d, want %d", got, messageIDs.Version)
	}
}
