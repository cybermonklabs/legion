package store_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	if err == nil {
		t.Fatalf("a process at block schema %d registered while a stored plan needs another issue; want SQLSTATE %s %q",
			schemaVersion, pgerrcode.CheckViolation, floorRefusal(schemaVersion))
	}
	var refusal *pgconn.PgError
	if !errors.As(err, &refusal) {
		t.Fatalf("the registration at block schema %d failed with %v, which is no Postgres error; want SQLSTATE %s", schemaVersion, err, pgerrcode.CheckViolation)
	}
	if refusal.Code != pgerrcode.CheckViolation || refusal.Message != floorRefusal(schemaVersion) {
		t.Fatalf("the registration at block schema %d failed with SQLSTATE %s %q; want SQLSTATE %s %q",
			schemaVersion, refusal.Code, refusal.Message, pgerrcode.CheckViolation, floorRefusal(schemaVersion))
	}
}

var planWriter = model.Actor{Kind: "session", ID: "legion-daemon:LEG"}

// taskPlanWith is the task plan of issue that Dispatch's plan route stores for one task, api, whose
// needs name reference, which resolves to need (api's preparePlanDependencies keeps the reference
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
	const reference = "dispatch://LEG-1/tasks/default/web"
	putPlan(t, pool, taskPlanWith("LEG-1", reference, workflowstore.TaskNeed{Reference: reference, Issue: "LEG-1", TaskKey: "default/web"}))
	requireRegisters(t, pool, 22)
	requireRegisters(t, pool, 24)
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
// adds a need into another issue holds the deployment dependency lock (api's
// lockDeploymentIssueDependencies) with its plan not yet committed, a registration at block schema
// 22, holding the registry's lock as d8e9c87e's does, waits for that lock; once the write commits,
// it is refused with the floor's message. Without the lock the registration reads no need, since
// the plan is not committed, and registers.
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

// awaitDeploymentLockWait waits until backend pid waits for the deployment dependency lock (api's
// lockDeploymentIssueDependencies), failing t if what answers first.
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
func TestTheFleetReadCountsEveryProcessBelowBlockSchema25InThePruneWindow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := store.OpenLatestMigratedTestStore(t).Pool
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
// Control: with the trigger's creation removed from the migration, or with only the function's
// take of the deployment dependency lock removed, the writer waits for nothing and reads the fleet
// before the row is committed, and the test fails at the wait.
func TestAFleetReadUnderTheDependencyLockSeesARegistrationThatHeldIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := store.OpenLatestMigratedTestStore(t).Pool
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
