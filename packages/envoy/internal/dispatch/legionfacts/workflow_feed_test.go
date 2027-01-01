package legionfacts

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion/legiontest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// workflowFeedMark is the key the workflow feed's checks notify on workflowstore.PlansChannel
// after a plan or run write commits (delivered). It names no issue, so a pass that takes it
// computes nothing for it.
const workflowFeedMark = "NO-ISSUE-0"

// workflowFeed is the consumer's Deps.Workflow as the server wires it: ListenForWorkflow on a
// listener hub of its own over the history's database (pglisten.Hub), once its LISTEN holds, and
// stop, which takes the hub's connection away for good, as a process whose listener is down has
// none.
func workflowFeed(t *testing.T, c *consumer) (*WorkflowSignals, func()) {
	t.Helper()
	hub := &pglisten.Hub{Owner: "legionfacts workflow feed test", Dial: c.database.Pool.Listener}
	feed := ListenForWorkflow(hub)
	connected := make(chan struct{})
	hub.OnConnected(sync.OnceFunc(func() { close(connected) }))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		hub.Run(ctx)
	}()
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			cancel()
			testwait.Receive(t, "the workflow feed's hub to stop", done)
		})
	}
	t.Cleanup(stop)
	testwait.Receive(t, "the LISTEN of the workflow feed", connected)
	return feed, stop
}

// delivered notifies workflowFeedMark on workflowstore.PlansChannel and waits until the feed
// holds it, and answers the signals the feed holds then. Postgres delivers the notifications of
// different transactions in the order the transactions committed, whatever their channels, so
// every notification of a plan or run write that committed before the mark has reached the feed
// by then: a signal it lacks is one no notification it listens for carried. The mark goes on the
// plans' channel whichever channel the write signalled, so a feed that does not listen on the
// runs' channel lacks the signal of a run write rather than waiting for a mark it never hears.
func delivered(t *testing.T, c *consumer, feed *WorkflowSignals) map[string]bool {
	t.Helper()
	c.exec(t, "notify the mark on the plans' channel", `select pg_notify($1, $2)`, workflowstore.PlansChannel, workflowFeedMark)
	return testwait.Until(t, "the mark notified after the write to reach the workflow feed", func() (map[string]bool, bool) {
		feed.mu.Lock()
		defer feed.mu.Unlock()
		held := maps.Clone(feed.signals)
		return held, held[workflowFeedMark]
	})
}

// signalledIssues is what delivered answers, and the issues it stands for.
func signalledIssues(t *testing.T, c *consumer, feed *WorkflowSignals) (held, issues []string) {
	t.Helper()
	held = slices.Sorted(maps.Keys(delivered(t, c, feed)))
	issues, err := workflowstore.IssuesOfSignals(t.Context(), c.database.Pool, held)
	if err != nil {
		t.Fatalf("read the issues of the signals %v: %v", held, err)
	}
	return held, issues
}

// requireSignalled requires the feed to hold a signal that stands for the issue, and not its key,
// once the write that came before it committed, and the loop's wake to be set.
func requireSignalled(t *testing.T, c *consumer, feed *WorkflowSignals, issue, when string) {
	t.Helper()
	held, issues := signalledIssues(t, c, feed)
	if !slices.Contains(issues, issue) || slices.Contains(held, issue) {
		t.Errorf("%s, the workflow feed holds %v, which stand for %v, want a number that stands for %s", when, held, issues, issue)
	}
	select {
	case <-feed.wakes():
	default:
		t.Errorf("%s, the loop's wake is empty", when)
	}
}

func TestAPageTakesTheSignalsOfBothBuilds(t *testing.T) {
	t.Parallel()
	run := newConsumer(t, 1)
	project := run.fixture.Project
	numbered, keyed := project+"-900", project+"-901"
	run.exec(t, "write two issues", `
		insert into issues (key, project_key, number, title, rank, created_by)
		values ($1, $3, 900, 'Signalled by a number', '00000900', '{"kind":"system","id":"test"}'),
			($2, $3, 901, 'Signalled by its key', '00000901', '{"kind":"system","id":"test"}')
	`, numbered, keyed, project)
	feed, _ := workflowFeed(t, run)
	writePlan(t, run, ownerPlan(run, numbered, 1, "implementer"), run.at)
	requireSignalled(t, run, feed, numbered, "after the plan write")
	run.exec(t, "signal as the build before does", `select pg_notify($1, $2), pg_notify($1, '9000000000000')`, workflowstore.RunsChannel, keyed)
	delivered(t, run, feed)
	touched, err := workflowIssues(t.Context(), run.database.Pool, workflowWork{signals: feed.take().signals}, nil)
	if err != nil {
		t.Fatalf("read the issues of the signals: %v", err)
	}
	var issues []string
	for _, touch := range touched {
		if touch.project != project {
			t.Errorf("the signals touch %s of %s, want an issue of %s", touch.issue, touch.project, project)
		}
		issues = append(issues, touch.issue)
	}
	slices.Sort(issues)
	if !slices.Equal(issues, []string{numbered, keyed}) {
		t.Errorf("a number, a key and a number with no row touch %v, want %s and %s", issues, numbered, keyed)
	}
}

// owesCompare is whether the feed owes the next pass the compare of every stored row's
// plan_tuples and run_tuples with their counts now.
func owesCompare(feed *WorkflowSignals) bool {
	feed.mu.Lock()
	defer feed.mu.Unlock()
	return feed.compare
}

// storedComputation is the issue's stored row, which it requires to equal the computation of the
// issue at the consumer's clock, every field of it, and to count the tuples its plans and its runs
// hold now.
func storedComputation(t *testing.T, c *consumer, issue, when string) Row {
	t.Helper()
	row, has := c.rows(t)[issue]
	if !has {
		t.Fatalf("%s, %s has no stored row", when, issue)
	}
	computed, _, err := computeKeys(t.Context(), c.database.Pool, c.fixture.Project, []string{issue}, nil, c.at, nil)
	if err != nil || len(computed) != 1 {
		t.Fatalf("%s, compute %s: %d rows, %v", when, issue, len(computed), err)
	}
	want := computed[0]
	want.UpdatedAt = row.UpdatedAt
	if difference := rowDifference(row, want); difference != "" {
		t.Errorf("%s, %s's stored row is not the computation of its inputs now: %s", when, issue, difference)
	}
	if count := heldTuples(t, c, workflowstore.KindPlan, issue); row.PlanTuples != count {
		t.Errorf("%s, %s's stored row counts %d tuples of its plans, and its plans hold %d", when, issue, row.PlanTuples, count)
	}
	if count := heldTuples(t, c, workflowstore.KindStep, issue); row.RunTuples != count {
		t.Errorf("%s, %s's stored row counts %d tuples of its runs, and its runs hold %d", when, issue, row.RunTuples, count)
	}
	return row
}

// ownerPlan is the plan of the issue's run of generation as the Legion daemon writes it when the
// issue's owner gave one: the owner's plan, version 1 of its document, with one task of steps.
func ownerPlan(c *consumer, issue string, generation int64, steps ...string) workflowstore.PlanWrite {
	return workflowstore.PlanWrite{
		ID: uuid.NewString(), Issue: issue, Project: &c.fixture.Project, Generation: new(generation),
		Source:   new(workflowstore.PlanSourceOwner),
		Document: workflowstore.PlanDocument{ArtifactID: uuid.NewString(), Version: 1},
		Tasks:    []workflowstore.PlanTask{{ID: "work", Steps: steps}},
	}
}

// writePlan writes the plan as the Legion daemon writes it (workflowstore.PutPlan), at the moment
// given, in a transaction of its own.
func writePlan(t *testing.T, c *consumer, write workflowstore.PlanWrite, at time.Time) {
	t.Helper()
	daemon := model.Actor{Kind: "session", ID: "legion-daemon:" + c.fixture.Project}
	if err := pgx.BeginFunc(t.Context(), c.database.Pool, func(tx pgx.Tx) error {
		_, _, err := workflowstore.PutPlan(t.Context(), tx, write, daemon, at)
		return err
	}); err != nil {
		t.Fatalf("write version %d of the plan of run %d of %s: %v", write.Document.Version, *write.Generation, write.Issue, err)
	}
}

// planStep is the identity of a new run of the step at place of the task `work` of ownerPlan's
// run of generation 1 of the issue, a step of role, as the Legion daemon names it in each write
// of the run: its id, its issue and project, and the task, place, kind, role and generation that
// the first write of a run names.
func planStep(c *consumer, issue string, place int, role string) workflowstore.StepWrite {
	return workflowstore.StepWrite{
		ID: uuid.NewString(), Issue: issue, Project: &c.fixture.Project, Task: new("work"), Place: new(place),
		Kind: new(workflowstore.StepKindStep), Role: new(role), Generation: new(int64(1)),
	}
}

// writeRun writes the run as the Legion daemon writes it (workflowstore.PutStep), at the moment
// given, in a transaction of its own.
func writeRun(t *testing.T, c *consumer, write workflowstore.StepWrite, at time.Time) {
	t.Helper()
	daemon := model.Actor{Kind: "session", ID: "legion-daemon:" + c.fixture.Project}
	if err := pgx.BeginFunc(t.Context(), c.database.Pool, func(tx pgx.Tx) error {
		_, _, err := workflowstore.PutStep(t.Context(), tx, write, daemon, at)
		return err
	}); err != nil {
		t.Fatalf("write run %s of the %s step of %s: %v", write.ID, *write.Role, write.Issue, err)
	}
}

// heldTuples is how many tuples the issue's nodes of kind hold, plans or runs, every value tuple
// and relation from a node of that kind that is part of the issue, read with a statement of this
// test's own.
func heldTuples(t *testing.T, c *consumer, kind, issue string) int64 {
	t.Helper()
	var count int64
	if err := c.database.Pool.QueryRow(t.Context(), `
		select count(*) from workflow_tuples
		where from_kind = $2 and from_id in (
			select from_id from workflow_tuples where to_kind = 'issue' and to_id = $1 and kind = 'part_of')
	`, issue, kind).Scan(&count); err != nil {
		t.Fatalf("count the tuples of the %s nodes of %s: %v", kind, issue, err)
	}
	return count
}

// TestAPlanWriteRecomputesItsIssuesRowAndALostSignalIsFoundLater: a plan write moves the stored
// row of its issue by its signal alone, with no event and no observation of it, as a store write
// with no route around it, or a Dispatch of the release before, makes it, and a plan write whose
// signal no listener heard is found when the consumer starts again (check k36).
//
// The issue is one the sampler never saw, closed six hours after its implementer's first event,
// with that implementer's `implement` handoff at hour 2 and a `needs_review` at hour 4. With no
// plan it reads the default steps: the handoff starts testing, and the status names reviewing. Its
// first plan, of the steps `implementer reviewer acceptance:owner`, is written at hour 3 through
// the store alone (workflowstore.PutPlan), as a Dispatch of the release before writes it, so no
// event follows: the handoff, which falls before every plan, reads that first run's plan and
// starts reviewing. The consumer's listener hears the write's signal, and its next pass computes
// the issue again, so its row's hours by phase follow the plan, and its plan_tuples counts the
// plan's tuples.
//
// The listener then goes down, and a second run's plan, of the steps `implementer
// acceptance:owner`, is written at hour 3.5: `needs_review` at hour 4 reads it and names
// accepting. Its signal reaches no one. When the consumer starts again its first pass compares
// each stored row's plan_tuples with the count now, finds the issue, and computes it, so the row
// follows the second plan. Version 2 of the second plan's document, written at hour 3.75 with the
// same steps, moves no hour and still raises the count: the pass its signal wakes writes the row's
// count alone. A pass after that finds no issue whose count differs, and writes nothing. Each
// stored row is compared with the computation of the issue at that moment, and the run logs the
// row's hours by phase before and after each write.
func TestAPlanWriteRecomputesItsIssuesRowAndALostSignalIsFoundLater(t *testing.T) {
	t.Parallel()
	run := newConsumer(t, 1)
	project := run.fixture.Project
	issue := project + "-900"
	start := run.at.Add(-24 * time.Hour)
	hour := func(hours float64) time.Time { return start.Add(time.Duration(hours * float64(time.Hour))) }
	run.exec(t, "write the issue "+issue, `
		insert into issues (key, project_key, number, title, status, rank, created_by, created_at, closed_at)
		values ($1, $2, 900, 'An issue its plans order', 'done', '00000900', '{"kind":"system","id":"test"}', $3, $4)
	`, issue, project, hour(-1), hour(6))
	run.writeEvent(t, issue, "implementer", "comment.created", `{}`, hour(0))
	run.exec(t, "write the implement handoff of "+issue, `
		insert into handoffs (issue_key, phase, version, body, author, created_at)
		values ($1, 'implement', 1, '{}', $2::jsonb, $3)
	`, issue, legiontest.SessionActor("implementer", issue), hour(2))
	run.writeEventAs(t, issue, `{"kind":"user","id":"alice"}`, "issue.updated", `{"status":"needs_review"}`, hour(4))

	// recomputed requires a pass to have changed the issue's row, and its hours by phase to have
	// moved from before's where moves says so and to stand where they stood otherwise.
	recomputed := func(when string, changed []string, before, after Row, moves bool) {
		t.Helper()
		if !slices.Contains(changed, issue) {
			t.Errorf("%s, the pass changed %v, not %s's row", when, changed, issue)
		}
		if moved := !maps.Equal(after.PhaseHours, before.PhaseHours); moved != moves {
			t.Errorf("%s, %s's hours by phase moved from %v to %v: %t, want %t", when, issue, before.PhaseHours, after.PhaseHours, moved, moves)
		}
	}

	feed, stop := workflowFeed(t, run)
	run.deps.Workflow = feed
	run.pass(t)
	if owesCompare(feed) {
		t.Fatal("the first pass left the compare the feed owes at the consumer's start, so the pass after the plan write would compare as well")
	}
	select {
	case <-feed.wakes():
	default:
	}
	defaults := storedComputation(t, run, issue, "before the first plan write")
	if defaults.PlanTuples != 0 {
		t.Fatalf("%s's row counts %d tuples of its plans before any plan was written", issue, defaults.PlanTuples)
	}
	t.Logf("before the first plan write, %s's row reads the default steps: %v (plan_tuples %d)", issue, defaults.PhaseHours, defaults.PlanTuples)

	writePlan(t, run, ownerPlan(run, issue, 1, "implementer", "reviewer", "acceptance:owner"), hour(3))
	requireSignalled(t, run, feed, issue, "after the first plan write")
	run.at = run.at.Add(time.Minute)
	changed := run.pass(t)
	planned := storedComputation(t, run, issue, "after the first plan write")
	recomputed("after the first plan write", changed, defaults, planned, true)
	t.Logf("after the first plan write, the pass changed %v, and %s's row reads %v (plan_tuples %d)", changed, issue, planned.PhaseHours, planned.PlanTuples)

	stop()
	second := ownerPlan(run, issue, 2, "implementer", "acceptance:owner")
	writePlan(t, run, second, hour(3.5))
	if missed := heldTuples(t, run, workflowstore.KindPlan, issue); missed == planned.PlanTuples {
		t.Fatalf("the second plan write left %s's plans at %d tuples, the count its row holds", issue, missed)
	}
	t.Logf("with the listener down, the second plan write leaves %s's row reading %v (plan_tuples %d, its plans hold %d)",
		issue, planned.PhaseHours, planned.PlanTuples, heldTuples(t, run, workflowstore.KindPlan, issue))

	run.at = run.at.Add(time.Minute)
	run.restart()
	feed, _ = workflowFeed(t, run)
	run.deps.Workflow = feed
	changed = run.pass(t)
	found := storedComputation(t, run, issue, "after the consumer started again")
	recomputed("after the consumer started again", changed, planned, found, true)
	t.Logf("after the consumer started again, its first pass changed %v, and %s's row reads %v (plan_tuples %d)", changed, issue, found.PhaseHours, found.PlanTuples)

	select {
	case <-feed.wakes():
	default:
	}
	revised := second
	revised.Document.Version = 2
	writePlan(t, run, revised, hour(3.75))
	requireSignalled(t, run, feed, issue, "after version 2 of the second plan")
	run.at = run.at.Add(time.Minute)
	changed = run.pass(t)
	counted := storedComputation(t, run, issue, "after version 2 of the second plan")
	recomputed("after version 2 of the second plan, which moves no hour", changed, found, counted, false)
	t.Logf("after version 2 of the second plan, the pass changed %v, and %s's row reads %v (plan_tuples %d)", changed, issue, counted.PhaseHours, counted.PlanTuples)

	moved, err := workflowMoved(t.Context(), run.database.Pool, project)
	if err != nil {
		t.Fatalf("compare the stored counts of %s: %v", project, err)
	}
	if len(moved) != 0 {
		t.Errorf("the stored rows %v count other tuples of their plans or runs than their plans and runs hold", moved)
	}
	feed.connected()
	run.at = run.at.Add(time.Minute)
	changed = run.pass(t)
	if len(changed) != 0 {
		t.Errorf("a pass that compared every stored count changed %v, want no row", changed)
	}
	t.Logf("the compare finds the stored rows %v of %s whose count differs, and a pass that compares changes %v", moved, project, changed)
}

// TestARunWriteRecomputesItsIssuesRowAndALostSignalIsFoundLater: a run write moves the stored row
// of its issue by its signal alone, with no event and no observation of it, as a store write with
// no route around it, or a Dispatch of the release before, makes it, and a run write whose signal
// no listener heard is found when the consumer starts again (check k37).
//
// The issue is one the sampler never saw, closed six hours after its implementer's first event,
// with a `needs_review` at hour 4. Its plan, of the steps `implementer checker reviewer
// acceptance:owner`, written through the store at hour 1, before the consumer's first pass,
// holds a step of `checker`, a role the issue's plan defines, which the step's run starts (metrics'
// fallbackMarks): with no run, the implementer's phase runs to the status, which names reviewing.
// The checker's run starts at hour 2, written through the store alone (workflowstore.PutStep), as a
// Dispatch of the release before writes it, so no event follows: the run starts the step, which
// takes the hours from hour 2 to the status onto the checker's bar. The consumer's listener hears
// the write's signal on workflowstore.RunsChannel, and its next pass computes the issue again, so
// its row holds the step, and its run_tuples counts the run's tuples.
//
// The listener then goes down, and the run's end is written: it failed at hour 3 and returned the
// task to the implementer's step, which sends the issue back to implementing (sent_back). Its
// signal reaches no one, and the compare finds the issue's stored run_tuples below the count now.
// When the consumer starts again its first pass makes that compare and computes the issue, so the
// row is sent back. The implementer's step then runs again from hour 3: that run moves no fact,
// since the computation reads the runs of the steps of the plans' roles alone, and still
// raises the count, so the pass its signal wakes writes the row's count alone. A pass after that
// finds no issue whose count differs, and writes nothing. Each stored row is compared with the
// computation of the issue at that moment, and the run logs the row's facts before and after each
// write.
func TestARunWriteRecomputesItsIssuesRowAndALostSignalIsFoundLater(t *testing.T) {
	t.Parallel()
	run := newConsumer(t, 1)
	project := run.fixture.Project
	issue := project + "-901"
	start := run.at.Add(-24 * time.Hour)
	hour := func(hours float64) time.Time { return start.Add(time.Duration(hours * float64(time.Hour))) }
	run.exec(t, "write the issue "+issue, `
		insert into issues (key, project_key, number, title, status, rank, created_by, created_at, closed_at)
		values ($1, $2, 901, 'An issue a role of its plan checks', 'done', '00000901', '{"kind":"system","id":"test"}', $3, $4)
	`, issue, project, hour(-1), hour(6))
	run.writeEvent(t, issue, "implementer", "comment.created", `{}`, hour(0))
	run.writeEventAs(t, issue, `{"kind":"user","id":"alice"}`, "issue.updated", `{"status":"needs_review"}`, hour(4))
	writePlan(t, run, ownerPlan(run, issue, 1, "implementer", "checker", "reviewer", "acceptance:owner"), hour(1))

	// facts is what the run logs of a row: the facts its runs move, and its count of their tuples.
	facts := func(row Row) string {
		return fmt.Sprintf("hours by phase %v, bars %v, sent_back %t (run_tuples %d)",
			row.PhaseHours, slices.Sorted(maps.Keys(row.Bars)), row.SentBack, row.RunTuples)
	}
	// rewrote requires a pass to have changed the issue's row.
	rewrote := func(when string, changed []string) {
		t.Helper()
		if !slices.Contains(changed, issue) {
			t.Errorf("%s, the pass changed %v, not %s's row", when, changed, issue)
		}
	}

	feed, stop := workflowFeed(t, run)
	run.deps.Workflow = feed
	run.pass(t)
	if owesCompare(feed) {
		t.Fatal("the first pass left the compare the feed owes at the consumer's start, so the pass after the run write would compare as well")
	}
	select {
	case <-feed.wakes():
	default:
	}
	before := storedComputation(t, run, issue, "before the run's start")
	if before.RunTuples != 0 || before.SentBack {
		t.Fatalf("%s's row counts %d tuples of its runs and reads sent_back %t before any run was written", issue, before.RunTuples, before.SentBack)
	}
	t.Logf("before the run's start, %s's row reads %s", issue, facts(before))

	checker := planStep(run, issue, 2, "checker")
	started := checker
	started.StartedAt = new(hour(2))
	writeRun(t, run, started, hour(2))
	requireSignalled(t, run, feed, issue, "after the run's start")
	run.at = run.at.Add(time.Minute)
	changed := run.pass(t)
	stepped := storedComputation(t, run, issue, "after the run's start")
	rewrote("after the run's start", changed)
	if maps.Equal(stepped.PhaseHours, before.PhaseHours) {
		t.Errorf("after the run's start, %s's hours by phase stand at %v, as before it", issue, stepped.PhaseHours)
	}
	t.Logf("after the run's start, the pass changed %v, and %s's row reads %s", changed, issue, facts(stepped))

	stop()
	ended := checker
	ended.Result, ended.ReturnedTo, ended.EndedAt = new(workflowstore.ResultFailed), new(1), new(hour(3))
	writeRun(t, run, ended, hour(3))
	missed, err := workflowMoved(t.Context(), run.database.Pool, project)
	if err != nil {
		t.Fatalf("compare the stored counts of %s: %v", project, err)
	}
	if !slices.Contains(missed, issue) {
		t.Errorf("with the listener down, the compare finds the stored rows %v of %s whose count differs, not %s, whose run ended", missed, project, issue)
	}
	t.Logf("with the listener down, the run's end leaves %s's row reading %s, and its runs hold %d tuples: the compare finds %v",
		issue, facts(stepped), heldTuples(t, run, workflowstore.KindStep, issue), missed)

	run.at = run.at.Add(time.Minute)
	run.restart()
	feed, _ = workflowFeed(t, run)
	run.deps.Workflow = feed
	changed = run.pass(t)
	found := storedComputation(t, run, issue, "after the consumer started again")
	rewrote("after the consumer started again", changed)
	if !found.SentBack {
		t.Errorf("after the consumer started again, %s's row reads sent_back false, and its checker's run returned the task", issue)
	}
	t.Logf("after the consumer started again, its first pass changed %v, and %s's row reads %s", changed, issue, facts(found))

	select {
	case <-feed.wakes():
	default:
	}
	again := planStep(run, issue, 1, "implementer")
	again.StartedAt = new(hour(3))
	writeRun(t, run, again, hour(3))
	requireSignalled(t, run, feed, issue, "after the implementer's run starts again")
	run.at = run.at.Add(time.Minute)
	changed = run.pass(t)
	counted := storedComputation(t, run, issue, "after the implementer's run starts again")
	rewrote("after the implementer's run starts again", changed)
	if counted.RunTuples == found.RunTuples {
		t.Errorf("after the implementer's run starts again, %s's row still counts %d tuples of its runs", issue, counted.RunTuples)
	}
	unmoved := counted
	unmoved.RunTuples, unmoved.UpdatedAt = found.RunTuples, found.UpdatedAt
	if difference := rowDifference(unmoved, found); difference != "" {
		t.Errorf("after the implementer's run starts again, which moves no fact, %s's row moved: %s", issue, difference)
	}
	t.Logf("after the implementer's run starts again, the pass changed %v, and %s's row reads %s", changed, issue, facts(counted))

	moved, err := workflowMoved(t.Context(), run.database.Pool, project)
	if err != nil {
		t.Fatalf("compare the stored counts of %s: %v", project, err)
	}
	if len(moved) != 0 {
		t.Errorf("the stored rows %v count other tuples of their plans or runs than their plans and runs hold", moved)
	}
	feed.connected()
	run.at = run.at.Add(time.Minute)
	changed = run.pass(t)
	if len(changed) != 0 {
		t.Errorf("a pass that compared every stored count changed %v, want no row", changed)
	}
	t.Logf("the compare finds the stored rows %v of %s whose count differs, and a pass that compares changes %v", moved, project, changed)
}
