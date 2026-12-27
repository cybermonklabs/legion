package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const ownerLockGateContractVersion = 20261226053908

const ownerLockGateStageKey int64 = 0x4741544544524149

const lastReleaseOwnerLockCall = `select locked_key, legacy_fleet from public.owner_lock('exclusive', $1, $2::text[], $3, $4) as owner_lock`

type stagedOwnerLockGateCall struct {
	holder     pgx.Tx
	caller     pgx.Tx
	pid        uint32
	virtualXID string
	answered   <-chan error
}

func stageOwnerLockGateCall(t *testing.T, database *Store) stagedOwnerLockGateCall {
	t.Helper()
	predecessor := ownerLockGateContractPredecessor(t)
	ctx := testwait.Context(t)
	var definition string
	if err := database.Pool.QueryRow(ctx, `select pg_get_functiondef('public.owner_lock(text,integer,text[],double precision,double precision)'::regprocedure)`).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	const lookup = "legacy_fleet := public.owner_lock_fleet(legacy_window_secs, mark_window_secs);"
	if strings.Count(definition, lookup) != 1 {
		t.Fatal("the shipped pre-retirement body does not hold exactly one fleet-helper lookup")
	}
	if err := database.MigrateThrough(ctx, predecessor); err != nil {
		t.Fatalf("apply every migration below the contract before the old body is suspended: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `delete from schema_migrations where version = $1`, ownerLockGateRetiredVersion); err != nil {
		t.Fatalf("leave the retirement unrecorded for its replay over the latched body: %v", err)
	}
	latched := strings.Replace(definition, lookup, fmt.Sprintf("perform pg_catalog.pg_advisory_xact_lock(%d);\n  %s", ownerLockGateStageKey, lookup), 1)
	if _, err := database.Pool.Exec(ctx, latched); err != nil {
		t.Fatalf("latch the real old body before its helper lookup: %v", err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock($1)`, ownerLockGateStageKey); err != nil {
		t.Fatalf("hold the latch the old body waits on: %v", err)
	}
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, `set statement_timeout = 0`); err != nil {
		t.Fatalf("let the staged body wait for the test's latch: %v", err)
	}
	caller, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	callCtx, cancel := context.WithCancel(ctx)
	answered := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		answered <- callStagedOwnerLock(callCtx, caller)
	}()
	t.Cleanup(func() {
		cancel()
		<-finished
		_ = caller.Rollback(context.Background())
	})
	if err, early := awaitBlockedBy(t, database, InnerConnForTest(holder).PgConn().PID(), conn.PgConn().PID(), answered); early {
		t.Fatalf("the real old body answered before it reached its helper-lookup latch: %v", err)
	}
	var virtualXID string
	if err := database.Pool.QueryRow(ctx, `select virtualxid from pg_locks
		where pid = $1 and locktype = 'virtualxid' and mode = 'ExclusiveLock' and granted`, int32(conn.PgConn().PID())).Scan(&virtualXID); err != nil {
		t.Fatalf("read the staged old body's virtual transaction id: %v", err)
	}
	return stagedOwnerLockGateCall{holder: holder, caller: caller, pid: conn.PgConn().PID(), virtualXID: virtualXID, answered: answered}
}

func callStagedOwnerLock(ctx context.Context, caller pgx.Tx) error {
	rows, err := caller.Query(ctx, lastReleaseOwnerLockCall, OwnerLockNamespace, []string{"issue:CONTRACT-1"}, 600.0, 3600.0)
	if err != nil {
		return err
	}
	answers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (bool, error) {
		var key *string
		var legacy bool
		if err := row.Scan(&key, &legacy); err != nil {
			return false, err
		}
		if key != nil {
			return legacy, fmt.Errorf("the old exclusive call answered locked_key %q, want null", *key)
		}
		return legacy, nil
	})
	if err != nil {
		return err
	}
	if len(answers) != 1 || answers[0] {
		return fmt.Errorf("the old body answered legacy_fleet %v, want one row reading false", answers)
	}
	return nil
}

func (call stagedOwnerLockGateCall) finish(t *testing.T) error {
	t.Helper()
	if err := call.holder.Rollback(testwait.Context(t)); err != nil {
		t.Fatalf("release the latch the staged old body waits on: %v", err)
	}
	err := testwait.Receive(t, "the staged real owner_lock body to resume", call.answered)
	if rollback := call.caller.Rollback(context.Background()); rollback != nil && !errors.Is(rollback, pgx.ErrTxClosed) {
		t.Fatalf("end the staged old body's transaction: %v", rollback)
	}
	return err
}

func ownerLockGateContractSnapshot(t *testing.T, database *Store) string {
	t.Helper()
	var snapshot string
	if err := database.Pool.QueryRow(testwait.Context(t), `select jsonb_build_object(
		'functions', (select jsonb_agg(jsonb_build_array(p.oid, pg_get_functiondef(p.oid)) order by p.oid)
			from pg_proc p where p.oid in (
				'public.owner_lock_fleet(double precision,double precision)'::regprocedure,
				'public.owner_lock_fleet_read(double precision,double precision)'::regprocedure,
				'public.owner_lock(text,integer,text[],double precision,double precision)'::regprocedure,
				'public.owner_lock_legacy_arrival()'::regprocedure,
				'public.owner_lock_legacy_registration()'::regprocedure)),
		'mark_oid', 'public.owner_lock_legacy_mark'::regclass::oid,
		'mark_rows', (select jsonb_agg(to_jsonb(m) order by m.singleton) from public.owner_lock_legacy_mark m),
		'triggers', (select jsonb_agg(jsonb_build_array(t.oid, pg_get_triggerdef(t.oid)) order by t.oid)
			from pg_trigger t where t.tgname in ('dashboard_builds_owner_lock_legacy_arrival', 'server_processes_owner_lock_legacy_arrival')),
		'versions', (select jsonb_agg(to_jsonb(v) order by v.version) from public.schema_migrations v))::text`).Scan(&snapshot); err != nil {
		t.Fatalf("read the contract's compatibility objects and recorded versions: %v", err)
	}
	return snapshot
}

func ownerLockGateContractCatalogError(ctx context.Context, database *Store) error {
	rows, err := database.Pool.Query(ctx, `select name from (values
		('public.owner_lock_fleet(double precision,double precision)', to_regprocedure('public.owner_lock_fleet(double precision,double precision)') is not null),
		('public.owner_lock_fleet_read(double precision,double precision)', to_regprocedure('public.owner_lock_fleet_read(double precision,double precision)') is not null),
		('public.owner_lock_legacy_mark', to_regclass('public.owner_lock_legacy_mark') is not null)
	) objects(name, present) where present order by name`)
	if err != nil {
		return err
	}
	retained, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	if len(retained) != 0 {
		return fmt.Errorf("the catalog still holds %s", strings.Join(retained, ", "))
	}
	return nil
}

func ownerLockGateContractPredecessor(t testing.TB) int {
	t.Helper()
	predecessor := 0
	for _, migration := range shippedMigrations(t) {
		if migration.Version < ownerLockGateContractVersion {
			predecessor = max(predecessor, migration.Version)
		}
	}
	return predecessor
}

func awaitOwnerLockGateContractPoll(t *testing.T, fake *clocktest.Fake) {
	t.Helper()
	fake.AwaitArmedAt(t, "the captured owner-lock cohort's next observation", fake.Now().Add(time.Second))
}

func startOwnerLockGateContract(t *testing.T, ctx context.Context, database *Store) <-chan error {
	t.Helper()
	finished := make(chan error, 1)
	go func() { finished <- database.MigrateThrough(ctx, ownerLockGateContractVersion) }()
	return finished
}

func TestTheOwnerLockGateContractRefusesUntilTheStagedOldBodyDrains(t *testing.T) {
	t.Parallel()
	for _, registry := range []string{"absent process row", "expired heartbeat"} {
		t.Run(registry, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openMigratedTestStore(t, ownerLockGateRetiredVersion-1)
			if registry == "expired heartbeat" {
				if _, err := database.Pool.Exec(ctx, `insert into server_processes (instance, commit, owner_lock_protocol, heartbeat_at)
					values (gen_random_uuid(), 'the-old-call-with-an-expired-heartbeat', 0, now() - interval '3 hours')`); err != nil {
					t.Fatalf("seed the expired registration of the old call's build: %v", err)
				}
			}
			if _, err := database.Pool.Exec(ctx, `insert into owner_lock_legacy_mark (singleton, seen_at) values (true, now() - interval '3 hours')
				on conflict (singleton) do update set seen_at = excluded.seen_at`); err != nil {
				t.Fatalf("seed the compatibility mark the old body reads: %v", err)
			}
			call := stageOwnerLockGateCall(t, database)
			if err := database.MigrateThrough(ctx, ownerLockGateContractPredecessor(t)); err != nil {
				t.Fatalf("commit the retirement while the real old body can resume: %v", err)
			}
			var xidless bool
			if err := database.Pool.QueryRow(ctx, `select a.backend_xid is null and not exists (
				select from pg_locks where pid = a.pid and locktype = 'transactionid' and mode = 'ExclusiveLock' and granted)
				from pg_stat_activity a where a.pid = $1`, call.pid).Scan(&xidless); err != nil {
				t.Fatalf("read whether the staged old body holds a permanent transaction id: %v", err)
			}
			if !xidless {
				t.Fatal("the staged read-only old body holds a permanent transaction id, so the drain's virtual-id cohort is not under test")
			}
			before := ownerLockGateContractSnapshot(t, database)
			fake := underLocking(database, 30*time.Second)
			finished := startOwnerLockGateContract(t, ctx, database)
			awaitOwnerLockGateContractPoll(t, fake)
			var preliminary bool
			if err := database.Pool.QueryRow(ctx, `select exists (select from pg_locks
				where pid in (select pid `+migrationKeyRows+` and granted)
				  and relation = 'public.owner_lock_legacy_mark'::regclass and mode = 'ShareUpdateExclusiveLock')`, migrationLockKey).Scan(&preliminary); err != nil {
				t.Fatalf("read the runner's preliminary lock on the mark: %v", err)
			}
			if preliminary {
				t.Fatal("the contract took its preliminary mark-table lock before the old execution drained")
			}
			if after := ownerLockGateContractSnapshot(t, database); after != before {
				t.Fatalf("the waiting contract changed the compatibility objects or recorded versions\nbefore=%s\nafter=%s", before, after)
			}
			fake.Advance(pgmigrate.IndexBuildLockTimeout)
			err := testwait.Receive(t, "the contract to refuse its undrained cohort", finished)
			if !errors.Is(err, ErrOwnerLockGateContractNotDrained) || !strings.Contains(err.Error(), fmt.Sprint(call.pid)) || !strings.Contains(err.Error(), call.virtualXID) {
				t.Fatalf("the contract answered %v, want the drain refusal naming (%d, %s)", err, call.pid, call.virtualXID)
			}
			if after := ownerLockGateContractSnapshot(t, database); after != before {
				t.Fatalf("the refusal changed helper OIDs, definitions, mark data, refusal objects or versions\nbefore=%s\nafter=%s", before, after)
			}
			if err := call.finish(t); err != nil {
				t.Fatalf("the retained compatibility objects did not serve the resumed real old body: %v", err)
			}
			database.locking.Clock = nil
			if err := database.MigrateThrough(ctx, ownerLockGateContractVersion); err != nil {
				t.Fatalf("retry the same migration entry after the old execution ended: %v", err)
			}
			if err := ownerLockGateContractCatalogError(ctx, database); err != nil {
				t.Fatalf("after the retry: %v", err)
			}
		})
	}
}

func TestTheOwnerLockGateContractAppliesFromEmpty(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openEmptyTestStore(t)
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate an empty database through the baseline, the retirement and the contract: %v", err)
	}
	if err := ownerLockGateContractCatalogError(ctx, database); err != nil {
		t.Fatalf("after migrating from empty: %v", err)
	}
	var retirement, contract, baseline bool
	if err := database.Pool.QueryRow(ctx, `select
		exists (select from schema_migrations where version = $1),
		exists (select from schema_migrations where version = $2),
		exists (select from schema_migrations where version = 20261222175100)`, ownerLockGateRetiredVersion, ownerLockGateContractVersion).Scan(&retirement, &contract, &baseline); err != nil {
		t.Fatalf("read the recorded baseline, retirement and contract versions: %v", err)
	}
	if !retirement || !contract || !baseline {
		t.Fatalf("recorded retirement = %t, contract = %t and baseline = %t, want all three", retirement, contract, baseline)
	}
}

func TestTheOwnerLockGateContractDropsOnlyItsThreeCompatibilityObjects(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, ownerLockGateContractVersion-1)
	preserved := func() string {
		t.Helper()
		var value string
		if err := database.Pool.QueryRow(ctx, `select jsonb_build_object(
			'functions', (select jsonb_agg(jsonb_build_array(p.oid, pg_get_functiondef(p.oid)) order by p.oid)
				from pg_proc p where p.oid in (
					'public.owner_lock(text,integer,text[],double precision,double precision)'::regprocedure,
					'public.owner_lock_legacy_arrival()'::regprocedure,
					'public.owner_lock_legacy_registration()'::regprocedure)),
			'triggers', (select jsonb_agg(jsonb_build_array(t.oid, pg_get_triggerdef(t.oid)) order by t.oid)
				from pg_trigger t where t.tgname in ('dashboard_builds_owner_lock_legacy_arrival', 'server_processes_owner_lock_legacy_arrival')))::text`).Scan(&value); err != nil {
			t.Fatalf("read the preserved caller and refusal objects: %v", err)
		}
		return value
	}
	before := preserved()
	if err := database.MigrateThrough(ctx, ownerLockGateContractVersion); err != nil {
		t.Fatalf("apply the contract: %v", err)
	}
	if err := ownerLockGateContractCatalogError(ctx, database); err != nil {
		t.Fatalf("after the contract: %v", err)
	}
	if after := preserved(); after != before {
		t.Fatalf("the contract changed the supported caller or the permanent refusals\nbefore=%s\nafter=%s", before, after)
	}
	var key *string
	var legacy bool
	if err := database.Pool.QueryRow(ctx, lastReleaseOwnerLockCall, OwnerLockNamespace, []string{"issue:CONTRACT-2"}, 600.0, 3600.0).Scan(&key, &legacy); err != nil {
		t.Fatalf("the supported owner_lock call after the contract: %v", err)
	}
	if key != nil || legacy {
		t.Fatalf("owner_lock answered locked_key %v and legacy_fleet %t, want null and false", key, legacy)
	}
	for _, statement := range []string{
		`insert into dashboard_builds (build, entry, owner_lock_protocol) values ('contract-protocol-zero', '/assets/zero.js', 0)`,
		`insert into server_processes (instance, commit, owner_lock_protocol) values (gen_random_uuid(), 'contract-protocol-zero', 0)`,
	} {
		_, err := database.Pool.Exec(ctx, statement)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" || !strings.Contains(pgErr.Message, "91be99d7ce57") {
			t.Fatalf("the permanent protocol-zero refusal after the contract answered %v, want SQLSTATE 23514 naming the rollback floor", err)
		}
	}
}

func TestTheOwnerLockGateContractDrainIgnoresHiddenActivityFields(t *testing.T) {
	t.Parallel()
	for _, disabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("track_activities_off=%t", disabled), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openMigratedTestStore(t, ownerLockGateContractVersion-1)
			dbName := database.Pool.Config().ConnConfig.Database
			role := "gate_observer_" + randomDatabaseSuffix(t)
			password := randomDatabaseSuffix(t)
			if _, err := database.Pool.Exec(ctx, "create role "+role+" login nosuperuser nocreaterole noinherit password '"+password+"'"); err != nil {
				t.Fatalf("create the restricted observer role: %v", err)
			}
			t.Cleanup(func() {
				testwait.Until(t, "the restricted observer role's sessions to end", func() (struct{}, bool) {
					var sessions int
					if err := database.Pool.QueryRow(context.Background(), "select count(*) from pg_stat_activity where usename = $1", role).Scan(&sessions); err != nil {
						t.Fatalf("count the restricted observer role's sessions: %v", err)
					}
					return struct{}{}, sessions == 0
				})
				dropRoleAfterTestDatabase(t, database, role)
			})
			if _, err := database.Pool.Exec(ctx, "grant connect on database "+dbName+" to "+role+"; grant usage on schema public to "+role+"; grant select on public.schema_migrations to "+role); err != nil {
				t.Fatalf("grant the observer what the drain reads: %v", err)
			}
			holderCfg := database.Pool.Config().ConnConfig.Copy()
			if disabled {
				if holderCfg.RuntimeParams == nil {
					holderCfg.RuntimeParams = map[string]string{}
				}
				holderCfg.RuntimeParams["track_activities"] = "off"
			}
			holderConn, err := pgx.ConnectConfig(ctx, holderCfg)
			if err != nil {
				t.Fatal(err)
			}
			defer holderConn.Close(context.Background())
			if disabled {
				var tracked string
				if err := holderConn.QueryRow(ctx, `show track_activities`).Scan(&tracked); err != nil {
					t.Fatalf("read holder track_activities: %v", err)
				}
				if tracked != "off" {
					t.Fatalf("holder track_activities = %q, want off", tracked)
				}
			}
			holder, err := holderConn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			var holderVXID string
			if err := holder.QueryRow(ctx, `select virtualxid from pg_locks where pid = pg_backend_pid() and locktype = 'virtualxid' and mode = 'ExclusiveLock' and granted`).Scan(&holderVXID); err != nil {
				t.Fatalf("take the hidden transaction's virtual id: %v", err)
			}
			if disabled {
				var blank bool
				if err := database.Pool.QueryRow(ctx, `select xact_start is null and state = 'disabled' from pg_stat_activity where pid = $1`, int32(holderConn.PgConn().PID())).Scan(&blank); err != nil {
					t.Fatalf("read the untracked holder's activity row: %v", err)
				}
				if !blank {
					t.Fatal("holder with track_activities=off still reports a transaction start or has a state other than disabled")
				}
			}
			observerCfg := database.Pool.Config().ConnConfig.Copy()
			observerCfg.User, observerCfg.Password = role, password
			observer, err := pgx.ConnectConfig(ctx, observerCfg)
			if err != nil {
				t.Fatal(err)
			}
			defer observer.Close(context.Background())
			var hidden, stats bool
			if err := observer.QueryRow(ctx, `select query = '<insufficient privilege>', pg_has_role(current_user, 'pg_read_all_stats', 'member')
				from pg_stat_activity where pid = $1`, int32(holderConn.PgConn().PID())).Scan(&hidden, &stats); err != nil {
				t.Fatalf("read the holder's activity as the restricted role: %v", err)
			}
			if !hidden || stats {
				t.Fatalf("the observer reads the holder's query hidden = %t and holds stats privileges = %t, want a hidden query and no privileges", hidden, stats)
			}
			tx, err := observer.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			fake := underLocking(database, 30*time.Second)
			finished := make(chan error, 1)
			go func() { finished <- database.requireOwnerLockGateContractDrain(ctx, tx) }()
			awaitOwnerLockGateContractPoll(t, fake)
			fake.Advance(pgmigrate.IndexBuildLockTimeout)
			err = testwait.Receive(t, "the restricted observer's drain to refuse", finished)
			if !errors.Is(err, ErrOwnerLockGateContractNotDrained) || !strings.Contains(err.Error(), fmt.Sprint(holderConn.PgConn().PID())) || !strings.Contains(err.Error(), holderVXID) {
				t.Fatalf("the restricted observer answered %v, want the drain refusal naming (%d, %s)", err, holderConn.PgConn().PID(), holderVXID)
			}
		})
	}
}

func TestTheOwnerLockGateContractDrainIgnoresOtherDatabaseTransactions(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, ownerLockGateContractVersion-1)
	other := openMigratedTestStore(t, ownerLockGateContractVersion-1)
	held, err := other.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback(context.Background())
	if _, err := held.Exec(ctx, `select 1`); err != nil {
		t.Fatalf("take the other database's virtual transaction id: %v", err)
	}
	if err := database.MigrateThrough(ctx, ownerLockGateContractVersion); err != nil {
		t.Fatalf("a transaction of another database held the contract: %v", err)
	}
	if err := ownerLockGateContractCatalogError(ctx, database); err != nil {
		t.Fatalf("beside another database's open transaction: %v", err)
	}
}

func TestTheOwnerLockGateContractWaitsPastAnOrdinaryLockTimeout(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, ownerLockGateContractVersion-1)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(ctx, `select 1`); err != nil {
		t.Fatalf("take the holder's virtual transaction id: %v", err)
	}
	fake := underLocking(database, pgmigrate.LockTimeout)
	finished := startOwnerLockGateContract(t, ctx, database)
	awaitOwnerLockGateContractPoll(t, fake)
	fake.Advance(pgmigrate.LockTimeout + time.Second)
	awaitOwnerLockGateContractPoll(t, fake)
	select {
	case err := <-finished:
		t.Fatalf("the drain ended at the ordinary lock bound: %v", err)
	default:
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("end the holder past the ordinary lock timeout: %v", err)
	}
	fake.Advance(time.Second)
	if err := testwait.Receive(t, "the contract after a transaction longer than the ordinary lock timeout ended", finished); err != nil {
		t.Fatalf("the contract after that transaction ended: %v", err)
	}
	if err := ownerLockGateContractCatalogError(ctx, database); err != nil {
		t.Fatalf("after waiting past the ordinary lock timeout: %v", err)
	}
}

func TestTheOwnerLockGateContractDrainKeepsItsCapturedTransactionIdentities(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, ownerLockGateContractVersion-1)
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	const readVirtualXID = `select virtualxid from pg_locks where pid = pg_backend_pid() and locktype = 'virtualxid' and mode = 'ExclusiveLock' and granted`
	held, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback(context.Background())
	var captured string
	if err := held.QueryRow(ctx, readVirtualXID).Scan(&captured); err != nil {
		t.Fatalf("read the captured transaction's virtual id: %v", err)
	}
	fake := underLocking(database, 30*time.Second)
	finished := startOwnerLockGateContract(t, ctx, database)
	awaitOwnerLockGateContractPoll(t, fake)
	if err := held.Commit(ctx); err != nil {
		t.Fatalf("end the captured transaction: %v", err)
	}
	next, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer next.Rollback(context.Background())
	var later string
	if err := next.QueryRow(ctx, readVirtualXID).Scan(&later); err != nil {
		t.Fatalf("read the new transaction's virtual id on the reused connection: %v", err)
	}
	if later == captured {
		t.Fatalf("backend %d kept virtual transaction %s across its two transactions, so the identities under test are not distinct", conn.PgConn().PID(), captured)
	}
	fake.Advance(time.Second)
	if err := testwait.Receive(t, "the contract while a new transaction runs on the captured backend", finished); err != nil {
		t.Fatalf("the cohort grew from %s to %s on backend %d: %v", captured, later, conn.PgConn().PID(), err)
	}
	if err := ownerLockGateContractCatalogError(ctx, database); err != nil {
		t.Fatalf("beside a new transaction on a reused connection: %v", err)
	}
}

type failingOwnerLockGateObservation struct {
	pgx.Tx
	started chan<- struct{}
	stall   bool
}

func (tx failingOwnerLockGateObservation) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if sql != ownerLockGateTransactions {
		return tx.Tx.Query(ctx, sql, args...)
	}
	close(tx.started)
	if tx.stall {
		return tx.Tx.Query(ctx, `select pg_sleep(3600)`)
	}
	return tx.Tx.Query(ctx, `select * from public.owner_lock_gate_observation_failure`)
}

func TestTheOwnerLockGateContractDrainRefusesOnCancellationOrObservationFailure(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"cancellation", "observation failure", "whole observation deadline"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			database := openMigratedTestStore(t, ownerLockGateContractVersion-1)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			before := ownerLockGateContractSnapshot(t, database)
			fake := underLocking(database, 30*time.Second)
			started := make(chan struct{})
			backend := make(chan uint32, 1)
			finished := make(chan error, 1)
			go func() {
				finished <- database.inMigrationLockTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
					if err := database.locking.Pin(ctx, tx); err != nil {
						return err
					}
					backend <- tx.Conn().PgConn().PID()
					return database.requireOwnerLockGateContractDrain(ctx, failingOwnerLockGateObservation{Tx: tx, started: started, stall: mode != "observation failure"})
				})
			}()
			testwait.Receive(t, "the drain's own observation statement to start", started)
			pid := testwait.Receive(t, "the drain observation's backend identity", backend)
			if mode != "observation failure" {
				testwait.Until(t, "the real drain observation to remain in pg_sleep on its own backend", func() (bool, bool) {
					var sleeping bool
					if err := database.Pool.QueryRow(testwait.Context(t), `select exists (
						select from pg_stat_activity where pid = $1 and state = 'active' and query = 'select pg_sleep(3600)')`, int32(pid)).Scan(&sleeping); err != nil {
						t.Fatalf("read the stalled observation backend: %v", err)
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
			err := testwait.Receive(t, "the failed observation to refuse", finished)
			if !errors.Is(err, ErrOwnerLockGateContractNotDrained) {
				t.Fatalf("the drain answered %v, want its refusal", err)
			}
			if mode == "observation failure" {
				var pgErr *pgconn.PgError
				if !errors.As(err, &pgErr) || pgErr.Code != "42P01" {
					t.Fatalf("the refusal carries %v, want the observation's own SQLSTATE 42P01", err)
				}
			}
			if after := ownerLockGateContractSnapshot(t, database); after != before {
				t.Fatalf("the refusal changed the schema or the recorded versions\nbefore=%s\nafter=%s", before, after)
			}
		})
	}
}
