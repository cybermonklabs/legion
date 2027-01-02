package main

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

//nolint:paralleltest // its drain's 100 ms bound is time the load of tests running beside it could use up.
func TestBackgroundCountsAndDrainsWorkflowFactsWithoutAnEvent(t *testing.T) {
	c := openBackgroundCopy(t)
	ctx := context.Background()
	c.documents(t, "WF", 1)
	c.exec(t, `insert into issues (key, project_key, number, title, status, created_by, rank)
		select 'WF-' || n, 'WF', n, 'workflow debt', 'triage', '{"kind":"user","id":"alice"}'::jsonb, 'm'
		from generate_series(2, 4) n`)
	c.exec(t, `insert into issue_facts (project_key, issue_key) values ('WF', 'WF-1'), ('WF', 'WF-2'), ('WF', 'WF-3')`)
	c.exec(t, `insert into issue_facts_cursor (name, position) values ('events', (select coalesce(max(id), 0) from events))
		on conflict (name) do update set position = excluded.position`)
	plan := func(issue string) {
		t.Helper()
		write := workflowstore.PlanWrite{ID: uuid.NewString(), Issue: issue, Project: new("WF"), Generation: new(int64(1)),
			Source: new(workflowstore.PlanSourceDefault), Tasks: []workflowstore.PlanTask{{ID: "work", Steps: []string{"implementer", "reviewer"}}}}
		if err := pgx.BeginFunc(ctx, c.database.Pool, func(tx pgx.Tx) error {
			_, _, err := workflowstore.PutPlan(ctx, tx, write, model.Actor{Kind: "session", ID: "legion-daemon:WF"}, time.Now())
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	run := func(issue string) {
		t.Helper()
		write := workflowstore.StepWrite{ID: uuid.NewString(), Issue: issue, Project: new("WF"), Task: new("work"), Place: new(1),
			Kind: new(workflowstore.StepKindStep), Role: new("implementer"), Generation: new(int64(1))}
		if err := pgx.BeginFunc(ctx, c.database.Pool, func(tx pgx.Tx) error {
			_, _, err := workflowstore.PutStep(ctx, tx, write, model.Actor{Kind: "session", ID: "legion-daemon:WF"}, time.Now())
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	plan("WF-1")
	run("WF-1")
	run("WF-2")
	plan("WF-3")
	plan("WF-4")

	_, loops := c.run(t, backgroundPhaseHeld, "1")
	if got := loops["Legion facts"].Owed; got != 3 {
		t.Fatalf("Legion facts owes %d after plan/run writes with no event, want 3 stored issues: WF-1 once for both kinds, WF-2 for its run, WF-3 for its plan, and no stored WF-4 row", got)
	}
	c.exec(t, `insert into events (issue_key, seq, type, actor, payload, notify)
		values ('WF-1', 1, 'loadtest.fixture', '{}'::jsonb, '{}'::jsonb, false),
		       ('WF-1', 2, 'loadtest.fixture', '{}'::jsonb, '{}'::jsonb, false)`)
	file, loops := c.run(t, backgroundPhaseHeld, "1")
	loop := loops["Legion facts"]
	if loop.Owed != 5 || len(loop.Parts) != 2 || loop.Parts[0].Name != "events" || loop.Parts[0].Owed != 2 ||
		loop.Parts[1].Name != "workflow" || loop.Parts[1].Owed != 3 {
		t.Fatalf("Legion facts records %+v, want 2 pending event rows and 3 workflow-stale issues as 5 input debts, not 5 distinct recomputations", loop)
	}
	base := backgroundFile{Phase: backgroundPhaseStart, Multiple: 1, Loops: file.Loops}
	var md strings.Builder
	renderPrewindowMarkdown(&md, reportBackground{Start: &file, Prewindow: &reportPrewindow{Multiple: 1, Base: &base, Before: &file, Held: &file}})
	for _, want := range []string{"| Legion facts | events | events | 2 | 2 | 2 | 2 | — |", "| Legion facts | workflow | issues | 3 | 3 | 3 | 3 | — |"} {
		if !strings.Contains(md.String(), want) {
			t.Errorf("the phase report lacks the separate debt counts %q:\n%s", want, md.String())
		}
	}

	conn := openBackgroundConn(t, c)
	def := loopDef(t, "Legion facts")
	drain := *def.drain
	drain.bound = 100 * time.Millisecond
	def.drain = &drain
	read := func(context.Context, string) (int, error) {
		t.Fatal("workflow facts drain reads no document")
		return 0, nil
	}
	seen := seesAllBut(new(atomic.Int64))
	wait := func(ctx context.Context, d time.Duration) bool {
		return sleepUntil(ctx, time.Now().Add(d))
	}
	c.exec(t, `update issue_facts_cursor set position = (select max(id) from events) where name = 'events'`)
	drained, err := drainPhaseLoops(ctx, conn, c.js, []backgroundLoopDef{def}, time.Second, 10*time.Millisecond, read, seen, wait)
	if err == nil || !strings.Contains(err.Error(), "Legion facts (3 input debts left") || len(drained) != 1 || drained[0].OwedAtStart != 3 {
		t.Fatalf("step 1 after the event cursor caught up answered %+v, %v, want a stop naming Legion facts' 3 workflow debts", drained, err)
	}
	acknowledge := func(keys ...string) {
		t.Helper()
		c.exec(t, `update issue_facts fact set plan_tuples = `+workflowstore.PlanTuplesOf("fact.issue_key")+`,
			run_tuples = `+workflowstore.RunTuplesOf("fact.issue_key")+` where fact.issue_key = any($1::text[])`, keys)
	}
	acknowledge("WF-1", "WF-2")
	_, loops = c.run(t, backgroundPhaseHeld, "1")
	if got := loops["Legion facts"].Owed; got != 1 {
		t.Fatalf("Legion facts owes %d after two stored rows record current tuple counts, want WF-3's plan alone", got)
	}
	drained, err = drainPhaseLoops(ctx, conn, c.js, []backgroundLoopDef{def}, time.Second, 10*time.Millisecond, read, seen,
		func(context.Context, time.Duration) bool { acknowledge("WF-3"); return true })
	if err != nil || len(drained) != 1 || drained[0].OwedAtStart != 1 || drained[0].Left != 0 {
		t.Fatalf("step 1 after the server's stored tuple counters catch up answered %+v, %v, want 1 workflow debt drained", drained, err)
	}
	_, loops = c.run(t, backgroundPhaseHeld, "1")
	if got := loops["Legion facts"].Owed; got != 0 {
		t.Fatalf("Legion facts owes %d after every stored counter caught up, want 0", got)
	}
}
