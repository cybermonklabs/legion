//go:build testhooks

package dependencies_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const (
	witnessedPlan     = "7b0f7a43-3c0c-4f0f-8c55-1f2a4e6f9a10"
	witnessedDocument = "0f0f3f0e-6a55-4b7e-9d0b-54a1d1f0a3c2"
)

type treeLock struct {
	root   string
	shared bool
}

func (lock treeLock) String() string {
	if lock.shared {
		return "shared " + lock.root
	}
	return "exclusive " + lock.root
}

func (lock treeLock) take(ctx context.Context, tx pgx.Tx) error {
	mode := ""
	if lock.shared {
		mode = "_shared"
	}
	_, err := tx.Exec(ctx, `select pg_advisory_xact_lock`+mode+`(x'54524545'::int, hashtext($1))`, lock.root)
	return err
}

func exclusive(root string) treeLock { return treeLock{root: root} }

func shared(root string) treeLock { return treeLock{root: root, shared: true} }

type graphWrite func(ctx context.Context, tx pgx.Tx) error

func statement(query string, args ...any) graphWrite {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, query, args...)
		return err
	}
}

func storesPlan(issue, id string, version int, tasks ...workflowstore.PlanTask) graphWrite {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{
			ID: id, Issue: issue, Project: new("WIT"), Generation: new(int64(1)), Source: new(workflowstore.PlanSourceOwner),
			Document: workflowstore.PlanDocument{ArtifactID: witnessedDocument, Version: version}, Tasks: tasks,
		}, model.Actor{Kind: "session", ID: "legion-daemon:WIT"}, time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC))
		return err
	}
}

func insertsIssue(number int, parent any) graphWrite {
	return statement(`insert into issues (key, project_key, number, title, status, created_by, rank, parent_key)
		values ($1, 'WIT', $2, 'New', 'todo', '{"kind":"user","id":"alice"}', $3, $4)`,
		fmt.Sprintf("WIT-%d", number), number, fmt.Sprintf("Z%d", number), parent)
}

func links(issue, target string) graphWrite {
	return statement(`insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, issue, target)
}

func advances(issue string) graphWrite {
	return statement(`insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('issue', $1, 'advances', 'priority', 'p-01', now(), '{"kind":"user","id":"alice"}', 0)`, issue)
}

func inSavepoint(write graphWrite) graphWrite {
	return func(ctx context.Context, tx pgx.Tx) error {
		return pgx.BeginFunc(ctx, tx, func(tx pgx.Tx) error { return write(ctx, tx) })
	}
}

func inOrder(writes ...graphWrite) graphWrite {
	return func(ctx context.Context, tx pgx.Tx) error {
		for _, write := range writes {
			if err := write(ctx, tx); err != nil {
				return err
			}
		}
		return nil
	}
}

func witnessDatabase(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	apitest.SeedExec(t, database, "the project", `insert into projects (key, name, default_assignee) values ('WIT', 'Witness', 'alice')`)
	for number, row := range []struct{ parent, status any }{
		{nil, "todo"}, {"WIT-1", "todo"}, {nil, "todo"}, {"WIT-3", "todo"}, {nil, "todo"}, {"WIT-5", "todo"}, {"WIT-1", "done"},
	} {
		apitest.SeedExec(t, database, "an issue", `insert into issues (key, project_key, number, title, status, created_by, rank, parent_key, closed_at)
			values ('WIT-' || $1::int, 'WIT', $1, 'Seeded', $3, '{"kind":"user","id":"alice"}', 'Z' || $1::int, $2, case when $3 = 'done' then now() end)`,
			number+1, row.parent, row.status)
	}
	apitest.SeedExec(t, database, "a link", `insert into issue_links (issue_key, kind, target_key) values ('WIT-6', 'blocked_by', 'WIT-4')`)
	apitest.SeedExec(t, database, "the components", `insert into issue_components (issue_key, mode, project_key) values ('WIT-7', 'explicit', 'WIT')`)
	apitest.SeedExec(t, database, "a component", `insert into issue_component_members (issue_key, project_key, component_id) values ('WIT-7', 'WIT', 'server')`)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		return storesPlan("WIT-2", witnessedPlan, 1, workflowstore.PlanTask{ID: "work", Role: "implementer"}, workflowstore.PlanTask{ID: "check", Role: "tester"})(t.Context(), tx)
	}); err != nil {
		t.Fatalf("store the plan of WIT-2: %v", err)
	}
	apitest.InstallDependencyWitness(t, database)
	return database
}

func writeUnder(t *testing.T, database *store.Store, write graphWrite, locks ...graphWrite) error {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := inOrder(locks...)(ctx, tx); err != nil {
		t.Fatalf("take the locks: %v", err)
	}
	return write(ctx, tx)
}

func requireWitnessed(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("the write answered %v, want %q", err, want)
	}
}

var witnessedWrites = []struct {
	name, row string
	write     graphWrite
	locks     []treeLock
}{
	{
		"a move to another tree", "issues of WIT-2", statement(`update issues set parent_key = 'WIT-4' where key = 'WIT-2'`),
		[]treeLock{exclusive("WIT-1"), exclusive("WIT-3")},
	},
	{
		"a root moved under a parent", "issues of WIT-5", statement(`update issues set parent_key = 'WIT-4' where key = 'WIT-5'`),
		[]treeLock{exclusive("WIT-5"), exclusive("WIT-3")},
	},
	{
		"an unlink", "issues of WIT-2", statement(`update issues set parent_key = null where key = 'WIT-2'`),
		[]treeLock{exclusive("WIT-1"), exclusive("WIT-2")},
	},
	{
		"an own priority", "issues of WIT-2", statement(`update issues set priority = 1 where key = 'WIT-2'`),
		[]treeLock{exclusive("WIT-1")},
	},
	{
		"a close", "issues of WIT-2", statement(`update issues set status = 'done', closed_at = now() where key = 'WIT-2'`),
		[]treeLock{exclusive("WIT-1")},
	},
	{
		"a reopen", "issues of WIT-7", statement(`update issues set status = 'todo', closed_at = null where key = 'WIT-7'`),
		[]treeLock{exclusive("WIT-1")},
	},
	{
		"an added link", "issue_links of WIT-2", links("WIT-2", "WIT-4"),
		[]treeLock{exclusive("WIT-1")},
	},
	{
		"a removed link", "issue_links of WIT-6", statement(`delete from issue_links where issue_key = 'WIT-6'`),
		[]treeLock{exclusive("WIT-5")},
	},
	{
		"an issue inserted under a parent", "issues of WIT-8", insertsIssue(8, "WIT-2"),
		[]treeLock{shared("WIT-1")},
	},
	{
		"a link of an issue inserted with no parent", "issue_links of WIT-8",
		inOrder(inSavepoint(insertsIssue(8, nil)), links("WIT-8", "WIT-4")),
		[]treeLock{shared("WIT-3")},
	},
	{
		"a repository", "issues of WIT-2", statement(`update issues set repo = 'acme/widgets' where key = 'WIT-2'`),
		[]treeLock{exclusive("WIT-1")},
	},
	{
		"components", "issue_components of WIT-2", statement(`insert into issue_components (issue_key, mode, reason) values ('WIT-2', 'none', 'None.')`),
		[]treeLock{exclusive("WIT-1")},
	},
	{
		"a component", "issue_component_members of WIT-7", statement(`delete from issue_component_members where issue_key = 'WIT-7'`),
		[]treeLock{exclusive("WIT-1")},
	},
	{
		"advances", "priority_tuples of WIT-2", advances("WIT-2"),
		[]treeLock{exclusive("WIT-1")},
	},
	{
		"a first plan", "workflow_nodes of WIT-4", storesPlan("WIT-4", uuid.NewString(), 1, workflowstore.PlanTask{ID: "work", Role: "implementer"}),
		[]treeLock{exclusive("WIT-3")},
	},
	{
		"a plan whose task gains a need", "workflow_nodes of WIT-2",
		storesPlan("WIT-2", witnessedPlan, 2, workflowstore.PlanTask{ID: "work", Role: "implementer"}, workflowstore.PlanTask{ID: "check", Role: "tester", Needs: &[]string{"work"}}),
		[]treeLock{exclusive("WIT-1")},
	},
	{
		"a plan that loses a task", "workflow_nodes of WIT-2",
		storesPlan("WIT-2", witnessedPlan, 2, workflowstore.PlanTask{ID: "work", Role: "implementer"}),
		[]treeLock{exclusive("WIT-1")},
	},
}

func TestTheWitnessWantsTheTreesOfAWrite(t *testing.T) {
	t.Parallel()
	database := witnessDatabase(t)
	hold := func(locks []treeLock) []graphWrite {
		var held []graphWrite
		for _, lock := range locks {
			held = append(held, lock.take)
		}
		return held
	}
	for _, write := range witnessedWrites {
		t.Run(write.name, func(t *testing.T) {
			if err := writeUnder(t, database, write.write, hold(write.locks)...); err != nil {
				t.Errorf("under %v: %v", write.locks, err)
			}
			for i, lock := range write.locks {
				want := fmt.Sprintf("dependency witness: %s changed without the %s dependency-tree lock of %s", write.row, strings.Fields(lock.String())[0], lock.root)
				requireWitnessed(t, writeUnder(t, database, write.write, hold(slices.Delete(slices.Clone(write.locks), i, i+1))...), want)
				if lock.shared {
					continue
				}
				weaker := slices.Clone(write.locks)
				weaker[i].shared = true
				requireWitnessed(t, writeUnder(t, database, write.write, hold(weaker)...), want)
			}
		})
	}
}

func TestTheWitnessWantsTheParentsTreeExclusiveForALinkOfANewIssue(t *testing.T) {
	t.Parallel()
	database := witnessDatabase(t)
	write := inOrder(inSavepoint(insertsIssue(8, "WIT-2")), links("WIT-8", "WIT-4"))
	requireWitnessed(t, writeUnder(t, database, write, shared("WIT-1").take),
		"dependency witness: issue_links of WIT-8 changed without the exclusive dependency-tree lock of WIT-1")
	if err := writeUnder(t, database, write, exclusive("WIT-1").take); err != nil {
		t.Error(err)
	}
}

func TestTheWitnessLeavesAWriteThatChangesNoGraphAlone(t *testing.T) {
	t.Parallel()
	database := witnessDatabase(t)
	for _, write := range []struct {
		name  string
		write graphWrite
	}{
		{"an issue inserted with no parent", insertsIssue(8, nil)},
		{"a title", statement(`update issues set title = 'Another' where key = 'WIT-2'`)},
		{"a move between two open statuses", statement(`update issues set status = 'in_progress' where key = 'WIT-2'`)},
		{"the time of a close", statement(`update issues set closed_at = now() + interval '1 second' where key = 'WIT-7'`)},
		{"the fields of an issue inserted with no parent", inOrder(insertsIssue(8, nil), advances("WIT-8"),
			statement(`update issues set repo = 'acme/widgets' where key = 'WIT-8'`),
			statement(`insert into issue_components (issue_key, mode, reason) values ('WIT-8', 'none', 'None.')`))},
		{"the same parent", statement(`update issues set parent_key = 'WIT-1' where key = 'WIT-2'`)},
		{"the text of a task", storesPlan("WIT-2", witnessedPlan, 2,
			workflowstore.PlanTask{ID: "work", Role: "implementer", Text: "Another text."}, workflowstore.PlanTask{ID: "check", Role: "tester"})},
		{"a plan of steps", storesPlan("WIT-4", uuid.NewString(), 1, workflowstore.PlanTask{ID: "work", Steps: []string{"implementer", "tester"}})},
	} {
		t.Run(write.name, func(t *testing.T) {
			if err := writeUnder(t, database, write.write); err != nil {
				t.Error(err)
			}
		})
	}
}
