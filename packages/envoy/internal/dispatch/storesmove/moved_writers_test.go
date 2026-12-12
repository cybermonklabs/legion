package storesmove

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/storesmove/storesmovetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// This file holds the store move's own proof that each writer of the three kinds the move of
// dispatch://INFRA-1098's R32 takes into the graph store - a priority, a run of a step and the plan
// it ran from - writes the store and every projection of it in the one transaction it writes in.
// The store is graph_tuples. A writer's projections are the node row its tuples project
// (graph_nodes), priority_members for a priority and its advances, whose recompute the swap runs
// from triggers on graph_tuples, and, for the boot's move, stores_moved_seqs, the move's record of
// the old tuples each batch copied (storesmove/copy.go's writeBatch).

// writerFailures are the test's own objects in the database a case writes, none a migration's: the
// point at which a write fails, the trigger that fails a write right after it inserts into
// graph_tuples, and the deferred trigger that fails the store's transaction at its commit, once
// every write of it, its projections' included, has run. Neither raises while no point is set.
const writerFailures = `
create table moved_writer_point (point text primary key);
create function moved_writer_fail_store() returns trigger language plpgsql as $$
begin
	if exists (select 1 from moved_writer_point where point = 'store') then
		raise exception 'moved_writer: a failure injected after the store write to %', tg_table_name;
	end if;
	return null;
end $$;
create function moved_writer_fail_commit() returns trigger language plpgsql as $$
begin
	if exists (select 1 from moved_writer_point where point = 'commit') then
		raise exception 'moved_writer: a failure injected after the projection write, at the commit of the store write to %', tg_table_name;
	end if;
	return null;
end $$;
create trigger moved_writer_fail_store after insert on graph_tuples
	for each row execute function moved_writer_fail_store();
create constraint trigger moved_writer_fail_commit after insert on graph_tuples
	deferrable initially deferred for each row execute function moved_writer_fail_commit();
`

// writerFailurePoints are the two failures each writer runs under: one right after its store
// write, and one after its projection write, at the commit of its store write.
var writerFailurePoints = []struct{ point, what string }{
	{"store", "a failure after the store write"},
	{"commit", "a failure after the projection write"},
}

// injectWriterFailures installs writerFailures on database.
func injectWriterFailures(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), writerFailures); err != nil {
		t.Fatalf("install the failure injection: %v", err)
	}
}

// setWriterFailure sets the point a write fails at on database, "" for none.
func setWriterFailure(t *testing.T, database *store.Store, point string) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `delete from moved_writer_point`); err != nil {
		t.Fatalf("clear the failure point: %v", err)
	}
	if point == "" {
		return
	}
	if _, err := database.Pool.Exec(ctx, `insert into moved_writer_point (point) values ($1)`, point); err != nil {
		t.Fatalf("set the failure point %s: %v", point, err)
	}
}

// writerTablesDigest is the row count and the digest of the rows of each of tables on database.
func writerTablesDigest(t *testing.T, database *store.Store, tables []string) map[string]string {
	t.Helper()
	digests := make(map[string]string, len(tables))
	for _, table := range tables {
		var rows int64
		var sum string
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*), coalesce(md5(string_agg(md5(x::text), ',' order by md5(x::text))), '') from `+table+` x`,
		).Scan(&rows, &sum); err != nil {
			t.Fatalf("digest %s: %v", table, err)
		}
		digests[table] = fmt.Sprintf("%d rows, %s", rows, sum)
	}
	return digests
}

// workflowSignals listens on database, on a connection of its own, to the two channels the
// workflow store's writers signal inside their transactions (workflowstore.RunsChannel and
// PlansChannel), and answers a function that drains and answers what arrived since.
func workflowSignals(t *testing.T, database *store.Store) func() []string {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	for _, channel := range []string{workflowstore.RunsChannel, workflowstore.PlansChannel} {
		if _, err := conn.Exec(ctx, `listen `+pgx.Identifier{channel}.Sanitize()); err != nil {
			t.Fatalf("listen on %s: %v", channel, err)
		}
	}
	return func() []string {
		var arrived []string
		for {
			waited, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
			notification, err := conn.WaitForNotification(waited)
			cancel()
			if err != nil {
				return arrived
			}
			arrived = append(arrived, notification.Channel+": "+notification.Payload)
		}
	}
}

// writerOfAMovedKind is one writer of a kind the move took into the graph store.
type writerOfAMovedKind struct {
	name string
	// kind is the census kind the writer's facts are held to: priority, step or plan.
	kind string
	// tables are the projections the writer writes beside graph_tuples: its node rows
	// (graph_nodes) and any other.
	tables []string
	// signals is the workflow channel each committed run signals, "" for a writer that signals
	// none.
	signals string
	// moves says the writer is the boot's move, which runs over a database of the release before
	// (storetest.Open) where every other writer runs over one the move swapped.
	moves bool
	// ready prepares the database before any run.
	ready func(t *testing.T, database *store.Store)
	// run is one run of the writer: the n-th, so each run writes a fact of its own.
	run func(ctx context.Context, database *store.Store, n int) error
}

// The runs of each case, numbered: one under each failure, the plain run, and two at once.
const (
	plainRun     = 3
	firstAtOnce  = 4
	secondAtOnce = 5
)

// inTransaction runs write in a transaction of database's pool, as a route runs a writer in the
// transaction it begins (api's server.begin), and commits it.
func inTransaction(write func(ctx context.Context, tx pgx.Tx, n int) error) func(context.Context, *store.Store, int) error {
	return func(ctx context.Context, database *store.Store, n int) error {
		return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error { return write(ctx, tx, n) })
	}
}

// open is the database the case writes: a migrated database the boot's move swapped, or, for the
// move itself, one of the release before. Either holds the failure injection.
func (w writerOfAMovedKind) open(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	if !w.moves {
		if result, err := Move(context.Background(), urlOf(database), Options{}); err != nil || !result.Moved {
			t.Fatalf("move the stores of a migrated database: moved=%v, %v", result != nil && result.Moved, err)
		}
	}
	injectWriterFailures(t, database)
	return database
}

// digested are the tables a run of the writer may write: the store and the writer's projections.
func (w writerOfAMovedKind) digested() []string {
	return slices.Concat([]string{"graph_tuples"}, w.tables)
}

// failedRunLeft runs the n-th run of the writer with a failure injected at point, and answers what
// it left: a run that did not fail, or failed for another reason than the injected failure, any
// table of the store or a projection the run changed, and any workflow signal that arrived.
func (w writerOfAMovedKind) failedRunLeft(t *testing.T, database *store.Store, signals func() []string, point string, n int) []string {
	t.Helper()
	signals()
	before := writerTablesDigest(t, database, w.digested())
	setWriterFailure(t, database, point)
	err := w.run(context.Background(), database, n)
	setWriterFailure(t, database, "")
	var left []string
	switch {
	case err == nil:
		left = append(left, "the run ran to its end: no write of it was in a transaction that wrote the store, so no failure of the store's write could undo it")
	case !strings.Contains(err.Error(), "moved_writer: a failure injected"):
		left = append(left, fmt.Sprintf("the run failed for another reason than the injected failure: %v", err))
	default:
		t.Logf("%s answered: %v", w.name, err)
	}
	after := writerTablesDigest(t, database, w.digested())
	for _, table := range w.digested() {
		if before[table] != after[table] {
			left = append(left, fmt.Sprintf("%s stands changed: %s before the run, %s after it", table, before[table], after[table]))
		}
	}
	for _, signal := range signals() {
		left = append(left, "a workflow signal arrived: "+signal)
	}
	return left
}

// movedKinds are the census kinds of the three kinds the move took into the graph store.
var movedKinds = []string{prioritystore.KindPriority, workflowstore.KindStep, workflowstore.KindPlan}

// requireMovedKindsAgree runs the store census over database and fails t unless it reads no
// difference in any of movedKinds, and some rows and nodes of each of written.
func requireMovedKindsAgree(t *testing.T, database *store.Store, after string, written ...string) {
	t.Helper()
	report, err := graphcensus.StoreCensus(context.Background(), urlOf(database), false, nil)
	if err != nil {
		t.Fatalf("run the store census %s: %v", after, err)
	}
	read := map[string]bool{}
	for _, kind := range report.Kinds {
		if !slices.Contains(movedKinds, kind.Kind) {
			continue
		}
		read[kind.Kind] = true
		if kind.RowDifferences+kind.NodeDifferences != 0 {
			t.Errorf("%s, the census of %s reads %d row and %d node differences: %v %v",
				after, kind.Kind, kind.RowDifferences, kind.NodeDifferences, kind.ReportedRows, kind.ReportedNodes)
			continue
		}
		if slices.Contains(written, kind.Kind) && (kind.Rows == 0 || kind.Nodes == 0) {
			t.Errorf("%s, the census of %s reads %d rows and %d nodes, want both above zero", after, kind.Kind, kind.Rows, kind.Nodes)
			continue
		}
		t.Logf("%s, the census of %s reads %d rows and %d nodes, zero differences", after, kind.Kind, kind.Rows, kind.Nodes)
	}
	for _, kind := range movedKinds {
		if !read[kind] {
			t.Errorf("%s, the store census read no kind %s", after, kind)
		}
	}
}

// writerAt is the moment of the n-th run of a writer.
func writerAt(n int) time.Time {
	return time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC).Add(time.Duration(n) * time.Minute)
}

// writerNode is the id of the n-th node a writer of a run, a retro or a plan writes.
func writerNode(n int) string { return fmt.Sprintf("0f1e2d3c-0000-4000-8000-%012d", n) }

// The writers of the cases: a person for a priority and its advances, the project's Legion daemon
// for a run and a plan, and the issue each run and plan is part of.
var (
	writerPerson = model.Actor{Kind: "user", ID: "alice", Proven: true}
	writerDaemon = model.Actor{Kind: "session", ID: "legion-daemon:MOVED"}
)

const (
	writerProject = "MOVED"
	writerIssue   = "MOVED-1"
)

// writerIssues writes the project and its issues MOVED-1 through MOVED-<count> straight into their
// tables.
func writerIssues(t *testing.T, database *store.Store, count int) {
	t.Helper()
	for number := 1; number <= count; number++ {
		storesmovetest.Issue(t, database.Pool, writerProject, fmt.Sprintf("%s-%d", writerProject, number), number)
	}
}

// writerPriority creates the priority id last in the one order, as the route creates one.
func writerPriority(ctx context.Context, tx pgx.Tx, id string, at time.Time) error {
	order, err := prioritystore.RankAt(ctx, tx, id, "", "")
	if err != nil {
		return err
	}
	return prioritystore.Create(ctx, tx, id, prioritystore.Attributes{Title: "Goal " + id, Rank: order}, writerPerson, at)
}

// writerPriorities creates each of ids in its own committed transaction.
func writerPriorities(t *testing.T, database *store.Store, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if err := pgx.BeginFunc(context.Background(), database.Pool, func(tx pgx.Tx) error {
			return writerPriority(context.Background(), tx, id, writerAt(0))
		}); err != nil {
			t.Fatalf("create the priority %s: %v", id, err)
		}
	}
}

// numbered is prefix-1 through prefix-<secondAtOnce>: one for each run of a case.
func numbered(prefix string) []string {
	var names []string
	for n := 1; n <= secondAtOnce; n++ {
		names = append(names, fmt.Sprintf("%s-%d", prefix, n))
	}
	return names
}

// stepIdentity is the identity of the run of the planner's step of writerIssue's n-th
// generation, as the daemon names it in each write of the run.
func stepIdentity(n int) workflowstore.StepWrite {
	return workflowstore.StepWrite{
		ID: writerNode(n), Issue: writerIssue, Project: new(writerProject), Task: new("default"),
		Place: new(1), Kind: new(workflowstore.StepKindStep), Role: new("planner"), Generation: new(int64(n)),
	}
}

// retroIdentity is the identity of the implementer's retro of writerIssue's n-th generation.
func retroIdentity(n int) workflowstore.StepWrite {
	return workflowstore.StepWrite{
		ID: writerNode(100 + n), Issue: writerIssue, Project: new(writerProject), Task: new("default"),
		Place: new(0), Kind: new(workflowstore.StepKindRetro), Role: new("implementer"), Generation: new(int64(n)),
	}
}

// putSteps writes each of writes, each in its own committed transaction.
func putSteps(t *testing.T, database *store.Store, writes ...workflowstore.StepWrite) {
	t.Helper()
	for _, write := range writes {
		if err := pgx.BeginFunc(context.Background(), database.Pool, func(tx pgx.Tx) error {
			_, err := workflowstore.PutStep(context.Background(), tx, write, writerDaemon, writerAt(0))
			return err
		}); err != nil {
			t.Fatalf("write the run %s: %v", write.ID, err)
		}
	}
}

// writersOfTheMovedKinds are the writers of the three kinds: each write of a priority
// (prioritystore), an issue's advances, each write of a run and of a plan (workflowstore), and the
// boot's move of each kind (storesmove/copy.go's writeBatch).
func writersOfTheMovedKinds() []writerOfAMovedKind {
	priorityTables := []string{"graph_nodes", "priority_members"}
	writers := []writerOfAMovedKind{{
		name: "a priority's create", kind: prioritystore.KindPriority, tables: priorityTables,
		run: inTransaction(func(ctx context.Context, tx pgx.Tx, n int) error {
			return writerPriority(ctx, tx, fmt.Sprintf("created-%d", n), writerAt(n))
		}),
	}, {
		name: "a priority's retitle", kind: prioritystore.KindPriority, tables: priorityTables,
		ready: func(t *testing.T, database *store.Store) { writerPriorities(t, database, numbered("retitled")...) },
		run: inTransaction(func(ctx context.Context, tx pgx.Tx, n int) error {
			return prioritystore.SetAttributes(ctx, tx, fmt.Sprintf("retitled-%d", n),
				prioritystore.AttributesPatch{Title: new(fmt.Sprintf("Retitled %d", n))}, writerPerson, writerAt(n))
		}),
	}, {
		// Each mover was created after the anchor, so each run moves its own before it.
		name: "a priority's rank move", kind: prioritystore.KindPriority, tables: priorityTables,
		ready: func(t *testing.T, database *store.Store) {
			writerPriorities(t, database, append([]string{"anchor"}, numbered("moved")...)...)
		},
		run: inTransaction(func(ctx context.Context, tx pgx.Tx, n int) error {
			_, err := prioritystore.Move(ctx, tx, fmt.Sprintf("moved-%d", n), "anchor", "", writerPerson, writerAt(n))
			return err
		}),
	}, {
		name: "a priority's delete", kind: prioritystore.KindPriority, tables: priorityTables,
		ready: func(t *testing.T, database *store.Store) { writerPriorities(t, database, numbered("doomed")...) },
		run: inTransaction(func(ctx context.Context, tx pgx.Tx, n int) error {
			return prioritystore.SetState(ctx, tx, fmt.Sprintf("doomed-%d", n), prioritystore.StateGone, writerPerson, writerAt(n))
		}),
	}, {
		name: "an issue's advance", kind: prioritystore.KindPriority, tables: priorityTables,
		ready: func(t *testing.T, database *store.Store) {
			writerIssues(t, database, secondAtOnce)
			writerPriorities(t, database, "advanced")
		},
		run: inTransaction(func(ctx context.Context, tx pgx.Tx, n int) error {
			return prioritystore.Advance(ctx, tx, fmt.Sprintf("%s-%d", writerProject, n), "advanced", writerPerson, writerAt(n))
		}),
	}, {
		name: "an issue's retraction of its advance", kind: prioritystore.KindPriority, tables: priorityTables,
		ready: func(t *testing.T, database *store.Store) {
			writerIssues(t, database, secondAtOnce)
			writerPriorities(t, database, "advanced")
			for n := 1; n <= secondAtOnce; n++ {
				if err := pgx.BeginFunc(context.Background(), database.Pool, func(tx pgx.Tx) error {
					return prioritystore.Advance(context.Background(), tx, fmt.Sprintf("%s-%d", writerProject, n), "advanced", writerPerson, writerAt(0))
				}); err != nil {
					t.Fatalf("advance the priority from %s-%d: %v", writerProject, n, err)
				}
			}
		},
		run: inTransaction(func(ctx context.Context, tx pgx.Tx, n int) error {
			return prioritystore.Retract(ctx, tx, fmt.Sprintf("%s-%d", writerProject, n), "advanced", writerPerson, writerAt(n))
		}),
	}, {
		name: "a run's start", kind: workflowstore.KindStep, tables: []string{"graph_nodes"}, signals: workflowstore.RunsChannel,
		ready: func(t *testing.T, database *store.Store) { writerIssues(t, database, 1) },
		run: inTransaction(func(ctx context.Context, tx pgx.Tx, n int) error {
			write := stepIdentity(n)
			write.StartedAt = new(writerAt(n))
			_, err := workflowstore.PutStep(ctx, tx, write, writerDaemon, writerAt(n))
			return err
		}),
	}, {
		name: "a run's end", kind: workflowstore.KindStep, tables: []string{"graph_nodes"}, signals: workflowstore.RunsChannel,
		ready: func(t *testing.T, database *store.Store) {
			writerIssues(t, database, 1)
			for n := 1; n <= secondAtOnce; n++ {
				write := stepIdentity(n)
				write.StartedAt = new(writerAt(0))
				putSteps(t, database, write)
			}
		},
		run: inTransaction(func(ctx context.Context, tx pgx.Tx, n int) error {
			write := stepIdentity(n)
			write.Result, write.EndedAt = new(workflowstore.ResultPassed), new(writerAt(n))
			_, err := workflowstore.PutStep(ctx, tx, write, writerDaemon, writerAt(n))
			return err
		}),
	}, {
		name: "a retro's rating", kind: workflowstore.KindStep, tables: []string{"graph_nodes"}, signals: workflowstore.RunsChannel,
		ready: func(t *testing.T, database *store.Store) {
			writerIssues(t, database, 1)
			for n := 1; n <= secondAtOnce; n++ {
				write := retroIdentity(n)
				write.Result, write.EndedAt = new(workflowstore.ResultPassed), new(writerAt(0))
				putSteps(t, database, write)
			}
		},
		run: inTransaction(func(ctx context.Context, tx pgx.Tx, n int) error {
			write := retroIdentity(n)
			write.Rating = &workflowstore.StepRating{Rating: 4, Reason: "It held."}
			_, err := workflowstore.PutStep(ctx, tx, write, writerDaemon, writerAt(n))
			return err
		}),
	}, {
		name: "a plan", kind: workflowstore.KindPlan, tables: []string{"graph_nodes"}, signals: workflowstore.PlansChannel,
		ready: func(t *testing.T, database *store.Store) { writerIssues(t, database, 1) },
		run: inTransaction(func(ctx context.Context, tx pgx.Tx, n int) error {
			_, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{
				ID: writerNode(200 + n), Issue: writerIssue, Project: new(writerProject),
				Source: new(workflowstore.PlanSourceDefault), Generation: new(int64(n)),
				Tasks: []workflowstore.PlanTask{{ID: "default", Steps: []string{"planner", "implementer"}}},
			}, writerDaemon, writerAt(n))
			return err
		}),
	}}
	return append(writers, bootMoves()...)
}

// bootMoves are the boot's move of each kind (Move, in batches of 3, storesmove/copy.go's
// writeBatch), each over a database of the release before that holds rows of that kind alone.
// Every batch writes its tuples, their node rows and their rows of stores_moved_seqs in one
// transaction; a failure in the first batch leaves the move with nothing committed.
func bootMoves() []writerOfAMovedKind {
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	tasks := json.RawMessage(`[{"id":"default","steps":[{"role":"planner"},{"role":"implementer"}]}]`)
	move := func(kind string, ready func(t *testing.T, database *store.Store)) writerOfAMovedKind {
		return writerOfAMovedKind{
			name: "the boot's move of " + kind, kind: kind, tables: []string{"graph_nodes", "stores_moved_seqs"}, moves: true,
			ready: ready,
			run: func(ctx context.Context, database *store.Store, _ int) error {
				result, err := Move(ctx, urlOf(database), Options{Batch: 3})
				if err != nil {
					return err
				}
				if !result.Moved || result.Copied == 0 {
					return fmt.Errorf("the move of %s answered %+v, want it moved and some tuples copied", kind, result)
				}
				return nil
			},
		}
	}
	return []writerOfAMovedKind{
		move(prioritystore.KindPriority, func(t *testing.T, database *store.Store) {
			storesmovetest.Issue(t, database.Pool, "MOVEP", "MOVEP-1", 1)
			storesmovetest.CreatePriority(t, database.Pool, "move-goal-1",
				map[string]string{"title": "Move goal one", "owner": "alice", "rank": "a0"}, writerPerson, at)
			storesmovetest.CreatePriority(t, database.Pool, "move-goal-2",
				map[string]string{"title": "Move goal two", "rank": "a1"}, writerPerson, at.Add(time.Minute))
			storesmovetest.Advance(t, database.Pool, "MOVEP-1", "move-goal-1", true, writerPerson, at.Add(2*time.Minute))
		}),
		move(workflowstore.KindStep, func(t *testing.T, database *store.Store) {
			storesmovetest.Issue(t, database.Pool, "MOVES", "MOVES-1", 1)
			storesmovetest.PutNode(t, database.Pool, workflowstore.KindStep, writerNode(301), "MOVES-1", []storesmovetest.Attribute{
				storesmovetest.Text("issue", "MOVES-1"), storesmovetest.Text("project", "MOVES"),
				{Name: "generation", Value: 1, Text: "1"}, storesmovetest.Text("task", "default"),
				{Name: "step", Value: 1, Text: "1"}, storesmovetest.Text("kind", "step"), storesmovetest.Text("role", "planner"),
				storesmovetest.Text("started_at", at.Format(time.RFC3339Nano)),
			}, nil, writerDaemon, at)
		}),
		move(workflowstore.KindPlan, func(t *testing.T, database *store.Store) {
			storesmovetest.Issue(t, database.Pool, "MOVEPL", "MOVEPL-1", 1)
			storesmovetest.PutNode(t, database.Pool, workflowstore.KindPlan, writerNode(302), "MOVEPL-1", []storesmovetest.Attribute{
				storesmovetest.Text("issue", "MOVEPL-1"), storesmovetest.Text("project", "MOVEPL"),
				{Name: "generation", Value: 1, Text: "1"}, storesmovetest.Text("source", "default"),
				storesmovetest.Text("artifact_id", ""), {Name: "version", Value: 0, Text: "0"},
				{Name: "tasks", Value: tasks, Text: string(tasks)},
			}, nil, writerDaemon, at)
		}),
	}
}

// TestEveryWriterOfAMovedKindWritesInOneTransaction is the store move's own failure-injection
// proof that each writer of a priority, a run of a step and a plan writes the store and every
// projection of it in one transaction (writersOfTheMovedKinds). Each case runs its writer over a
// database of its own:
//
//   - with a failure injected right after its store write, an insert into graph_tuples, and with
//     one injected after its projection writes, at the commit of its store write: each run fails
//     on the injected failure, and leaves graph_tuples and every projection the writer writes as
//     they were, row for row, and no workflow signal;
//   - plainly: the run writes the store, a run or a plan signals its channel, and the store
//     census reads no difference between any node row of the three kinds and its tuples;
//   - twice at once, each in its own transaction (every writer but the boot's move, whose two
//     runners at once are their own subtest): both runs commit, and the census reads no difference.
//
// Its control is a writer whose projection write goes through the pool, not the caller's
// transaction: a priority whose node row the pool commits on its own beside the tuples the caller's
// transaction appends. Under each failure the row stands with no tuple behind it, which the check
// must name.
func TestEveryWriterOfAMovedKindWritesInOneTransaction(t *testing.T) {
	t.Parallel()
	for _, writer := range writersOfTheMovedKinds() {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := writer.open(t)
			if writer.ready != nil {
				writer.ready(t, database)
			}
			signals := workflowSignals(t, database)
			for index, failure := range writerFailurePoints {
				if left := writer.failedRunLeft(t, database, signals, failure.point, index+1); len(left) > 0 {
					t.Errorf("%s, with %s injected, left:\n  %s", writer.name, failure.what, strings.Join(left, "\n  "))
				}
			}

			signals()
			before := writerTablesDigest(t, database, []string{"graph_tuples"})
			if err := writer.run(ctx, database, plainRun); err != nil {
				t.Fatalf("%s failed with nothing injected: %v", writer.name, err)
			}
			if after := writerTablesDigest(t, database, []string{"graph_tuples"}); after["graph_tuples"] == before["graph_tuples"] {
				t.Errorf("%s with nothing injected wrote no tuple: graph_tuples stands at %s", writer.name, before["graph_tuples"])
			}
			if writer.signals != "" {
				arrived := signals()
				if !slices.ContainsFunc(arrived, func(signal string) bool { return strings.HasPrefix(signal, writer.signals+":") }) {
					t.Errorf("%s with nothing injected signalled %v, want a signal on %s", writer.name, arrived, writer.signals)
				}
			}
			requireMovedKindsAgree(t, database, "after "+writer.name+" with nothing injected", writer.kind)

			if writer.moves {
				return
			}
			errs := make([]error, 2)
			var wait sync.WaitGroup
			for index, n := range []int{firstAtOnce, secondAtOnce} {
				wait.Go(func() { errs[index] = writer.run(ctx, database, n) })
			}
			wait.Wait()
			for index, err := range errs {
				if err != nil {
					t.Errorf("%s, run %d of two at once, failed: %v", writer.name, index+1, err)
				}
			}
			requireMovedKindsAgree(t, database, "after two runs of "+writer.name+" at once", writer.kind)
		})
	}
	t.Run("two boot's moves at once write each fact once", requireTwoBootMovesAtOnce)
	t.Run("the control: a priority whose node row the pool commits on its own", func(t *testing.T) {
		t.Parallel()
		control := writerOfAMovedKind{
			name: "a priority's create whose node row goes through the pool", kind: prioritystore.KindPriority,
			tables: []string{"graph_nodes", "priority_members"},
			run: func(ctx context.Context, database *store.Store, n int) error {
				id := fmt.Sprintf("pooled-%d", n)
				at := writerAt(n)
				// The node row, the projection, through the pool, which commits it on its own.
				if _, err := database.Pool.Exec(ctx, `
					insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
					values ($1, $2, $1, $3, $4, jsonb_build_object('title', $5::text), $6, $7, $8)
				`, prioritystore.KindPriority, id, prioritystore.VisibilityProject, prioritystore.StateLive, "Goal "+id, at, writerPerson, prioritystore.NoEvent); err != nil {
					return err
				}
				// Its tuples, the store write, in the caller's transaction.
				return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
					return prioritystore.Write(ctx, tx, nil, []prioritystore.Tuple{
						{FromKind: prioritystore.KindPriority, FromID: id, Kind: prioritystore.AttributeVisibility, ToKind: "value",
							ToID: prioritystore.VisibilityProject, At: at, Who: writerPerson, SourceEvent: prioritystore.NoEvent, Asserted: true},
						{FromKind: prioritystore.KindPriority, FromID: id, Kind: prioritystore.AttributeState, ToKind: "value",
							ToID: prioritystore.StateLive, At: at, Who: writerPerson, SourceEvent: prioritystore.NoEvent, Asserted: true},
						{FromKind: prioritystore.KindPriority, FromID: id, Kind: prioritystore.AttributeTitle, ToKind: "value",
							ToID: "Goal " + id, At: at, Who: writerPerson, SourceEvent: prioritystore.NoEvent, Asserted: true},
					})
				})
			},
		}
		database := control.open(t)
		signals := workflowSignals(t, database)
		for index, failure := range writerFailurePoints {
			left := control.failedRunLeft(t, database, signals, failure.point, index+1)
			if len(left) == 0 {
				t.Errorf("%s, with %s injected, passes the check, so the check cannot tell a projection written outside the store's transaction",
					control.name, failure.what)
				continue
			}
			t.Logf("%s, with %s injected, fails the check, as the control must:\n  %s", control.name, failure.what, strings.Join(left, "\n  "))
		}
	})
}

// requireTwoBootMovesAtOnce runs two boot's moves at once over one database of the release before
// that holds rows of all three kinds (storesmovetest.Write), holding the first runner on the
// stores-moved advisory lock (Options.HoldFile) until the second waits on it in pg_locks. Exactly
// one runner moves the stores and the other finds them moved and writes nothing, no fact of a
// priority, a run, a plan or an advances relation is written twice, and the store census reads no
// difference in any of the three kinds.
func requireTwoBootMovesAtOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	storesmovetest.Write(t, database.Pool)
	hold := filepath.Join(t.TempDir(), "release")
	type outcome struct {
		result *Result
		err    error
	}
	first := make(chan outcome, 1)
	go func() {
		result, err := Move(ctx, urlOf(database), Options{Batch: 3, HoldFile: hold})
		first <- outcome{result, err}
	}()
	waitForAdvisoryLock(t, database, true)
	second := make(chan outcome, 1)
	go func() {
		result, err := Move(ctx, urlOf(database), Options{Batch: 3})
		second <- outcome{result, err}
	}()
	waitForAdvisoryLock(t, database, false)
	if err := os.WriteFile(hold, nil, 0o600); err != nil {
		t.Fatalf("release the first move: %v", err)
	}
	one, two := <-first, <-second
	if one.err != nil || two.err != nil {
		t.Fatalf("two moves at once failed: the first %v, the second %v", one.err, two.err)
	}
	if !one.result.Moved || one.result.Copied == 0 {
		t.Errorf("the first move answered %+v, want it to have moved the stores", one.result)
	}
	if two.result.Moved || two.result.Copied != 0 || two.result.SwapCopied != 0 {
		t.Errorf("the second move answered %+v, want it to have moved nothing once the first released stores-moved", two.result)
	}
	if duplicates := count(t, database.Pool, `
		select count(*) from (
			select from_kind, from_id, kind, to_kind, to_id, at, asserted
			from graph_tuples
			where from_kind in ('priority', 'step', 'plan') or (from_kind = 'issue' and kind = 'advances')
			group by from_kind, from_id, kind, to_kind, to_id, at, asserted
			having count(*) > 1
		) duplicated`); duplicates != 0 {
		t.Errorf("two moves at once wrote %d facts of a priority, a run, a plan or an advances relation twice, want none", duplicates)
	}
	requireMovedKindsAgree(t, database, "after two moves at once", movedKinds...)
}

// waitForAdvisoryLock waits until stores-moved is held (granted) or waited on (not granted).
func waitForAdvisoryLock(t *testing.T, database *store.Store, granted bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		if count(t, database.Pool, `
			select count(*) from pg_locks
			where locktype = 'advisory' and granted = $1 and objid = hashtext($2)`, granted, lockName) > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("stores-moved was not %s within 15s", map[bool]string{true: "held", false: "waited on"}[granted])
		}
		time.Sleep(20 * time.Millisecond)
	}
}
