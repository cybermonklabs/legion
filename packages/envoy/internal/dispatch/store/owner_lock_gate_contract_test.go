package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const ownerLockGateContractVersion = 20261229070052
const ownerLockGateStageKey int64 = 0x4741544544524149
const lastReleaseOwnerLockCall = `select locked_key, legacy_fleet from public.owner_lock('exclusive', $1, $2::text[], $3, $4) as owner_lock`

type stagedOwnerLockGateCall struct {
	holder     pgx.Tx
	caller     pgx.Tx
	pid        uint32
	virtualXID string
	answered   <-chan error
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

func stageOwnerLockGateCall(t *testing.T, database *Store) stagedOwnerLockGateCall {
	t.Helper()
	ctx := testwait.Context(t)
	var definition string
	if err := database.Pool.QueryRow(ctx, `select pg_get_functiondef('public.owner_lock(text,integer,text[],double precision,double precision)'::regprocedure)`).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	const lookup = "legacy_fleet := public.owner_lock_fleet(legacy_window_secs, mark_window_secs);"
	if strings.Count(definition, lookup) != 1 {
		t.Fatal("the shipped pre-retirement body does not hold exactly one fleet-helper lookup")
	}
	if err := database.MigrateThrough(ctx, ownerLockGateContractPredecessor(t)); err != nil {
		t.Fatalf("apply every migration below the contract before suspending the old body: %v", err)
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
		t.Fatal(err)
	}
	config := database.Pool.Config().ConnConfig.Copy()
	config.RuntimeParams["statement_timeout"] = "0"
	config.RuntimeParams["idle_in_transaction_session_timeout"] = "0"
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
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
	if err, early := awaitBlockedBy(t, database, holder.Conn().PgConn().PID(), conn.PgConn().PID(), answered); early {
		t.Fatalf("the real old body answered before its helper-lookup latch: %v", err)
	}
	var virtualXID string
	if err := database.Pool.QueryRow(ctx, `select virtualxid from pg_locks
		where pid = $1 and locktype = 'virtualxid' and mode = 'ExclusiveLock' and granted`, int32(conn.PgConn().PID())).Scan(&virtualXID); err != nil {
		t.Fatal(err)
	}
	return stagedOwnerLockGateCall{holder, caller, conn.PgConn().PID(), virtualXID, answered}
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
			return legacy, fmt.Errorf("exclusive call answered locked_key %q, want null", *key)
		}
		return legacy, nil
	})
	if err != nil {
		return err
	}
	if !slices.Equal(answers, []bool{false}) {
		return fmt.Errorf("owner_lock answered legacy_fleet %v, want one row reading false", answers)
	}
	return nil
}

func (call stagedOwnerLockGateCall) finish(t *testing.T) error {
	t.Helper()
	if err := call.holder.Rollback(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	err := testwait.Receive(t, "the real old owner_lock body to resume", call.answered)
	if rollback := call.caller.Rollback(context.Background()); rollback != nil && !errors.Is(rollback, pgx.ErrTxClosed) {
		t.Fatal(rollback)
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
		t.Fatal(err)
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

func startOwnerLockGateContract(t *testing.T, ctx context.Context, database *Store) <-chan error {
	t.Helper()
	finished := make(chan error, 1)
	go func() { finished <- database.MigrateThrough(ctx, ownerLockGateContractVersion) }()
	return finished
}

func awaitOwnerLockGateContractPoll(t *testing.T, fake *clocktest.Fake, finished <-chan error) {
	t.Helper()
	testwait.Until(t, "the captured owner-lock cohort's next observation", func() ([]time.Time, bool) {
		armed := fake.Armed()
		if slices.ContainsFunc(armed, fake.Now().Add(time.Second).Equal) {
			return armed, true
		}
		select {
		case err := <-finished:
			t.Fatalf("the contract ended before its transaction cohort drained: %v", err)
		default:
		}
		return armed, false
	})
}

func TestTheOwnerLockGateContractRefusesUntilTheStagedOldBodyDrains(t *testing.T) {
	t.Parallel()
	for _, expired := range []bool{false, true} {
		t.Run(fmt.Sprintf("expired_registry=%t", expired), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openMigratedTestStore(t, ownerLockGateRetiredVersion-1)
			if expired {
				execFixture(t, ctx, database, "seed an expired registration", `insert into server_processes
					(instance, commit, owner_lock_protocol, heartbeat_at)
					values (gen_random_uuid(), 'old-call', 0, now() - interval '3 hours')`)
			}
			execFixture(t, ctx, database, "seed the old body's mark", `insert into owner_lock_legacy_mark values (true, now() - interval '3 hours')
				on conflict (singleton) do update set seen_at = excluded.seen_at`)
			call := stageOwnerLockGateCall(t, database)
			if err := database.MigrateThrough(ctx, ownerLockGateContractPredecessor(t)); err != nil {
				t.Fatal(err)
			}
			var xidless bool
			if err := database.Pool.QueryRow(ctx, `select backend_xid is null from pg_stat_activity where pid = $1`, int32(call.pid)).Scan(&xidless); err != nil {
				t.Fatal(err)
			}
			if !xidless {
				t.Fatal("the staged read-only call has a permanent transaction id")
			}
			preserved := func() string {
				t.Helper()
				var objects string
				if err := database.Pool.QueryRow(ctx, `select jsonb_build_object(
					'functions', (select jsonb_agg(jsonb_build_array(p.oid, pg_get_functiondef(p.oid)) order by p.oid)
						from pg_proc p where p.oid in (
							'public.owner_lock(text,integer,text[],double precision,double precision)'::regprocedure,
							'public.owner_lock_legacy_arrival()'::regprocedure,
							'public.owner_lock_legacy_registration()'::regprocedure)),
					'triggers', (select jsonb_agg(jsonb_build_array(t.oid, pg_get_triggerdef(t.oid)) order by t.oid)
						from pg_trigger t where t.tgname in ('dashboard_builds_owner_lock_legacy_arrival', 'server_processes_owner_lock_legacy_arrival')))::text`).Scan(&objects); err != nil {
					t.Fatal(err)
				}
				return objects
			}
			preservedBefore := preserved()
			before := ownerLockGateContractSnapshot(t, database)
			fake := underLocking(database, 30*time.Second)
			finished := startOwnerLockGateContract(t, ctx, database)
			awaitOwnerLockGateContractPoll(t, fake, finished)
			var locked bool
			if err := database.Pool.QueryRow(ctx, `select exists (select from pg_locks
				where pid in (select pid `+migrationKeyRows+` and granted)
				and relation = 'public.owner_lock_legacy_mark'::regclass)`, migrationLockKey).Scan(&locked); err != nil {
				t.Fatal(err)
			}
			if locked {
				t.Fatal("the contract locked the mark before the old body drained")
			}
			if after := ownerLockGateContractSnapshot(t, database); after != before {
				t.Fatal("the waiting contract changed helpers, data, refusal objects or versions")
			}
			fake.Advance(pgmigrate.IndexBuildLockTimeout)
			err := testwait.Receive(t, "the undrained contract to refuse", finished)
			if want := fmt.Sprintf("(%d, %s)", call.pid, call.virtualXID); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), want) {
				t.Fatalf("contract answered %v, want its bound's end naming %s", err, want)
			}
			if after := ownerLockGateContractSnapshot(t, database); after != before {
				t.Fatal("the refusal changed helpers, data, refusal objects or versions")
			}
			if err := call.finish(t); err != nil {
				t.Fatalf("the retained helpers did not serve the old body: %v", err)
			}
			database.locking.Clock = nil
			if err := database.MigrateThrough(ctx, ownerLockGateContractVersion); err != nil {
				t.Fatal(err)
			}
			if err := ownerLockGateContractCatalogError(ctx, database); err != nil {
				t.Fatal(err)
			}
			if after := preserved(); after != preservedBefore {
				t.Fatal("the contraction changed the supported owner_lock or the permanent refusal objects")
			}
		})
	}
}

func TestTheOwnerLockGateContractAppliesFromEmpty(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openEmptyTestStore(t)
	if err := database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := ownerLockGateContractCatalogError(ctx, database); err != nil {
		t.Fatal(err)
	}
	var recorded, together bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from schema_migrations where version = $2),
		(select retired.applied_at = baseline.applied_at from schema_migrations retired, schema_migrations baseline
			where retired.version = $1 and baseline.version = 20261223055711)`,
		ownerLockGateRetiredVersion, ownerLockGateContractVersion).Scan(&recorded, &together); err != nil || !recorded || !together {
		t.Fatalf("a database made by the baseline records the contract = %t, and the retirement in the baseline's own transaction = %t, want both: %v", recorded, together, err)
	}
	rows, err := database.Pool.Query(ctx, `select proname from pg_proc where pronamespace = 'public'::regnamespace
		and (prosrc like '%owner_lock_fleet%' or prosrc like '%owner_lock_legacy_mark%')`)
	if err != nil {
		t.Fatal(err)
	}
	callers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(callers) != 0 {
		t.Fatalf("remaining executable SQL callers = %v: %v", callers, err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if err := callStagedOwnerLock(ctx, tx); err != nil {
		t.Fatalf("the preceding release's supported owner_lock call: %v", err)
	}
}

func TestTheOwnerLockGateRetirementBoundUsesCommitOrderNotVersionOrder(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, ownerLockGateContractPredecessor(t))
	for _, mode := range []string{"out of order", "no later row", "deferred earliest later row"} {
		t.Run(mode, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			if _, err := tx.Exec(ctx, `update schema_migrations set applied_at = '2000-01-01'`); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, `update schema_migrations set applied_at = '2000-01-03' where version = $1`, ownerLockGateRetiredVersion); err != nil {
				t.Fatal(err)
			}
			var want time.Time
			if err := tx.QueryRow(ctx, `select now()`).Scan(&want); err != nil {
				t.Fatal(err)
			}
			if mode != "no later row" {
				if _, err := tx.Exec(ctx, `update schema_migrations set applied_at = case when version = 135 then '2000-01-04'::timestamptz
					else '2000-01-05'::timestamptz end where version in (135, 136)`); err != nil {
					t.Fatal(err)
				}
				want = time.Date(2000, 1, 4, 0, 0, 0, 0, time.UTC)
				if mode == "deferred earliest later row" {
					if _, err := tx.Exec(ctx, `update schema_migrations set applied_at = '2000-01-03 12:00:00+00'
						where version = any($1::bigint[])`, deferredIndexVersions[:]); err != nil {
						t.Fatal(err)
					}
				}
			}
			var got time.Time
			if err := tx.QueryRow(ctx, ownerLockGateRetiredByQuery, deferredIndexVersions[:]).Scan(&got); err != nil || !got.Equal(want) {
				t.Fatalf("retirement committed by %s, want %s: %v", got, want, err)
			}
			if _, err := tx.Exec(ctx, `delete from schema_migrations where version = $1`, ownerLockGateRetiredVersion); err != nil {
				t.Fatal(err)
			}
			if err := database.awaitOwnerLockGateDrain(ctx, tx); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("the drain with no record of the retirement answered %v, want its refusal", err)
			}
		})
	}
}
