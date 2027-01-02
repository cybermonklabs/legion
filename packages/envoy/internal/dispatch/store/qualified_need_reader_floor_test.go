package store_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

// earlierRegistration is the registration statement of Dispatch d8e9c87e2c6ca5d54643a1ab2a618ea4155d249a
// (block schema 22), word for word: processes.admit, packages/envoy/internal/dispatch/processes/processes.go:580-607
// at that commit. Its fresh registration and the return of its lapsed row (renew) both run it, an
// insert that does an update on conflict, under the registry's lock (earlierRegistryLock).
const earlierRegistration = `
		with registered as (
			insert into server_processes (instance, commit, dashboard_build, signing_keys,
				schema_version, schema_creatable, embedder_identity, file_store, owner_lock_protocol,
				legion_state_intake, going_run_shape)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, nullif($15::integer, 0))
			on conflict (instance) do update set heartbeat_at = now()
			returning instance
		), ranks as (
			insert into server_process_rank_lock_order (instance, rank_lock_order)
			select instance, $14::integer from registered
			on conflict (instance) do nothing
		), keywords as (
			insert into server_process_keyword_spec_vectors (instance, keyword_spec_vectors)
			select instance, $11::integer from registered
			on conflict (instance) do nothing
		), forms as (
			insert into server_process_version_forms (instance, version_forms)
			select instance, $12::integer from registered
			on conflict (instance) do update set version_forms = excluded.version_forms
		), excerpts as (
			insert into server_process_excerpts_owed_by_document (instance)
			select instance from registered
			on conflict (instance) do nothing
		)
		insert into server_process_mergeable_barriers (instance, read_since)
		select instance, $13::timestamptz from registered where $13::timestamptz is not null
		on conflict (instance) do update set read_since = excluded.read_since`

// earlierRegistryLock is processes.registryLock, which d8e9c87e's registration takes first in its
// transaction (processes.LockRegistry).
const earlierRegistryLock int64 = 0x4450524F43524547

const earlierCommit = "d8e9c87e2c6ca5d54643a1ab2a618ea4155d249a"

// floorRefusal is the refusal of migration 20261228110421_qualified_need_reader_floor for a
// process at block schema version.
func floorRefusal(version int) string {
	return fmt.Sprintf("server_processes refuses a process at block schema %d, below the qualified-need floor 25: "+
		"a stored plan needs work of another issue, which a build below block schema 25 does not read; "+
		"use a build at block schema 25 or later (the qualified-need floor in docs/site/src/content/docs/dispatch/server/processes.md)", version)
}

type beginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// registerAsEarlierBuild registers instance at schemaVersion as d8e9c87e's tryRegister does: one
// transaction that takes the registry's lock, runs earlierRegistration with that build's constants
// (owner-lock protocol 1, Legion state intake 1, keyword spec vectors 1, version forms 2, rank lock
// order 1) and commits. A build at block schema 24 (e5b76074) registers in the same transaction;
// the floor reads only the row's schema_version.
func registerAsEarlierBuild(ctx context.Context, db beginner, instance string, schemaVersion int) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := registerIn(ctx, tx, instance, schemaVersion); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// registerIn takes the registry's lock and runs earlierRegistration in tx, as d8e9c87e's
// tryRegister does before it commits.
func registerIn(ctx context.Context, tx pgx.Tx, instance string, schemaVersion int) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, earlierRegistryLock); err != nil {
		return fmt.Errorf("lock the registry: %w", err)
	}
	_, err := tx.Exec(ctx, earlierRegistration,
		instance, earlierCommit, "", []string{"K0"},
		schemaVersion, schemaVersion, "", false,
		1, 1, 1, 2, nil, 1, 0)
	return err
}

func registered(t *testing.T, pool *store.Pool, instance string) bool {
	t.Helper()
	var held bool
	if err := pool.QueryRow(context.Background(), `select exists (select from server_processes where instance = $1)`, instance).Scan(&held); err != nil {
		t.Fatalf("read the registry row of %s: %v", instance, err)
	}
	return held
}

func requireRegisters(t *testing.T, pool *store.Pool, schemaVersion int) {
	t.Helper()
	instance := uuid.NewString()
	if err := registerAsEarlierBuild(context.Background(), pool, instance, schemaVersion); err != nil {
		t.Fatalf("a process at block schema %d did not register: %v", schemaVersion, err)
	}
	if !registered(t, pool, instance) {
		t.Fatalf("a process at block schema %d registered, but the registry holds no row of it", schemaVersion)
	}
}

// requireFloorRefusal requires err to be the floor's refusal at schemaVersion: SQLSTATE 23514 and
// its message, word for word.
func requireFloorRefusal(t *testing.T, err error, schemaVersion int) {
	t.Helper()
	requirePgError(t, fmt.Sprintf("the registration at block schema %d", schemaVersion), err, pgerrcode.CheckViolation, floorRefusal(schemaVersion))
}

var planWriter = model.Actor{Kind: "session", ID: "legion-daemon:LEG"}

// taskPlanWith is the task plan of issue that Dispatch's plan route stores for one task, api, whose
// needs name reference, which resolves to need (api's PreparePlanDependencies keeps the reference
// among the task's needs and appends what it resolves to its qualified needs), beside a task web.
func taskPlanWith(issue, reference string, need workflowstore.TaskNeed) workflowstore.PlanWrite {
	return workflowstore.PlanWrite{
		ID: uuid.NewString(), Issue: issue, Generation: new(int64(1)), Source: new(workflowstore.PlanSourceDefault),
		Tasks: []workflowstore.PlanTask{
			{ID: "web", Role: "implementer"},
			{ID: "api", Role: "implementer", Needs: &[]string{reference}, QualifiedNeeds: []workflowstore.TaskNeed{need}},
		},
	}
}

// crossIssuePlan is LEG-1's plan whose task api needs issue LEG-2 delivered.
func crossIssuePlan() workflowstore.PlanWrite {
	return taskPlanWith("LEG-1", "dispatch://LEG-2", workflowstore.TaskNeed{Reference: "dispatch://LEG-2", Issue: "LEG-2"})
}

// putPlanIn stores write through workflowstore.PutPlan, the plan route's write, in tx, and requires
// the stored plan to hold its qualified need.
func putPlanIn(t *testing.T, ctx context.Context, tx pgx.Tx, write workflowstore.PlanWrite) {
	t.Helper()
	plan, _, err := workflowstore.PutPlan(ctx, tx, write, planWriter, time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("store the plan of %s: %v", write.Issue, err)
	}
	if task := plan.TaskByKey("default/api"); task == nil || len(task.QualifiedNeeds) != 1 {
		t.Fatalf("the stored plan of %s holds no qualified need of task api: %+v", write.Issue, plan.Tasks)
	}
}

func putPlan(t *testing.T, pool *store.Pool, write workflowstore.PlanWrite) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	putPlanIn(t, ctx, tx, write)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the plan of %s: %v", write.Issue, err)
	}
}

// TestAnEarlierBuildRegistersWhileNoPlanNeedsAnotherIssue: with no plan stored, processes at block
// schema 22 (d8e9c87e) and 24 (e5b76074) register as they did before migration
// 20261228110421_qualified_need_reader_floor. It is the control of the refusals below: the floor
// keeps out no earlier build until a plan needs another issue.
func TestAnEarlierBuildRegistersWhileNoPlanNeedsAnotherIssue(t *testing.T) {
	t.Parallel()
	pool := store.OpenLatestMigratedTestStore(t).Pool
	requireRegisters(t, pool, 22)
	requireRegisters(t, pool, 24)
}

// TestAPlanNeedIntoItsOwnIssueLeavesTheReaderFloorOpen: a plan whose qualified need names a task of
// its own issue, which a build at block schema 25 stores with no further gate (api's
// resolvePlanNeed), adds no edge between issues, so processes at block schema 22 and 24 still
// register.
func TestAPlanNeedIntoItsOwnIssueLeavesTheReaderFloorOpen(t *testing.T) {
	t.Parallel()
	pool := store.OpenLatestMigratedTestStore(t).Pool
	shared := store.OpenTestStore(t).Pool
	readSchema := func(pool *store.Pool) string {
		text, err := dbcompare.Dump(t.Context(), pool.Config().ConnString(), "--schema-only", "--strict-names",
			"--table=public.server_process*", "--table=public.qualified_need_*", "--table=public.workflow_*", "--table=public.issues", "--table=public.projects", "--table=public.agent_sessions")
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	readState := func(pool *store.Pool) string {
		var state string
		if err := pool.QueryRow(t.Context(), `select jsonb_build_object(
			'activation', (select jsonb_agg(to_jsonb(a) order by singleton) from public.qualified_need_activation a),
			'legacy', (select jsonb_agg(instance order by instance) from public.qualified_need_legacy_instances),
			'processes', (select jsonb_agg(to_jsonb(s) order by instance) from public.server_processes s),
			'plans', (select count(*) from public.workflow_nodes where kind = 'plan'),
			'issues', (select jsonb_agg(key order by key) from public.issues),
			'projects', (select jsonb_agg(key order by key) from public.projects),
			'plan and issue trigger functions', (select jsonb_agg(pg_get_functiondef(g.tgfoid) order by c.relname, g.tgname)
				from pg_trigger g join pg_class c on c.oid = g.tgrelid
				where c.relnamespace = 'public'::regnamespace and (c.relname = 'issues' or c.relname like 'workflow_%') and not g.tgisinternal),
			'begin', pg_get_functiondef('public.begin_qualified_need_activation(uuid)'::regprocedure),
			'insert and prune trigger functions', (select jsonb_agg(pg_get_functiondef(tgfoid) order by tgname)
				from pg_trigger where tgrelid = 'public.server_processes'::regclass and not tgisinternal)
		)::text`).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	if diff := dbcompare.SchemaDiff(readSchema(pool), readSchema(shared)); diff != "" {
		t.Fatalf("the shared registry fixture has a different schema from the numeric migration rung:\n%s", diff)
	}
	if want, got := readState(pool), readState(shared); got != want {
		t.Fatalf("the shared registry fixture has different initial state or function bodies:\n%s", dbcompare.SchemaDiff(want, got))
	}
	t.Log("the shared and numeric registry fixtures have the same scoped schema, functions and initial rows")
	const reference = "dispatch://LEG-1/tasks/default/web"
	putPlan(t, pool, taskPlanWith("LEG-1", reference, workflowstore.TaskNeed{Reference: reference, Issue: "LEG-1", TaskKey: "default/web"}))
	requireRegisters(t, pool, 22)
	requireRegisters(t, pool, 24)
	putPlan(t, shared, taskPlanWith("LEG-1", reference, workflowstore.TaskNeed{Reference: reference, Issue: "LEG-1", TaskKey: "default/web"}))
	requireRegisters(t, shared, 22)
	requireRegisters(t, shared, 24)
	t.Log("the shared and numeric templates stored the self-plan and registered both original reader versions")
}

// TestTheReaderFloorRefusesAnEarlierBuildOnceAPlanNeedsAnotherIssue: once a plan of LEG-1 needs
// LEG-2, the registry refuses a new process at block schema 22 and at 24, the return of a process at
// 22 that registered before the plan (the same insert, which does an update on conflict), and a
// process whose insert names no schema_version, with SQLSTATE 23514 and the floor's message, and
// keeps no row of a refused new process. A process at block schema 25 still registers.
//
// Control: with the trigger's creation removed from the migration, every refusal here fails.
func TestTheReaderFloorRefusesAnEarlierBuildOnceAPlanNeedsAnotherIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := store.OpenLatestMigratedTestStore(t).Pool
	before := uuid.NewString()
	if err := registerAsEarlierBuild(ctx, pool, before, 22); err != nil {
		t.Fatalf("a process at block schema 22 did not register before any plan was stored: %v", err)
	}
	var heartbeat time.Time
	if err := pool.QueryRow(ctx, `select heartbeat_at from server_processes where instance = $1`, before).Scan(&heartbeat); err != nil {
		t.Fatalf("read the heartbeat of %s: %v", before, err)
	}
	putPlan(t, pool, crossIssuePlan())

	for _, version := range []int{22, 24} {
		t.Run(fmt.Sprintf("schema_%d_fresh", version), func(t *testing.T) {
			instance := uuid.NewString()
			requireFloorRefusal(t, registerAsEarlierBuild(ctx, pool, instance, version), version)
			if registered(t, pool, instance) {
				t.Fatalf("the registry holds a row of the refused process at block schema %d", version)
			}
		})
	}
	t.Run("schema_22_readmission", func(t *testing.T) {
		requireFloorRefusal(t, registerAsEarlierBuild(ctx, pool, before, 22), 22)
		var after time.Time
		if err := pool.QueryRow(ctx, `select heartbeat_at from server_processes where instance = $1`, before).Scan(&after); err != nil {
			t.Fatalf("read the heartbeat of %s: %v", before, err)
		}
		if !after.Equal(heartbeat) {
			t.Fatalf("the refused return moved the heartbeat of %s from %s to %s", before, heartbeat, after)
		}
	})
	t.Run("schema_0_predates_fleet_columns", func(t *testing.T) {
		// A build before migration 20261101030537 names no schema_version. It names protocol 1 here
		// so the owner-lock refusal of protocol 0, which fires first, does not stand in for this one.
		instance := uuid.NewString()
		_, err := pool.Exec(ctx, `insert into server_processes (instance, commit, dashboard_build, signing_keys, owner_lock_protocol)
			values ($1, $2, '', $3, 1)`, instance, earlierCommit, []string{"K0"})
		requireFloorRefusal(t, err, 0)
	})
	t.Run("schema_25_fresh", func(t *testing.T) {
		requireRegisters(t, pool, 25)
	})
}

// TestAnEarlierBuildsRegistrationWaitsForAnInFlightPlanWriteAndIsRefused: while a plan write that
// adds a need into another issue holds the deployment dependency lock with its plan not yet
// committed, a registration at block schema 22, holding the registry's lock as d8e9c87e's does,
// waits for that lock; once the write commits, it is refused with the floor's message. Without the
// lock the registration reads no need, since the plan is not committed, and registers.
//
// Control: with the trigger's creation removed from the migration, or with only the function's
// take of the deployment dependency lock removed, the registration waits for nothing and
// registers, and the test fails at the wait.
func TestAnEarlierBuildsRegistrationWaitsForAnInFlightPlanWriteAndIsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := store.OpenLatestMigratedTestStore(t).Pool

	writer, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(ctx) }()
	if _, err := writer.Exec(ctx, `select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies-deployment'), 0)`); err != nil {
		t.Fatalf("take the deployment dependency lock: %v", err)
	}
	putPlanIn(t, ctx, writer, crossIssuePlan())

	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	var pid int32
	if err := conn.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	instance := uuid.NewString()
	answered := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		answered <- registerAsEarlierBuild(ctx, conn, instance, 22)
	}()
	// On any exit, end the plan write, which frees a registration still waiting for its lock, and
	// wait for the registration to return before its connection goes back to the pool.
	defer func() {
		_ = writer.Rollback(ctx)
		<-done
	}()

	awaitDeploymentLockWait(t, pool, pid, "the registration", answered)
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the plan write: %v", err)
	}
	requireFloorRefusal(t, testwait.Receive(t, "the registration's answer once the plan write committed", answered), 22)
	if registered(t, pool, instance) {
		t.Fatal("the registry holds a row of the refused process")
	}
}

func awaitDeploymentLockWait[A any](t *testing.T, pool *store.Pool, pid int32, what string, answered <-chan A) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, what+" to wait for the deployment dependency lock", what, answered, func() (bool, bool) {
		var waiting bool
		if err := pool.QueryRow(context.Background(), `
			select exists (
				select from pg_locks
				where pid = $1 and not granted and locktype = 'advisory' and objsubid = 2 and objid = 0
				  and classid::bigint = (hashtext('dispatch-issue-dependencies-deployment')::bigint & 4294967295))`,
			pid).Scan(&waiting); err != nil {
			t.Fatalf("read the locks %s waits for: %v", what, err)
		}
		return waiting, waiting
	})
}

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// fleetRead is public.qualified_need_fleet_shares_graph(window) on q: the fleet read the writers of
// a need into another issue make, who pass processes.PruneAge.
func fleetRead(ctx context.Context, q rowQuerier, window any) (bool, error) {
	var shares bool
	err := q.QueryRow(ctx, `select public.qualified_need_fleet_shares_graph($1)`, window).Scan(&shares)
	return shares, err
}

// TestTheFleetReadCountsEveryProcessBelowBlockSchema25InThePruneWindow: the fleet read answers
// true while every row of the registry is at block schema 25 or later, or heartbeated before the
// window, and false while a row at block schema 22 (d8e9c87e), 24 (e5b76074) or 0 (a build before
// the column) heartbeated within it, a lapsed row included. A null window counts every row. Each
// step flips the answer of the one before, so a read that always answers one way fails.
//
// It runs on an activated rollout without its seal, which refuses the rows at block schema 22, 24
// and 0 this test registers.
func TestTheFleetReadCountsEveryProcessBelowBlockSchema25InThePruneWindow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := openActivatedWithoutSeal(t).Pool
	window := processes.PruneAge.Seconds()
	require := func(step string, arg any, want bool) {
		t.Helper()
		got, err := fleetRead(ctx, pool, arg)
		if err != nil {
			t.Fatalf("%s: read the fleet: %v", step, err)
		}
		if got != want {
			t.Fatalf("%s: the fleet read answers %t; want %t", step, got, want)
		}
	}
	heartbeatAgo := func(instance string, ago time.Duration) {
		t.Helper()
		tag, err := pool.Exec(ctx, `update server_processes set heartbeat_at = now() - make_interval(secs => $2) where instance = $1`,
			instance, ago.Seconds())
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("move the heartbeat of %s back %s: %d rows, %v", instance, ago, tag.RowsAffected(), err)
		}
	}
	register := func(version int) string {
		t.Helper()
		instance := uuid.NewString()
		if err := registerAsEarlierBuild(ctx, pool, instance, version); err != nil {
			t.Fatalf("a process at block schema %d did not register with no plan stored: %v", version, err)
		}
		return instance
	}
	lapsed, gone := processes.PruneAge-time.Minute, processes.PruneAge+time.Minute

	require("an empty registry", window, true)
	register(25)
	require("a process at block schema 25", window, true)
	earlier := register(22)
	require("a live process at block schema 22", window, false)
	heartbeatAgo(earlier, lapsed)
	require("a process at block schema 22 that heartbeated "+lapsed.String()+" ago", window, false)
	heartbeatAgo(earlier, gone)
	require("a process at block schema 22 that heartbeated "+gone.String()+" ago", window, true)
	require("a null window beside a process at block schema 22 that heartbeated "+gone.String()+" ago", nil, false)
	mainSide := register(24)
	require("a live process at block schema 24", window, false)
	heartbeatAgo(mainSide, lapsed)
	require("a process at block schema 24 that heartbeated "+lapsed.String()+" ago", window, false)
	heartbeatAgo(mainSide, gone)
	require("a process at block schema 24 that heartbeated "+gone.String()+" ago", window, true)
	// A build before migration 20261101030537 names no schema_version. It names protocol 1 here
	// so the owner-lock refusal of protocol 0 does not refuse the row.
	if _, err := pool.Exec(ctx, `insert into server_processes (instance, commit, dashboard_build, signing_keys, owner_lock_protocol)
		values ($1, $2, '', $3, 1)`, uuid.NewString(), earlierCommit, []string{"K0"}); err != nil {
		t.Fatalf("a process that names no schema_version did not register with no plan stored: %v", err)
	}
	require("a live process that names no schema_version", window, false)
}

type fleetAnswer struct {
	shares bool
	err    error
}

// TestAFleetReadUnderTheDependencyLockSeesARegistrationThatHeldIt: while a registration at block
// schema 22, with no plan stored, has not committed, it holds the deployment dependency lock its
// trigger took. A writer that takes that lock and then reads the fleet, as the writers of a need
// into another issue do, waits; once the registration commits, its read answers false. So a
// registration and a writer of such a need cannot both miss the other.
//
// It runs on an activated rollout without its seal, which refuses the registration at block schema
// 22.
//
// Control: with the reader floor's trigger removed, or with only its function's take of the
// deployment dependency lock removed, the writer waits for nothing and reads the fleet
// before the row is committed, and the test fails at the wait.
func TestAFleetReadUnderTheDependencyLockSeesARegistrationThatHeldIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := openActivatedWithoutSeal(t).Pool
	if shares, err := fleetRead(ctx, pool, processes.PruneAge.Seconds()); err != nil || !shares {
		t.Fatalf("the fleet read of an empty registry answers %t, %v; want true", shares, err)
	}

	registration, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = registration.Rollback(ctx) }()
	if err := registerIn(ctx, registration, uuid.NewString(), 22); err != nil {
		t.Fatalf("a process at block schema 22 did not register with no plan stored: %v", err)
	}

	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	var pid int32
	if err := conn.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	answered := make(chan fleetAnswer, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		answered <- func() fleetAnswer {
			tx, err := conn.Begin(ctx)
			if err != nil {
				return fleetAnswer{err: err}
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies-deployment'), 0)`); err != nil {
				return fleetAnswer{err: fmt.Errorf("take the deployment dependency lock: %w", err)}
			}
			shares, err := fleetRead(ctx, tx, processes.PruneAge.Seconds())
			return fleetAnswer{shares: shares, err: err}
		}()
	}()
	// On any exit, end the registration, which frees a writer still waiting for its lock, and wait
	// for the writer to return before its connection goes back to the pool.
	defer func() {
		_ = registration.Rollback(ctx)
		<-done
	}()

	awaitDeploymentLockWait(t, pool, pid, "the writer", answered)
	if err := registration.Commit(ctx); err != nil {
		t.Fatalf("commit the registration: %v", err)
	}
	answer := testwait.Receive(t, "the writer's fleet read once the registration committed", answered)
	if answer.err != nil {
		t.Fatalf("the writer's fleet read: %v", answer.err)
	}
	if answer.shares {
		t.Fatal("the writer read the fleet as sharing the graph after a process at block schema 22 registered and committed; want false")
	}
}

// sealRefusal is the refusal of migration 20261228190652_qualified_need_activation, once the
// deployment fenced the rollout, of a process at block schema version.
func sealRefusal(version int) string {
	return fmt.Sprintf("server_processes refuses a process at block schema %d, below the qualified-need floor 25: "+
		"the qualified-need rollout is fenced; use a build at block schema 25 or later", version)
}

// refreshSchema is the schema refresh of a registered process, word for word in d8e9c87e
// (processes.go:755) and in this build (processes.go:770).
const refreshSchema = `update server_processes set schema_version = $2, schema_creatable = $3 where instance = $1`

// earlierHeartbeat is d8e9c87e's heartbeat (processes.go:692).
const earlierHeartbeat = `update server_processes set heartbeat_at = now() where instance = $1`

// requirePgError requires err to be a Postgres error with SQLSTATE code and message, word for word.
func requirePgError(t *testing.T, what string, err error, code, message string) {
	t.Helper()
	if refusal := store.ReadSQLState(err); !refusal.Is(code) || refusal.PgError().Message != message {
		t.Fatalf("%s answered %v; want SQLSTATE %s %q", what, err, code, message)
	}
}

// registerLive registers a new process at schemaVersion as d8e9c87e does and returns its instance.
func registerLive(t *testing.T, pool *store.Pool, schemaVersion int) string {
	t.Helper()
	instance := uuid.NewString()
	if err := registerAsEarlierBuild(context.Background(), pool, instance, schemaVersion); err != nil {
		t.Fatalf("a process at block schema %d did not register: %v", schemaVersion, err)
	}
	return instance
}

// moveHeartbeatBack sets the heartbeat of instance to ago before now.
func moveHeartbeatBack(t *testing.T, pool *store.Pool, instance string, ago time.Duration) {
	t.Helper()
	tag, err := pool.Exec(context.Background(), `update server_processes set heartbeat_at = now() - make_interval(secs => $2) where instance = $1`,
		instance, ago.Seconds())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("move the heartbeat of %s back %s: %d rows, %v", instance, ago, tag.RowsAffected(), err)
	}
}

// unregister deletes the registry row of instance, as the registry's prune does, and requires it
// gone.
func unregister(t *testing.T, pool *store.Pool, instance string) {
	t.Helper()
	tag, err := pool.Exec(context.Background(), `delete from server_processes where instance = $1`, instance)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("delete the registry row of %s: %d rows, %v", instance, tag.RowsAffected(), err)
	}
	if registered(t, pool, instance) {
		t.Fatalf("the registry still holds a row of %s after its delete", instance)
	}
}

// sortedIDs is ids in the order of the uuid type, which for lowercase uuid text is the text's order.
func sortedIDs(ids ...string) []string {
	return slices.Sorted(slices.Values(ids))
}

// openActivatedWithoutSeal returns a store with an empty registry whose rollout is activated, and
// whose seal is off.
func openActivatedWithoutSeal(t *testing.T) *store.Store {
	t.Helper()
	db := store.OpenLatestMigratedTestStore(t)
	live, token := registerLive(t, db.Pool, 25), uuid.NewString()
	if fenced, known := beginActivation(t, db.Pool, token); !fenced {
		t.Fatalf("begin beside a live process at block schema 25 answers null (%v); want a fence", known)
	}
	if !finishActivation(t, db.Pool, token, []string{}) {
		t.Fatal("finish with the fence token and the empty tracked set answers false; want true")
	}
	unregister(t, db.Pool, live)
	if _, err := db.Pool.Exec(context.Background(), `alter table public.server_processes disable trigger server_processes_qualified_need_sealed_floor`); err != nil {
		t.Fatalf("turn the seal off: %v", err)
	}
	return db
}

// beginActivation is public.begin_qualified_need_activation(token): whether it fenced, and the
// tracked identities it returned, in its order. A null answer is no fence.
func beginActivation(t *testing.T, pool *store.Pool, token any) (bool, []string) {
	t.Helper()
	var refused bool
	var known []string
	if err := pool.QueryRow(context.Background(), `
		select known is null, coalesce(known::text[], '{}')
		from public.begin_qualified_need_activation($1::uuid) as known`, token).Scan(&refused, &known); err != nil {
		t.Fatalf("begin the activation with token %v: %v", token, err)
	}
	return !refused, known
}

// finishActivation is public.finish_qualified_need_activation(token, departed). An untyped nil
// token or departed is null.
func finishActivation(t *testing.T, pool *store.Pool, token, departed any) bool {
	t.Helper()
	var finished bool
	if err := pool.QueryRow(context.Background(), `select public.finish_qualified_need_activation($1::uuid, $2::text[]::uuid[])`,
		token, departed).Scan(&finished); err != nil {
		t.Fatalf("finish the activation with token %v and departed %v: %v", token, departed, err)
	}
	return finished
}

// cancelActivation is public.cancel_qualified_need_activation(token).
func cancelActivation(t *testing.T, pool *store.Pool, token any) bool {
	t.Helper()
	var cancelled bool
	if err := pool.QueryRow(context.Background(), `select public.cancel_qualified_need_activation($1::uuid)`, token).Scan(&cancelled); err != nil {
		t.Fatalf("cancel the activation with token %v: %v", token, err)
	}
	return cancelled
}

// requireActivation requires public.qualified_need_activation to hold one row, with fence (""
// for null) and an activation time when activated, and returns that time.
func requireActivation(t *testing.T, pool *store.Pool, step, fence string, activated bool) *time.Time {
	t.Helper()
	var rows int
	var held *string
	var at *time.Time
	if err := pool.QueryRow(context.Background(), `
		select count(*)::integer, max(fence::text), max(activated_at) from public.qualified_need_activation`).Scan(&rows, &held, &at); err != nil {
		t.Fatalf("%s: read the activation row: %v", step, err)
	}
	got := ""
	if held != nil {
		got = *held
	}
	if rows != 1 || got != fence || (at != nil) != activated {
		t.Fatalf("%s: the activation table holds %d rows, fence %q, activated %t; want 1 row, fence %q, activated %t",
			step, rows, got, at != nil, fence, activated)
	}
	return at
}

// trackedInstances is public.qualified_need_legacy_instances, in the order of the uuid type.
func trackedInstances(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	var tracked []string
	if err := pool.QueryRow(context.Background(), `
		select coalesce(array_agg(instance::text order by instance), '{}') from public.qualified_need_legacy_instances`).Scan(&tracked); err != nil {
		t.Fatalf("read the tracked legacy instances: %v", err)
	}
	return tracked
}

func requireFleetRead(t *testing.T, pool *store.Pool, step string, window any, want bool) {
	t.Helper()
	got, err := fleetRead(context.Background(), pool, window)
	if err != nil {
		t.Fatalf("%s: read the fleet: %v", step, err)
	}
	if got != want {
		t.Fatalf("%s: the fleet read answers %t; want %t", step, got, want)
	}
}

// TestTheFleetReadAnswersFalseUntilTheDeploymentActivates: on the newest schema the activation row
// starts with no fence and no activation and no identity is tracked, and the fleet read answers
// false on an empty registry, beside a live process at block schema 25, for a null window, and
// while the rollout is fenced but not finished. Once the deployment finishes with the empty set, it
// answers true for the window and for a null window, so a read that always answers one way fails.
func TestTheFleetReadAnswersFalseUntilTheDeploymentActivates(t *testing.T) {
	t.Parallel()
	pool := store.OpenLatestMigratedTestStore(t).Pool
	window := processes.PruneAge.Seconds()
	requireActivation(t, pool, "the migrated store", "", false)
	if tracked := trackedInstances(t, pool); len(tracked) != 0 {
		t.Fatalf("the migrated store tracks %v; want none", tracked)
	}
	requireFleetRead(t, pool, "an empty registry", window, false)
	registerLive(t, pool, 25)
	requireFleetRead(t, pool, "a live process at block schema 25", window, false)
	requireFleetRead(t, pool, "a null window beside a live process at block schema 25", nil, false)

	token := uuid.NewString()
	if fenced, known := beginActivation(t, pool, token); !fenced || len(known) != 0 {
		t.Fatalf("begin beside a live process at block schema 25 answers fenced %t with %v; want fenced with none", fenced, known)
	}
	requireFleetRead(t, pool, "a fenced rollout not yet finished", window, false)
	if !finishActivation(t, pool, token, []string{}) {
		t.Fatal("finish with the fence token and the empty tracked set answers false; want true")
	}
	requireActivation(t, pool, "the finished rollout", token, true)
	requireFleetRead(t, pool, "the activated rollout", window, true)
	requireFleetRead(t, pool, "a null window on the activated rollout", nil, true)
}

// TestBeginFencesOnlyWithALiveReplicaAtBlockSchema25AndOneToken: begin answers null and leaves the
// rollout unfenced on an empty registry, beside only a process at block schema 25 that heartbeated
// a minute ago, beside that one and a live process at block schema 24, and for a null token. Once a
// process at block schema 25 is live, begin fences with the token and returns the tracked identity
// at block schema 24. The same token begins again with the same answer; another token gets null
// and the fence stays the first token's.
func TestBeginFencesOnlyWithALiveReplicaAtBlockSchema25AndOneToken(t *testing.T) {
	t.Parallel()
	pool := store.OpenLatestMigratedTestStore(t).Pool
	token := uuid.NewString()
	requireNoFence := func(step string, with any) {
		t.Helper()
		if fenced, known := beginActivation(t, pool, with); fenced {
			t.Fatalf("%s: begin fenced and returned %v; want null", step, known)
		}
		requireActivation(t, pool, step, "", false)
	}
	requireNoFence("an empty registry", token)
	stale := registerLive(t, pool, 25)
	moveHeartbeatBack(t, pool, stale, time.Minute)
	requireNoFence("a process at block schema 25 that heartbeated a minute ago", token)
	earlier := registerLive(t, pool, 24)
	requireNoFence("a live process at block schema 24 beside the stale one at 25", token)
	registerLive(t, pool, 25)
	requireNoFence("a null token beside a live process at block schema 25", nil)

	want := []string{earlier}
	for _, step := range []string{"the first begin", "the same token's second begin"} {
		fenced, known := beginActivation(t, pool, token)
		if !fenced || !slices.Equal(known, want) {
			t.Fatalf("%s beside a live process at block schema 25 answers fenced %t with %v; want fenced with %v", step, fenced, known, want)
		}
		requireActivation(t, pool, step, token, false)
	}
	if fenced, known := beginActivation(t, pool, uuid.NewString()); fenced {
		t.Fatalf("begin with another token while the rollout is fenced answers %v; want null", known)
	}
	requireActivation(t, pool, "another token's begin", token, false)
}

// TestBeginReturnsEveryTrackedInstanceAfterTheRegistryPrunedIt: the processes at block schema 22 and
// 24 that registered stay tracked once the registry has deleted their rows, so begin returns both.
func TestBeginReturnsEveryTrackedInstanceAfterTheRegistryPrunedIt(t *testing.T) {
	t.Parallel()
	pool := store.OpenLatestMigratedTestStore(t).Pool
	first, second := registerLive(t, pool, 22), registerLive(t, pool, 24)
	registerLive(t, pool, 25)
	want := sortedIDs(first, second)
	if tracked := trackedInstances(t, pool); !slices.Equal(tracked, want) {
		t.Fatalf("with processes at block schema 22, 24 and 25 registered, the store tracks %v; want %v", tracked, want)
	}
	unregister(t, pool, first)
	unregister(t, pool, second)
	if fenced, known := beginActivation(t, pool, uuid.NewString()); !fenced || !slices.Equal(known, want) {
		t.Fatalf("begin after the registry deleted both legacy rows answers fenced %t with %v; want fenced with %v", fenced, known, want)
	}
}

// TestFinishActivatesOnlyForTheFenceTokenAndTheExactDepartedSet: with processes at block schema
// 22 and 24 tracked and a live one at 25, finish answers false while either legacy process is
// live, even for the fence token and the exact tracked set. Once neither is live, it answers false
// for another token, a set without one identity, a set with one more, an empty set, a null set and
// a null token, and true for the fence token and the tracked set in another order. The fleet read
// stays false while a legacy row heartbeated within the prune window and answers true once the
// rows are gone. A repeat finish answers true and keeps the first activation time.
func TestFinishActivatesOnlyForTheFenceTokenAndTheExactDepartedSet(t *testing.T) {
	t.Parallel()
	pool := store.OpenLatestMigratedTestStore(t).Pool
	window := processes.PruneAge.Seconds()
	first, second := registerLive(t, pool, 22), registerLive(t, pool, 24)
	registerLive(t, pool, 25)
	token := uuid.NewString()
	exact := sortedIDs(first, second)
	if fenced, known := beginActivation(t, pool, token); !fenced || !slices.Equal(known, exact) {
		t.Fatalf("begin answers fenced %t with %v; want fenced with %v", fenced, known, exact)
	}
	requireUnfinished := func(step string, with, departed any) {
		t.Helper()
		if finishActivation(t, pool, with, departed) {
			t.Fatalf("%s: finish answers true; want false", step)
		}
		requireActivation(t, pool, step, token, false)
	}
	requireUnfinished("both legacy processes live", token, exact)
	moveHeartbeatBack(t, pool, first, time.Minute)
	requireUnfinished("the process at block schema 24 live", token, exact)
	moveHeartbeatBack(t, pool, second, time.Minute)
	requireUnfinished("another token", uuid.NewString(), exact)
	requireUnfinished("a set without the process at block schema 24", token, []string{first})
	requireUnfinished("a set with one more identity", token, append(slices.Clone(exact), uuid.NewString()))
	requireUnfinished("an empty set", token, []string{})
	requireUnfinished("a null set", token, nil)
	requireUnfinished("a null token", nil, exact)

	reordered := slices.Clone(exact)
	slices.Reverse(reordered)
	if !finishActivation(t, pool, token, reordered) {
		t.Fatalf("finish with the fence token and the tracked set %v answers false; want true", reordered)
	}
	activated := requireActivation(t, pool, "the finish", token, true)
	requireFleetRead(t, pool, "legacy rows that heartbeated a minute ago", window, false)
	unregister(t, pool, first)
	unregister(t, pool, second)
	requireFleetRead(t, pool, "the activated rollout with the legacy rows gone", window, true)
	if !finishActivation(t, pool, token, exact) {
		t.Fatal("a repeat finish with the fence token and the tracked set answers false; want true")
	}
	if again := requireActivation(t, pool, "the repeat finish", token, true); !again.Equal(*activated) {
		t.Fatalf("the repeat finish moved the activation time from %s to %s", *activated, *again)
	}
}

// TestCancelClearsOnlyItsOwnUnactivatedFence: cancel answers false for another token and for a
// null token and keeps the fence, and true for the fence token, which clears it. A process at
// block schema 22 then registers and is tracked, a new token's begin returns it, and the first
// token can no longer cancel. Once the second token finishes, cancel answers false for it, the
// rollout stays fenced and activated, and begin answers null for that token and for a new one.
func TestCancelClearsOnlyItsOwnUnactivatedFence(t *testing.T) {
	t.Parallel()
	pool := store.OpenLatestMigratedTestStore(t).Pool
	registerLive(t, pool, 25)
	first := uuid.NewString()
	if fenced, known := beginActivation(t, pool, first); !fenced || len(known) != 0 {
		t.Fatalf("begin answers fenced %t with %v; want fenced with none", fenced, known)
	}
	for _, other := range []struct {
		step  string
		token any
	}{{"another token", uuid.NewString()}, {"a null token", nil}} {
		if cancelActivation(t, pool, other.token) {
			t.Fatalf("cancel with %s answers true; want false", other.step)
		}
		requireActivation(t, pool, "cancel with "+other.step, first, false)
	}
	if !cancelActivation(t, pool, first) {
		t.Fatal("cancel with the fence token answers false; want true")
	}
	requireActivation(t, pool, "the cancel", "", false)

	late := registerLive(t, pool, 22)
	if tracked := trackedInstances(t, pool); !slices.Equal(tracked, []string{late}) {
		t.Fatalf("after the cancel a process at block schema 22 registered and the store tracks %v; want [%s]", tracked, late)
	}
	second := uuid.NewString()
	if fenced, known := beginActivation(t, pool, second); !fenced || !slices.Equal(known, []string{late}) {
		t.Fatalf("begin with a new token answers fenced %t with %v; want fenced with [%s]", fenced, known, late)
	}
	if cancelActivation(t, pool, first) {
		t.Fatal("the first token cancelled the second token's fence; want false")
	}
	requireActivation(t, pool, "the first token's cancel of the second fence", second, false)

	unregister(t, pool, late)
	if !finishActivation(t, pool, second, []string{late}) {
		t.Fatalf("finish with the second token and [%s] answers false; want true", late)
	}
	if cancelActivation(t, pool, second) {
		t.Fatal("cancel after the finish answers true; want false")
	}
	requireActivation(t, pool, "a cancel after the finish", second, true)
	for _, other := range []struct {
		step  string
		token any
	}{{"the finished token", second}, {"a new token", uuid.NewString()}} {
		if fenced, known := beginActivation(t, pool, other.token); fenced {
			t.Fatalf("begin with %s after the finish answers %v; want null", other.step, known)
		}
		requireActivation(t, pool, "begin with "+other.step+" after the finish", second, true)
	}
}

// TestTheFenceRefusesEveryRegistrationAndSchemaChangeBelowBlockSchema25: before the fence a process
// at block schema 22 registers. Once the deployment fences, with no plan stored so the reader floor
// refuses nothing, the registry refuses a new process at block schema 22, 24 and 0, the return of
// the process at 22 that registered before the fence, and a schema refresh of a process at 25 down
// to 22, each with SQLSTATE 23514 and the seal's message, and keeps no refused row or change. The
// heartbeat of the earlier process, a new process at 25 and a refresh to 26 still succeed. After
// the finish the seal still refuses a new process at block schema 22.
//
// Control: with the trigger's creation removed from the migration, every refusal here fails.
func TestTheFenceRefusesEveryRegistrationAndSchemaChangeBelowBlockSchema25(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := store.OpenLatestMigratedTestStore(t).Pool
	qualified := registerLive(t, pool, 25)
	before := registerLive(t, pool, 22)
	var heartbeat time.Time
	if err := pool.QueryRow(ctx, `select heartbeat_at from server_processes where instance = $1`, before).Scan(&heartbeat); err != nil {
		t.Fatalf("read the heartbeat of %s: %v", before, err)
	}
	token := uuid.NewString()
	if fenced, known := beginActivation(t, pool, token); !fenced || !slices.Equal(known, []string{before}) {
		t.Fatalf("begin answers fenced %t with %v; want fenced with [%s]", fenced, known, before)
	}
	requireSealed := func(t *testing.T, version int) {
		t.Helper()
		instance := uuid.NewString()
		requirePgError(t, fmt.Sprintf("the registration of a new process at block schema %d", version),
			registerAsEarlierBuild(ctx, pool, instance, version), pgerrcode.CheckViolation, sealRefusal(version))
		if registered(t, pool, instance) {
			t.Fatalf("the registry holds a row of the refused process at block schema %d", version)
		}
	}
	schemaOf := func(t *testing.T, instance string) int {
		t.Helper()
		var version int
		if err := pool.QueryRow(ctx, `select schema_version from server_processes where instance = $1`, instance).Scan(&version); err != nil {
			t.Fatalf("read the block schema of %s: %v", instance, err)
		}
		return version
	}

	for _, version := range []int{22, 24} {
		t.Run(fmt.Sprintf("schema_%d_fresh", version), func(t *testing.T) {
			requireSealed(t, version)
		})
	}
	t.Run("schema_0_predates_fleet_columns", func(t *testing.T) {
		// It names protocol 1 so the owner-lock refusal of protocol 0 does not stand in for this one.
		instance := uuid.NewString()
		_, err := pool.Exec(ctx, `insert into server_processes (instance, commit, dashboard_build, signing_keys, owner_lock_protocol)
			values ($1, $2, '', $3, 1)`, instance, earlierCommit, []string{"K0"})
		requirePgError(t, "the registration of a new process that names no schema_version", err, pgerrcode.CheckViolation, sealRefusal(0))
		if registered(t, pool, instance) {
			t.Fatal("the registry holds a row of the refused process that names no schema_version")
		}
	})
	t.Run("schema_22_readmission", func(t *testing.T) {
		requirePgError(t, "the return of the process at block schema 22 that registered before the fence",
			registerAsEarlierBuild(ctx, pool, before, 22), pgerrcode.CheckViolation, sealRefusal(22))
		var after time.Time
		if err := pool.QueryRow(ctx, `select heartbeat_at from server_processes where instance = $1`, before).Scan(&after); err != nil {
			t.Fatalf("read the heartbeat of %s: %v", before, err)
		}
		if !after.Equal(heartbeat) {
			t.Fatalf("the refused return moved the heartbeat of %s from %s to %s", before, heartbeat, after)
		}
	})
	t.Run("schema_22_heartbeat", func(t *testing.T) {
		if tag, err := pool.Exec(ctx, earlierHeartbeat, before); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("the heartbeat of the process at block schema 22 that registered before the fence: %d rows, %v; want 1 row", tag.RowsAffected(), err)
		}
	})
	t.Run("schema_25_refresh_to_22", func(t *testing.T) {
		_, err := pool.Exec(ctx, refreshSchema, qualified, 22, 22)
		requirePgError(t, "the schema refresh of a process at block schema 25 to 22", err, pgerrcode.CheckViolation, sealRefusal(22))
		if version := schemaOf(t, qualified); version != 25 {
			t.Fatalf("the refused refresh left %s at block schema %d; want 25", qualified, version)
		}
	})
	t.Run("schema_25_fresh_and_refresh_to_26", func(t *testing.T) {
		instance := registerLive(t, pool, 25)
		if tag, err := pool.Exec(ctx, refreshSchema, instance, 26, 26); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("the schema refresh of a process at block schema 25 to 26: %d rows, %v; want 1 row", tag.RowsAffected(), err)
		}
		if version := schemaOf(t, instance); version != 26 {
			t.Fatalf("the refresh left %s at block schema %d; want 26", instance, version)
		}
	})
	t.Run("schema_22_fresh_after_finish", func(t *testing.T) {
		moveHeartbeatBack(t, pool, before, time.Minute)
		if !finishActivation(t, pool, token, []string{before}) {
			t.Fatalf("finish with the fence token and [%s] answers false; want true", before)
		}
		requireSealed(t, 22)
	})
}
