package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func seedOwnerLockGateContractBuild(t *testing.T, database *Store) {
	t.Helper()
	execFixture(t, testwait.Context(t), database, "seed the preceding release's build", `
		insert into dashboard_builds (build, entry, owner_lock_protocol, first_started_at, last_started_at, last_live_at)
		values ('contract-live-build', '/assets/index-contract-live.js', 1, now(), now(), now() - interval '2 hours')`)
}

func readRetiredBuildForOwnerLockGateContract(ctx context.Context, tx pgx.Tx) error {
	var entry string
	var retired bool
	err := tx.QueryRow(ctx, `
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
		where b.build = $1`, "contract-live-build", "/assets/index-page.js", 3600.0).Scan(&entry, &retired)
	if err != nil {
		return err
	}
	if entry != "/assets/index-contract-live.js" || retired {
		return fmt.Errorf("retiredBuild answered entry=%q retired=%t", entry, retired)
	}
	return nil
}

func TestTheOwnerLockGateContractAppliesBesideThePreviousReleasesOpenWrite(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, ownerLockGateContractPredecessor(t))
	seedOwnerLockGateContractBuild(t, database)
	execFixture(t, ctx, database, "seed a process for deletion", `insert into server_processes
		(instance, commit, dashboard_build, owner_lock_protocol, schema_version)
		values ('1f07aa12-b45d-4f54-89fa-b9eb1e6643ab', 'contract-live-build', 'contract-live-build', 1, 25)`)
	writer, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(context.Background())
	if err := callStagedOwnerLock(ctx, writer); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Exec(ctx, `delete from server_processes where instance = '1f07aa12-b45d-4f54-89fa-b9eb1e6643ab'`); err != nil {
		t.Fatal(err)
	}
	var changed bool
	if err := writer.QueryRow(ctx, `select last_live_at > now() - interval '1 minute'
		from dashboard_builds where build = 'contract-live-build'`).Scan(&changed); err != nil || !changed {
		t.Fatalf("the real server_processes_last_live trigger changed the build = %t: %v", changed, err)
	}
	if _, err := writer.Exec(ctx, `lock table public.server_processes, public.dashboard_builds in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	fake := underLocking(database, shortLockTimeout)
	database.locking.RetryBudget = shortLockTimeout
	finished := startOwnerLockGateContract(t, ctx, database)
	testwait.Until(t, "the contraction to finish while the previous release's write remains open", func() ([]time.Time, bool) {
		select {
		case err := <-finished:
			if err != nil {
				t.Fatalf("contract beside the open preceding-release write: %v", err)
			}
			return nil, true
		default:
		}
		armed := fake.Armed()
		if slices.ContainsFunc(armed, fake.Now().Add(time.Second).Equal) {
			fake.Advance(pgmigrate.IndexBuildLockTimeout)
			t.Fatalf("the contract counted a transaction begun after retirement committed: %v", testwait.Receive(t, "the incorrectly blocked contract", finished))
		}
		return armed, false
	})
	if err := ownerLockGateContractCatalogError(ctx, database); err != nil {
		t.Fatal(err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestTheOwnerLockGateContractOverlapsThePreviousReleasesFleetOperations(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, ownerLockGateContractPredecessor(t))
	seedOwnerLockGateContractBuild(t, database)
	execFixture(t, ctx, database, "seed the live process", `insert into server_processes
		(instance, commit, dashboard_build, owner_lock_protocol, schema_version, heartbeat_at)
		values ('1f07aa12-b45d-4f54-89fa-b9eb1e6643ab', 'contract-live-build', 'contract-live-build', 1, 25, now() - interval '1 second')`)
	marker, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer marker.Rollback(context.Background())
	if _, err := marker.Exec(ctx, `lock table public.owner_lock_legacy_mark in access share mode`); err != nil {
		t.Fatal(err)
	}
	var migrationConn *pgx.Conn
	var checked, attestationLeaked bool
	var attestationErr error
	runner := &Store{locking: database.locking}
	runner.Pool = tracedProcessPool(t, database, 1, statementEnd(func(sql string) {
		if unlock, _ := advisorystore.LockMigration().Unlock().SQL(); sql == unlock {
			var leaked bool
			err := migrationConn.QueryRow(ctx, `select current_setting('dispatch.owner_lock_gate_drained', true) is not distinct from 'on'`, pgx.QueryExecModeExec).Scan(&leaked)
			attestationLeaked = attestationLeaked || leaked
			if attestationErr == nil {
				attestationErr = err
			}
			checked = true
		}
	}))
	pooled, err := runner.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	migrationConn = pooled.Conn()
	pid := migrationConn.PgConn().PID()
	pooled.Release()
	runner.locking.Timeout = 30 * time.Second
	finished := startOwnerLockGateContract(t, ctx, runner)
	if err, early := awaitBlockedBy(t, database, marker.Conn().PgConn().PID(), pid, finished); early {
		t.Fatalf("the actual DROP did not overlap the operations: %v", err)
	}
	var dropping, fleetLock bool
	if err := database.Pool.QueryRow(ctx, `select
		exists (select from pg_locks where pid = $1 and relation = 'public.owner_lock_legacy_mark'::regclass and mode = 'AccessExclusiveLock' and not granted),
		exists (select from pg_locks where pid = $1 and relation in ('public.server_processes'::regclass, 'public.dashboard_builds'::regclass))`, int32(pid)).Scan(&dropping, &fleetLock); err != nil {
		t.Fatal(err)
	}
	if !dropping || fleetLock {
		t.Fatalf("runner %d: DROP waiting = %t, fleet relation lock = %t", pid, dropping, fleetLock)
	}
	operation, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer operation.Rollback(context.Background())
	if err := readRetiredBuildForOwnerLockGateContract(ctx, operation); err != nil {
		t.Fatalf("preceding-release retiredBuild read: %v", err)
	}
	if _, err := operation.Exec(ctx, `select pg_advisory_xact_lock($1)`, processRegistryLock); err != nil {
		t.Fatal(err)
	}
	var before, after time.Time
	if err := operation.QueryRow(ctx, `select heartbeat_at from server_processes where instance = '1f07aa12-b45d-4f54-89fa-b9eb1e6643ab'`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := operation.QueryRow(ctx, `update server_processes set heartbeat_at = now()
		where instance = '1f07aa12-b45d-4f54-89fa-b9eb1e6643ab' returning heartbeat_at`).Scan(&after); err != nil || !after.After(before) {
		t.Fatalf("preceding-release heartbeat advanced = %t: %v", after.After(before), err)
	}
	if _, err := operation.Exec(ctx, `delete from server_processes where instance = '1f07aa12-b45d-4f54-89fa-b9eb1e6643ab'`); err != nil {
		t.Fatalf("preceding-release deletion through the last-live trigger: %v", err)
	}
	var deleted, stamped bool
	if err := operation.QueryRow(ctx, `select not exists (select from server_processes), last_live_at = now()
		from dashboard_builds where build = 'contract-live-build'`).Scan(&deleted, &stamped); err != nil || !deleted || !stamped {
		t.Fatalf("process deleted = %t, real last-live trigger stamped the build = %t: %v", deleted, stamped, err)
	}
	if err := operation.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := marker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the overlapping contraction", finished); err != nil {
		t.Fatal(err)
	}
	if err := ownerLockGateContractCatalogError(ctx, database); err != nil {
		t.Fatal(err)
	}
	if !checked || attestationErr != nil || attestationLeaked {
		t.Fatalf("attestation after commit, before the session reset: checked = %t, still on = %t, error = %v", checked, attestationLeaked, attestationErr)
	}
}

func TestTheOwnerLockGateDrainKeepsOnlyItsCapturedTransactions(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, ownerLockGateContractPredecessor(t))
	other := openMigratedTestStore(t, ownerLockGateContractPredecessor(t))
	execFixture(t, ctx, database, "keep both same-backend transactions inside the time bound", `update schema_migrations
		set applied_at = case when version = 20261221082654 then now() - interval '1 day'
			when version = 135 then now() + interval '1 day' else now() - interval '2 days' end`)
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	held, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback(context.Background())
	const readVXID = `select virtualxid from pg_locks where pid = pg_backend_pid() and locktype = 'virtualxid' and granted and mode = 'ExclusiveLock'`
	var first string
	if err := held.QueryRow(ctx, readVXID).Scan(&first); err != nil {
		t.Fatal(err)
	}
	elsewhere, err := other.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer elsewhere.Rollback(context.Background())
	if _, err := elsewhere.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	fake := underLocking(database, pgmigrate.LockTimeout)
	finished := startOwnerLockGateContract(t, ctx, database)
	awaitOwnerLockGateContractPoll(t, fake, finished)
	fake.Advance(pgmigrate.LockTimeout + time.Second)
	awaitOwnerLockGateContractPoll(t, fake, finished)
	if err := held.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	next, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer next.Rollback(context.Background())
	var second string
	if err := next.QueryRow(ctx, readVXID).Scan(&second); err != nil || second == first {
		t.Fatalf("new virtual transaction = %q, earlier = %q: %v", second, first, err)
	}
	fake.Advance(time.Second)
	if err := testwait.Receive(t, "contraction beside a new same-backend transaction and another database's transaction", finished); err != nil {
		t.Fatal(err)
	}
	if err := ownerLockGateContractCatalogError(ctx, database); err != nil {
		t.Fatal(err)
	}
}

func TestTheOwnerLockGateDrainCountsHiddenAndUntrackedTransactions(t *testing.T) {
	t.Parallel()
	for _, untracked := range []bool{false, true} {
		t.Run(fmt.Sprintf("track_activities_off=%t", untracked), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openMigratedTestStore(t, ownerLockGateContractPredecessor(t))
			config := database.Pool.Config().ConnConfig.Copy()
			if untracked {
				var settable bool
				if err := database.Pool.QueryRow(ctx, `select has_parameter_privilege('track_activities', 'SET')`).Scan(&settable); err != nil {
					t.Fatal(err)
				}
				if !settable {
					testdb.SkipOutsideCI(t, "the test login may not set track_activities, which takes a superuser or a grant")
				}
				config.RuntimeParams["track_activities"] = "off"
			}
			conn, err := pgx.ConnectConfig(ctx, config)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(context.Background())
			holder, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			if _, err := holder.Exec(ctx, `select 1`); err != nil {
				t.Fatal(err)
			}
			observer, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer observer.Rollback(context.Background())
			if !untracked {
				role := readerProbeRole(t, observer)
				readerSQL(t, observer, "grant select on schema_migrations to "+role)
				readerSQL(t, observer, "set local role "+role)
			}
			var hidden bool
			if err := observer.QueryRow(ctx, `select xact_start is null from pg_stat_activity where pid = $1`, int32(conn.PgConn().PID())).Scan(&hidden); err != nil || !hidden {
				t.Fatalf("holder's transaction start hidden = %t: %v", hidden, err)
			}
			fake := underLocking(database, 30*time.Second)
			finished := make(chan error, 1)
			go func() { finished <- database.awaitOwnerLockGateDrain(ctx, observer) }()
			awaitOwnerLockGateContractPoll(t, fake, finished)
			fake.Advance(pgmigrate.IndexBuildLockTimeout)
			err = testwait.Receive(t, "the hidden transaction to prevent contraction", finished)
			if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), fmt.Sprintf("(%d, ", conn.PgConn().PID())) {
				t.Fatalf("the drain beside a transaction whose start is hidden answered %v, want its bound's end naming backend %d", err, conn.PgConn().PID())
			}
		})
	}
}

type failingOwnerLockGateObservation struct {
	pgx.Tx
	started chan<- struct{}
	stall   bool
}

func (tx failingOwnerLockGateObservation) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if sql != ownerLockGateCallersQuery {
		return tx.Tx.Query(ctx, sql, args...)
	}
	close(tx.started)
	if tx.stall {
		return tx.Tx.Query(ctx, `select pg_sleep(3600)`)
	}
	return tx.Tx.Query(ctx, `select * from public.owner_lock_gate_observation_failure`)
}

func TestTheOwnerLockGateDrainRefusesFailedObservations(t *testing.T) {
	t.Parallel()
	for mode, want := range map[string]error{"cancellation": context.Canceled, "whole observation deadline": context.DeadlineExceeded, "observation failure": nil} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			database := openMigratedTestStore(t, ownerLockGateContractPredecessor(t))
			before := ownerLockGateContractSnapshot(t, database)
			fake := underLocking(database, 30*time.Second)
			started, backend := make(chan struct{}), make(chan uint32, 1)
			finished := make(chan error, 1)
			go func() {
				finished <- database.inMigrationLockTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
					backend <- tx.Conn().PgConn().PID()
					return database.awaitOwnerLockGateDrain(ctx, failingOwnerLockGateObservation{tx, started, mode != "observation failure"})
				})
			}()
			testwait.Receive(t, "the observation statement to start", started)
			pid := testwait.Receive(t, "the observation backend", backend)
			if mode != "observation failure" {
				testwait.Until(t, "the observation's own backend to sleep", func() (bool, bool) {
					var sleeping bool
					if err := database.Pool.QueryRow(testwait.Context(t), `select exists (select from pg_stat_activity
						where pid = $1 and state = 'active' and query = 'select pg_sleep(3600)')`, int32(pid)).Scan(&sleeping); err != nil {
						t.Fatal(err)
					}
					return sleeping, sleeping
				})
			}
			switch mode {
			case "cancellation":
				cancel()
			case "whole observation deadline":
				fake.Advance(pgmigrate.IndexBuildLockTimeout)
			}
			err := testwait.Receive(t, "the observation to refuse", finished)
			if want != nil && !errors.Is(err, want) || want == nil && !ReadSQLState(err).Is(pgerrcode.UndefinedTable) {
				t.Fatalf("a failed observation answered %v, want the cause of its end", err)
			}
			if after := ownerLockGateContractSnapshot(t, database); after != before {
				t.Fatal("failed observation changed helpers, data, refusal objects or versions")
			}
		})
	}
}

// statementEnd is a pgx tracer that calls itself with the text of each statement as it ends.
type statementEnd func(sql string)

type statementEndText struct{}

func (s statementEnd) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, statementEndText{}, data.SQL)
}

func (s statementEnd) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if sql, ok := ctx.Value(statementEndText{}).(string); ok {
		s(sql)
	}
}
