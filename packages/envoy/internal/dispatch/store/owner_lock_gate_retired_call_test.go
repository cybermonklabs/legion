package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The last release's owner_lock body reads server_processes and owner_lock_legacy_mark through
// owner_lock_fleet_read. Hold the mark table ACCESS EXCLUSIVE and start that real body before
// the migration; its ACCESS SHARE request on the mark proves it is paused mid-body. The
// migration's SHARE ROW EXCLUSIVE fleet locks permit its server_processes read, and the
// migration never touches the mark, so it can commit while the old body remains paused.
// Release the mark only after that commit: the old body must still return its row without an
// error, using the retained helper objects.
func TestALastReleaseOwnerLockCallThatWaitsBehindTheGateRetirementAnswersOnceItCommits(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, ownerLockGateRetiredVersion-1)
	underLocking(database, 30*time.Second)

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(ctx, `lock table owner_lock_legacy_mark in access exclusive mode`); err != nil {
		t.Fatalf("hold owner_lock_legacy_mark: %v", err)
	}

	// The read phase's blocking statement as the last release ships it in store/ownerlock.go
	// (TestTheLastReleasesOwnerLockStatementsRunOnTheNewSchema), with that release's windows.
	const exclusive = `select locked_key, legacy_fleet from public.owner_lock('exclusive', $1, $2::text[], $3, $4) as owner_lock`
	type answer struct {
		legacy []bool
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			answered <- answer{err: err}
			return
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		rows, err := tx.Query(ctx, exclusive, OwnerLockNamespace, []string{"issue:TEST-1"}, 600.0, 3600.0)
		if err != nil {
			answered <- answer{err: err}
			return
		}
		legacy, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (bool, error) {
			var key *string
			var legacy bool
			err := row.Scan(&key, &legacy)
			return legacy, err
		})
		answered <- answer{legacy: legacy, err: err}
	}()
	waitForQueuedLock(t, database, "owner_lock_legacy_mark", "AccessShareLock")
	through := migrationsThrough(t, ownerLockGateRetiredVersion)
	migrated := make(chan error, 1)
	go func() { migrated <- database.migrate(ctx, through) }()

	if err := testwait.Receive(t, "the gate retirement to commit", migrated); err != nil {
		t.Fatalf("retire the gate: %v", err)
	}
	if got := schemaVersion(t, database); got != ownerLockGateRetiredVersion {
		t.Fatalf("schema version = %d, want %d", got, ownerLockGateRetiredVersion)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("end the holder of owner_lock_legacy_mark: %v", err)
	}
	got := testwait.Receive(t, "the last release's owner lock call to answer", answered)
	if got.err != nil {
		t.Fatalf("the last release's owner_lock call, which waited behind the gate retirement, failed once the migration committed: %v", got.err)
	}
	if len(got.legacy) != 1 || got.legacy[0] {
		t.Errorf("the last release's owner_lock call answered legacy_fleet %v, want one row reading false", got.legacy)
	}
}

// PostgreSQL analyzes a SELECT's FROM before its target list (transformSelectStmt).
// addRangeTableEntry takes ACCESS SHARE as each relation is opened and keeps that lock until
// transaction end. Thus retiredBuild's outer dashboard_builds lock precedes its target-list
// subquery's server_processes lock. Both precede execution, but acquisition is not atomic.
//
// Stage the first read lock explicitly to model suspension between parser acquisitions, then
// run the migration while that lock is held. Its SHARE ROW EXCLUSIVE is compatible, so it may
// commit before the read resumes. The ACCESS EXCLUSIVE server_processes-then-dashboard_builds
// control instead waits for dashboard_builds while holding server_processes, and the resumed
// unchanged SELECT closes the cycle. This stages acquisition, not executing-SELECT suspension.
func TestTheGateRetirementAndARetiredBuildReadBothFinish(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, ownerLockGateRetiredVersion-1)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	underLocking(database, 30*time.Second)
	if _, err := database.Pool.Exec(ctx, `
		insert into dashboard_builds (build, entry, owner_lock_protocol)
		values ('live-build', '/assets/index-live.js', $1)`, OwnerLockProtocol); err != nil {
		t.Fatalf("seed the retired-build read: %v", err)
	}
	reader, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The test rolls the reader back until it hands the transaction to the read's goroutine, which
	// alone uses it and rolls it back from then on.
	readerHandedOff := false
	defer func() {
		if !readerHandedOff {
			_ = reader.Rollback(context.Background())
		}
	}()
	if _, err := reader.Exec(ctx, `
		set local deadlock_timeout = '100ms';
		set local lock_timeout = '20s';
		set local statement_timeout = '20s';
		lock table public.dashboard_builds in access share mode`); err != nil {
		t.Fatalf("stage the SELECT's first relation lock: %v", err)
	}

	through := migrationsThrough(t, ownerLockGateRetiredVersion)
	migrated := make(chan error, 1)
	go func() { migrated <- database.migrate(ctx, through) }()
	migrationDone, migrationErr := awaitGateRetirementOrLock(t, ctx, database, "dashboard_builds", migrated)

	// This is api/dashboard_builds.go's retiredBuild SELECT. Even a false retirement predicate
	// needs both relation locks during analysis, before the executor can short-circuit it.
	read := make(chan error, 1)
	readerPID := InnerConnForTest(reader).PgConn().PID()
	readerCtx, cancelReader := context.WithCancel(ctx)
	readFinished := make(chan struct{})
	readerHandedOff = true
	go func() {
		defer close(readFinished)
		var live string
		var retired bool
		err := reader.QueryRow(readerCtx, `
			select b.entry,
				b.entry <> '' and b.entry <> $2
				and b.first_started_at < now() - make_interval(secs => $3)
				and not exists (
					select 1 from dashboard_builds o
					where o.build <> b.build
					  and greatest(o.last_started_at, o.last_live_at) >= now() - make_interval(secs => $3))
				and not exists (
					select 1 from server_processes p
					where p.dashboard_build <> b.build and p.dashboard_build <> ''
					  and p.heartbeat_at >= now() - make_interval(secs => $3))
			from dashboard_builds b
			where b.build = $1`, "live-build", "/assets/index-page.js", 3600.0).Scan(&live, &retired)
		if err == nil && (live != "/assets/index-live.js" || retired) {
			t.Errorf("retiredBuild returned entry=%q, retired=%t, want /assets/index-live.js and false", live, retired)
		}
		// Release the staged lock so the migration can acquire both tables and commit.
		_ = reader.Rollback(context.Background())
		read <- err
	}()
	// A failure below cancels the read and waits for its goroutine, which rolls the reader back,
	// so the test's goroutine never touches the transaction while the read is in its query.
	defer func() {
		cancelReader()
		<-readFinished
	}()
	readErr := testwait.Receive(t, "the retired-build read's lock-acquisition result", read)
	if !migrationDone {
		migrationErr = testwait.Receive(t, "the migration's lock-acquisition result", migrated)
	}
	state := func(err error) string {
		if err == nil {
			return "00000"
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			return pgErr.Code
		}
		return "non-PostgreSQL error"
	}
	readState, migrationState := state(readErr), state(migrationErr)
	t.Logf("retiredBuild SELECT backend %d SQLSTATE=%s error=%v", readerPID, readState, readErr)
	t.Logf("gate retirement SQLSTATE=%s error=%v", migrationState, migrationErr)
	for _, result := range []struct {
		name, state string
		err         error
	}{
		{"retiredBuild SELECT", readState, readErr},
		{"gate retirement", migrationState, migrationErr},
	} {
		var pgErr *pgconn.PgError
		if errors.As(result.err, &pgErr) {
			t.Logf("%s detail=%s where=%s", result.name, pgErr.Detail, pgErr.Where)
		}
		if result.err != nil {
			t.Errorf("%s failed with SQLSTATE=%s: %v", result.name, result.state, result.err)
		}
	}
	if migrationErr == nil {
		if got := schemaVersion(t, database); got != ownerLockGateRetiredVersion {
			t.Errorf("schema version = %d, want %d", got, ownerLockGateRetiredVersion)
		}
	}
}

// A migration whose locks are compatible with a staged read can commit before that read
// continues; a failing control instead queues a conflicting table lock. Observe either outcome
// before releasing the staged participant, without requiring the positive migration to block.
func awaitGateRetirementOrLock(t *testing.T, ctx context.Context, database *Store, relation string, migrated <-chan error) (finished bool, migrationErr error) {
	t.Helper()
	testwait.Until(t, "the gate retirement to finish or queue on "+relation, func() (bool, bool) {
		select {
		case migrationErr = <-migrated:
			finished = true
			return true, true
		default:
		}
		if err := ctx.Err(); err != nil {
			t.Fatalf("the migration did not finish or reach its staged lock wait: %v", err)
		}
		var waiting bool
		if err := database.Pool.QueryRow(ctx, `
			select exists (
				select 1 from pg_locks where relation = $1::regclass
				  and mode in ('ShareRowExclusiveLock', 'AccessExclusiveLock') and not granted
				  and database = (select oid from pg_database where datname = current_database()))
		`, relation).Scan(&waiting); err != nil {
			t.Fatalf("read the migration's pending lock on %s: %v", relation, err)
		}
		return waiting, waiting
	})
	return finished, migrationErr
}
