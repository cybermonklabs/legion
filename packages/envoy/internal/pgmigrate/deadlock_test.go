package pgmigrate

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testwait"
)

// deadlockRig is the cycle a statement under the 5-minute bound meets with a REINDEX CONCURRENTLY
// of t's index t_v: a writer's open transaction holds the REINDEX at its wait for the table's
// writers, the statement starts and waits for the REINDEX's table lock, and the writer then commits,
// so the REINDEX builds the small index and, at its wait for older snapshots, waits for the
// statement's transaction. The statement's deadlock check, one deadlock_timeout (1 s) after it began
// to wait, finds the cycle before its lock watch's first reading (a 25th of IndexBuildTimeout, 2.4 s
// here), and Postgres ends the statement with SQLSTATE 40P01.
type deadlockRig struct {
	observer *pgx.Conn
	writer   pgx.Tx
	// reindex is the REINDEX's backend, and reindexEnded answers its error once it has ended.
	reindex      uint32
	reindexEnded <-chan error
}

// startDeadlockRig makes t with t_v and t_drop on a database of url's, opens the writer's
// transaction and starts the REINDEX on a session named application, which takes the maintenance
// key where key is true, and returns once the REINDEX waits for the writer.
func startDeadlockRig(t *testing.T, ctx context.Context, url, application string, key bool) deadlockRig {
	t.Helper()
	observer := connect(t, ctx, url)
	if _, err := observer.Exec(ctx, `create table t (id int, v int);
		insert into t select i, i from generate_series(1, 1000) i;
		create index t_v on t (v); create index t_drop on t (id)`); err != nil {
		t.Fatal(err)
	}
	writer, err := connect(t, ctx, url).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
	if _, err := writer.Exec(ctx, `insert into t values (0, 0)`); err != nil {
		t.Fatal(err)
	}
	config, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	config.RuntimeParams["application_name"] = application
	maintenance, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	if key {
		if _, err := maintenance.Exec(ctx, `select pg_advisory_lock($1, 0)`, testMaintenanceKey); err != nil {
			t.Fatalf("take the maintenance key: %v", err)
		}
	}
	rig := deadlockRig{observer: observer, writer: writer}
	if err := maintenance.QueryRow(ctx, `select pg_backend_pid()`).Scan(&rig.reindex); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err := maintenance.Exec(ctx, `reindex index concurrently t_v`)
		ended <- err
	}()
	// The session stays open after the REINDEX, with its key and name, as a maintenance backend's does
	// until its server hangs up; a pgx.Conn serves one goroutine, so the close waits for the REINDEX.
	t.Cleanup(func() {
		_, _ = observer.Exec(context.Background(), `select pg_cancel_backend($1)`, rig.reindex)
		testwait.Receive(t, "the REINDEX to end, before its session closes", done)
		maintenance.Close(context.Background())
	})
	rig.reindexEnded = ended
	rig.atPhase(t, ctx, "waiting for writers before build")
	return rig
}

// atPhase waits for the REINDEX to report phase in pg_stat_progress_create_index.
func (r deadlockRig) atPhase(t *testing.T, ctx context.Context, phase string) {
	t.Helper()
	testwait.Until(t, "the REINDEX "+phase, func() (bool, bool) {
		var at bool
		if err := r.observer.QueryRow(ctx, `select exists(select 1 from pg_stat_progress_create_index
			where pid = $1 and phase = $2)`, r.reindex, phase).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at, at
	})
}

// release waits for a backend other than the REINDEX's to wait for a lock on t, the statement, and
// commits the writer.
func (r deadlockRig) release(t *testing.T, ctx context.Context) {
	t.Helper()
	testwait.Until(t, "the statement to wait for t's lock", func() (bool, bool) {
		var waiting bool
		if err := r.observer.QueryRow(ctx, `select exists(select 1 from pg_locks
			where relation = 't'::regclass and not granted and pid <> $1)`, r.reindex).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	if err := r.writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// runAttempts runs retry over attempt on a goroutine of its own, releases the rig, and answers each
// attempt's error in order with retry's error.
func runAttempts(t *testing.T, ctx context.Context, rig deadlockRig, retry func(func(context.Context) error) error, attempt func(context.Context) error) ([]error, error) {
	t.Helper()
	attempts := make(chan error, 64)
	done := make(chan error, 1)
	go func() {
		done <- retry(func(ctx context.Context) error {
			err := attempt(ctx)
			attempts <- err
			return err
		})
	}()
	rig.release(t, ctx)
	err := testwait.Receive(t, "the statement and its retries to end", done)
	close(attempts)
	var each []error
	for e := range attempts {
		each = append(each, e)
	}
	return each, err
}

// requireRetriedAfterMaintenanceDeadlock requires the first attempt to have ended in a deadlock
// with the REINDEX's backend, named testMaintenanceApplication, Postgres's 40P01 inside, and the
// statement to have finished on a later attempt.
func requireRetriedAfterMaintenanceDeadlock(t *testing.T, rig deadlockRig, err error, each []error) {
	t.Helper()
	if len(each) == 0 {
		t.Fatal("no attempt ran")
	}
	var deadlock *DeadlockWithMaintenanceError
	if !errors.As(each[0], &deadlock) {
		t.Fatalf("the first attempt answered %v, want a deadlock with the maintenance backend %d", each[0], rig.reindex)
	}
	var pgErr *pgconn.PgError
	if deadlock.PID != rig.reindex || deadlock.Application != testMaintenanceApplication || !errors.As(each[0], &pgErr) || pgErr.Code != deadlockDetected {
		t.Fatalf("the first attempt's deadlock is %+v, want backend %d named %q with SQLSTATE %s inside", deadlock, rig.reindex, testMaintenanceApplication, deadlockDetected)
	}
	if err != nil || len(each) < 2 {
		t.Fatalf("the statement answered %v after %d attempts, want it done after a retry", err, len(each))
	}
}

// buildLocking is the Locking of a statement under the 5-minute bound's watch, here a 60 s bound
// whose watch reads every 2.4 s, still well past deadlock_timeout, with the GiveWay a server gives.
func buildLocking(gave *gaveWays) Locking {
	return Locking{IndexBuildTimeout: 60 * time.Second, GiveWay: gave.giveWay()}
}

// TestARetiredIndexDropTriesAgainAfterADeadlockWithAMaintenanceRebuild: the drop of a retired index
// that starts while a maintenance REINDEX waits for the table's writers ends in a deadlock with it
// (deadlockRig); the runner tries the drop again, which waits for the REINDEX alone, and the drop
// finishes.
func TestARetiredIndexDropTriesAgainAfterADeadlockWithAMaintenanceRebuild(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	rig := startDeadlockRig(t, ctx, url, testMaintenanceApplication, true)
	runner := connect(t, ctx, url)
	var gave gaveWays
	locking := buildLocking(&gave)
	drop := IndexDrop{Name: "retire t_drop", Schema: "public", Index: "t_drop"}
	each, err := runAttempts(t, ctx, rig, func(attempt func(context.Context) error) error {
		return locking.RetryLockTimeouts(ctx, drop.Name, attempt)
	}, func(ctx context.Context) error { return locking.ExecIndexDrop(ctx, runner, drop, nil) })
	requireRetriedAfterMaintenanceDeadlock(t, rig, err, each)
	if got := indexState(t, ctx, runner, "t_drop"); got.OID != 0 {
		t.Fatalf("t_drop is %+v after the drop, want it gone", got)
	}
}

// TestAServerIndexBuildTriesAgainAfterADeadlockWithAMaintenanceRebuild: one of the server's own
// concurrent index builds, which it makes once and does not retry after a lock timeout, started
// during the REINDEX's build phase, ends in a deadlock with it; RetryMaintenanceDeadlocks tries it
// again and the index is built valid.
func TestAServerIndexBuildTriesAgainAfterADeadlockWithAMaintenanceRebuild(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	rig := startDeadlockRig(t, ctx, url, testMaintenanceApplication, true)
	runner := connect(t, ctx, url)
	var gave gaveWays
	locking := buildLocking(&gave)
	build := IndexBuild{Name: "build t_built", Schema: "public", Table: "t", Index: "t_built", Definition: "(id)"}
	each, err := runAttempts(t, ctx, rig, func(attempt func(context.Context) error) error {
		return locking.RetryMaintenanceDeadlocks(ctx, build.Name, attempt)
	}, func(ctx context.Context) error {
		return locking.ExecIndexBuildOutlivingCancel(ctx, runner, build, nil, nil)
	})
	requireRetriedAfterMaintenanceDeadlock(t, rig, err, each)
	if got := indexState(t, ctx, runner, "t_built"); !got.Valid {
		t.Fatalf("t_built is %+v after the build, want it valid", got)
	}
}

// TestAMarkedMigrationTriesAgainAfterADeadlockWithAMaintenanceRebuild: a marked migration's
// concurrent build, under the 5-minute bound, ends in a deadlock with the REINDEX; the runner tries
// it again and the index is built valid.
func TestAMarkedMigrationTriesAgainAfterADeadlockWithAMaintenanceRebuild(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	rig := startDeadlockRig(t, ctx, url, testMaintenanceApplication, true)
	runner := connect(t, ctx, url)
	var gave gaveWays
	locking := buildLocking(&gave)
	migration := Migration{Version: 2, Name: "0002_t_new.up.sql", SQL: "create index concurrently if not exists t_new on t (id)", NonTransactional: true}
	each, err := runAttempts(t, ctx, rig, func(attempt func(context.Context) error) error {
		return locking.RetryLockTimeouts(ctx, migration.Name, attempt)
	}, func(ctx context.Context) error { return locking.ExecNonTransactional(ctx, runner, migration, nil) })
	requireRetriedAfterMaintenanceDeadlock(t, rig, err, each)
	if got := indexState(t, ctx, runner, "t_new"); !got.Valid {
		t.Fatalf("t_new is %+v after the migration, want it valid", got)
	}
}

// TestADeadlockWithAnotherProgramIsNotTriedAgain is the control of the three above: the same cycle
// with a REINDEX of a session that neither holds the maintenance key nor carries the name, another
// program's. The drop's first attempt ends with Postgres's 40P01, which is no deadlock with a
// maintenance backend, and the runner gives it back without a second attempt.
func TestADeadlockWithAnotherProgramIsNotTriedAgain(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	rig := startDeadlockRig(t, ctx, url, "another-program", false)
	runner := connect(t, ctx, url)
	var gave gaveWays
	locking := buildLocking(&gave)
	drop := IndexDrop{Name: "retire t_drop", Schema: "public", Index: "t_drop"}
	each, err := runAttempts(t, ctx, rig, func(attempt func(context.Context) error) error {
		return locking.RetryLockTimeouts(ctx, drop.Name, attempt)
	}, func(ctx context.Context) error { return locking.ExecIndexDrop(ctx, runner, drop, nil) })
	var pgErr *pgconn.PgError
	if len(each) != 1 || !errors.As(err, &pgErr) || pgErr.Code != deadlockDetected {
		t.Fatalf("the drop answered %v after %d attempts, want SQLSTATE %s after one", err, len(each), deadlockDetected)
	}
	var deadlock *DeadlockWithMaintenanceError
	if errors.As(err, &deadlock) {
		t.Fatalf("the drop answered %v, a deadlock with a maintenance backend, want Postgres's own error alone", err)
	}
	if got := gave.all(); len(got) != 0 {
		t.Fatalf("Gave was told of %+v, want no backend", got)
	}
}

// TestADeadlocksDetailNamesEachProcessOnce: every process a 40P01's DETAIL names, once each, in
// the order it names them.
func TestADeadlocksDetailNamesEachProcessOnce(t *testing.T) {
	t.Parallel()
	detail := "Process 755 waits for ShareUpdateExclusiveLock on relation 100288 of database 93547; blocked by process 800.\n" +
		"Process 800 waits for ShareLock on virtual transaction 387/20; blocked by process 755."
	if got := deadlockPIDs(detail); !slices.Equal(got, []uint32{755, 800}) {
		t.Fatalf("deadlockPIDs = %v, want [755 800]", got)
	}
	if got := deadlockPIDs(""); len(got) != 0 {
		t.Fatalf("deadlockPIDs of no detail = %v, want none", got)
	}
}
