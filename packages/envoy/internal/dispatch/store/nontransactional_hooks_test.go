//go:build testhooks

package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A runner frees the migration key before it returns, whatever its last step: a set whose last
// migration is transactional or a concurrent build, a concurrent build that gives up at its lock
// timeout on every attempt, and a migration that fails, transactional or a concurrent build. Each
// step frees the key with pg_advisory_unlock before it returns (withSessionKey, unlockSessionKey). A
// close alone frees it only once Postgres has ended the connection's backend, which pgx's Close
// does not wait for. Where a build frees the key by its close alone, the
// concurrent-build row finds the key still held at migrate's return in 13 of 300 runs in the pod
// (-count=300, no -race), so one green run does not show that the unlock is there.
//
// Each row reads pg_locks on a connection of its own, opened before migrate starts, the moment
// migrate returns, and fails naming each session that still holds the key, beside the sessions the
// row's concurrent builds ran on. The give-up row is the timed-out build of
// TestMigrateRecordsTheVersionAfterATimedOutConcurrentBuild with a writer that stays, so each
// attempt's connection ends on an error path. It also reads pg_locks each time the runner has armed
// its pause between two attempts, which the runner arms once the attempt's step has returned, and it
// runs on a fake clock, which the test moves past each pause, under shortLockTimeout and
// threeAttempts' budget, since no verdict reads how long an attempt waited. Its builds wait under
// shortLockTimeout too (IndexBuildTimeout), so each attempt times out behind the writer within this
// test, where pgmigrate.IndexBuildLockTimeout's five minutes would wait the writer out.
func TestMigrateFreesTheMigrationKeyBeforeItReturns(t *testing.T) {
	t.Parallel()
	const build = "-- pgmigrate:non-transactional\ncreate index concurrently if not exists things_kind on things (kind);"
	for _, row := range []struct {
		name string
		// last is the set's 0002, after thingsBase's 0001, which the database already records.
		last string
		// failBuild fails the concurrent build once its statement has returned
		// (afterNonTransactionalStatement), before its version is recorded.
		failBuild bool
		// giveUp holds a write open on things through every attempt, which the build must see out,
		// so each attempt gives up at its lock timeout.
		giveUp bool
		// wantErr is a text migrate's error must hold, empty where migrate must succeed.
		wantErr string
	}{
		{name: "a set ending in a transactional migration", last: "alter table things add column note text"},
		{name: "a set ending in a concurrent build", last: build},
		{name: "a concurrent build that gives up at its lock timeout", last: build, giveUp: true, wantErr: fmt.Sprintf("after %d attempts", threeAttemptCount)},
		{name: "a transactional migration that fails", last: "alter table things add column note text; select 1 / 0", wantErr: "division by zero"},
		{name: "a concurrent build that fails", last: build, failBuild: true, wantErr: "the build failed after its statement"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			store, _ := migratedToOne(t)
			set := fstest.MapFS{
				"migrations/0001_things.up.sql": thingsBase["migrations/0001_things.up.sql"],
				"migrations/0002_last.up.sql":   {Data: []byte(row.last)},
			}
			var buildsMu sync.Mutex
			var builds []uint32
			store.afterNonTransactionalStatement = func(_ context.Context, conn *pgx.Conn) error {
				buildsMu.Lock()
				builds = append(builds, conn.PgConn().PID())
				buildsMu.Unlock()
				if row.failBuild {
					return errors.New("the build failed after its statement")
				}
				return nil
			}
			watcher := connectForTest(t, ctx, store)
			keyFree := func(when string, key int64) {
				t.Helper()
				// One round trip, with no statement to prepare first, so the reading lands as soon
				// after migrate's return as the test can send it.
				rows, err := watcher.Query(ctx, "select pid "+migrationKeyRows+" and granted order by pid", pgx.QueryExecModeExec, key)
				if err != nil {
					t.Fatalf("read the sessions holding the migration key: %v", err)
				}
				holders, err := pgx.CollectRows(rows, pgx.RowTo[int32])
				if err != nil {
					t.Fatalf("read the sessions holding the migration key: %v", err)
				}
				if len(holders) > 0 {
					buildsMu.Lock()
					ran := slices.Clone(builds)
					buildsMu.Unlock()
					t.Errorf("%s, sessions %v still held the key %d (the row's concurrent builds ran on %v): the runner left the key held after the step that took it had returned", when, holders, key, ran)
				}
			}
			var fake *clocktest.Fake
			if row.giveUp {
				store.locking.RetryBudget = threeAttempts
				store.locking.IndexBuildTimeout = shortLockTimeout
				fake = underLocking(store, shortLockTimeout)
				holdWrite(t, store)
			}
			// A runner left in a pause by a failure of this row returns once the row ends.
			running, stop := context.WithCancel(ctx)
			t.Cleanup(stop)
			migrated := make(chan error, 1)
			go func() { migrated <- store.migrate(running, set) }()
			if row.giveUp {
				for attempt := 1; attempt < threeAttemptCount; attempt++ {
					awaitThePause(t, fake, attempt)
					keyFree(fmt.Sprintf("once attempt %d had given up and the runner had armed its pause", attempt), migrationLockKey)
					fake.Advance(retryPause(attempt))
				}
			}
			err := testwait.Receive(t, "migrate to return", migrated)
			keyFree(fmt.Sprintf("the moment migrate returned %v", err), migrationLockKey)
			switch {
			case row.wantErr == "" && err != nil:
				t.Errorf("migrate = %v, want nil", err)
			case row.wantErr != "" && (err == nil || !strings.Contains(err.Error(), row.wantErr)):
				t.Errorf("migrate = %v, want an error holding %q", err, row.wantErr)
			}
			var lockTimeout *pgmigrate.LockTimeoutError
			if row.giveUp && !errors.As(err, &lockTimeout) {
				t.Errorf("migrate = %v, want a *pgmigrate.LockTimeoutError from the build that gave up", err)
			}
		})
	}
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the ERROR the runner logs about the key.
func TestAnUnlockThatFailsAfterARecordedBuildKeepsTheVersion(t *testing.T) {
	ctx := t.Context()
	store, _ := migratedToOne(t)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	var built int32
	store.afterNonTransactionalStatement = func(ctx context.Context, conn *pgx.Conn) error {
		var freed bool
		return conn.QueryRow(ctx, "select pg_backend_pid(), pg_advisory_unlock($1)", migrationLockKey).Scan(&built, &freed)
	}
	set := fstest.MapFS{
		"migrations/0001_things.up.sql": thingsBase["migrations/0001_things.up.sql"],
		"migrations/0002_things_kind.up.sql": {Data: []byte(
			"-- pgmigrate:non-transactional\ncreate index concurrently if not exists things_kind on things (kind);")},
		"migrations/0003_note.up.sql": {Data: []byte("alter table things add column note text")},
	}
	if err := store.migrate(ctx, set); err != nil {
		t.Fatalf("migrate = %v, want the run to go on past the recorded build", err)
	}
	if keyErrors := migrationKeyErrorMessages(records.Records()); len(keyErrors) != 1 || !strings.Contains(keyErrors[0], "was not released") {
		t.Errorf("the records about the key at ERROR are %v; want the one saying the key was not released", keyErrors)
	}
	waitForGoneBackend(t, store, built, "the connection whose unlock answered false went back to the pool")
	if got := recordedVersions(t, store); !slices.Equal(got, []int{1, 2, 3}) {
		t.Errorf("versions %v are recorded, want 1, 2 and 3", got)
	}
}

// TestAFailedBuildWhoseUnlockDoesNotLandReturnsItsOwnErrorAndLogsTheKey checks where a key error goes
// when a concurrent build fails and the unlock after it does not land: as for every holder of a
// session key (withSessionKey), the runner logs at ERROR that the key was not released and ends the
// build's connection, and migrate returns the build's own error, with nothing about the key.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the ERROR the runner logs about the key.
func TestAFailedBuildWhoseUnlockDoesNotLandReturnsItsOwnErrorAndLogsTheKey(t *testing.T) {
	ctx := t.Context()
	store, _ := migratedToOne(t)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	var built int32
	store.afterNonTransactionalStatement = func(ctx context.Context, conn *pgx.Conn) error {
		var freed bool
		if err := conn.QueryRow(ctx, "select pg_backend_pid(), pg_advisory_unlock($1)", migrationLockKey).Scan(&built, &freed); err != nil {
			return err
		}
		return errors.New("the build failed after its statement")
	}
	set := fstest.MapFS{
		"migrations/0001_things.up.sql": thingsBase["migrations/0001_things.up.sql"],
		"migrations/0002_things_kind.up.sql": {Data: []byte(
			"-- pgmigrate:non-transactional\ncreate index concurrently if not exists things_kind on things (kind);")},
	}
	err := store.migrate(ctx, set)
	if err == nil || !strings.Contains(err.Error(), "the build failed after its statement") || strings.Contains(err.Error(), "was not freed") {
		t.Errorf("migrate = %v; want the build's own error, with nothing about the key", err)
	}
	if keyErrors := migrationKeyErrorMessages(records.Records()); len(keyErrors) != 1 || !strings.Contains(keyErrors[0], "was not released") {
		t.Errorf("the records about the key at ERROR are %v; want the one saying the key was not released", keyErrors)
	}
	waitForGoneBackend(t, store, built, "the connection whose unlock answered false went back to the pool")
	if got := recordedVersions(t, store); !slices.Equal(got, []int{1}) {
		t.Errorf("versions %v are recorded, want 1 alone", got)
	}
}
