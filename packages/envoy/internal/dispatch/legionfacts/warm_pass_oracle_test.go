package legionfacts

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// This file holds R2 for a process that keeps its issues' inputs between its passes
// (metrics.Kept): every pass of the process writes the rows and filings a computation of the
// whole project writes from the same state (ComputeProject), whatever input moved, and a process
// that did not run the pass before its own reads its issues cold. It runs over the history
// main_pass_oracle_test.go's TestAPassWritesMainsFactsAndFilings compares with main
// (newOneTree, narrowPass), and is a file of its own because that file is copied into main's
// commit to record main's pass, and this one names helpers main does not hold.

// wholeDifference is how the project's stored rows and filings differ from what a computation of
// the whole project answers at the consumer's clock (ComputeProject), "" where they do not: a row
// or a filing one side holds and the other does not, and each field of a row or a filing both
// hold where the two differ. The write's own moment is no fact: a rewrite stamps updated_at with
// its page's moment, which no computation answers.
func wholeDifference(t *testing.T, run *consumer) string {
	t.Helper()
	rows, filings, err := ComputeProject(t.Context(), run.database.Pool, run.fixture.Project, run.at)
	if err != nil {
		t.Fatalf("compute %s whole: %v", run.fixture.Project, err)
	}
	var lines []string
	stored, whole := run.rows(t), map[string]Row{}
	for _, row := range rows {
		whole[row.Issue] = row
	}
	keys := slices.Sorted(maps.Keys(stored))
	for key := range whole {
		if _, held := stored[key]; !held {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	for _, key := range keys {
		row, holds := stored[key]
		want, answered := whole[key]
		switch {
		case !answered:
			lines = append(lines, fmt.Sprintf("%s holds the stored row %s, and the whole project answers none", key, show(row)))
		case !holds:
			lines = append(lines, fmt.Sprintf("%s holds no stored row, and the whole project answers %s", key, show(want)))
		default:
			want.UpdatedAt = row.UpdatedAt
			if difference := rowDifference(row, want); difference != "" {
				lines = append(lines, fmt.Sprintf("%s: %s", key, difference))
			}
		}
	}
	filed, wholeFiled := run.filings(t), map[string]Filing{}
	for _, filing := range filings {
		wholeFiled[filing.Key] = filing
	}
	for _, key := range slices.Sorted(maps.Keys(filed)) {
		want, answered := wholeFiled[key]
		switch {
		case !answered:
			lines = append(lines, fmt.Sprintf("the stored filing %s, which the whole project answers none of", showFiling(filed[key])))
		case !sameFiling(filed[key], want):
			lines = append(lines, fmt.Sprintf("the stored filing %s, where the whole project answers %s", showFiling(filed[key]), showFiling(want)))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(wholeFiled)) {
		if _, held := filed[key]; !held {
			lines = append(lines, fmt.Sprintf("no stored filing of %s, where the whole project answers %s", key, showFiling(wholeFiled[key])))
		}
	}
	return strings.Join(lines, "\n")
}

// warmStep is one input a step of TestEveryPassOfAProcessWritesTheWholeComputation writes before
// its pass, and the issues whose stored row the pass must change, so a step whose input moves no
// fact is never taken for one that did.
type warmStep struct {
	name  string
	moves []string
	write func(t *testing.T, run *consumer)
}

// TestEveryPassOfAProcessWritesTheWholeComputation (R2, same facts, across every way an input of a
// kept issue moves): one process runs the whole read of the one tree's history, then the narrow
// pass after an event on the first tree's open child, which reads every issue of the one tree cold
// and so leaves the process holding each issue's inputs (metrics.Kept). Each step after it writes
// one input, moves the clock a minute on and runs the same process's next pass, after which every
// stored row and filing of the project must be what a computation of the whole project answers at
// that clock (wholeDifference), and the pass must have changed each row the step names, so the
// input moved a fact. The inputs are each kind a kept issue's inputs can move by: a status
// event, a claim and a phase the daemon observed, an ask turn, a handoff, a retitle, a plan write
// and a run write the workflow feed signals, a merge, a move of the admission block, a move of a
// tree out of the one tree, a filing, and a run write no listener heard, which the compare of a
// new listener's first pass finds.
//
// Its control writes an input no feed names: it rewrites, in place, the status of the newest
// status event of an issue that holds a row, which the process has read already, so no new event,
// observation, change or signal says the issue moved, and then an observation names the issue.
// The control first requires that the rewrite moves the issue's row in a computation of the whole
// project, so it is an input a fact reads. A process that read the issue's inputs again would
// write the whole computation's row; this one holds the inputs it read before, and the comparison
// must fail. That is what shows the comparison sees inputs the process kept rather than reads.
func TestEveryPassOfAProcessWritesTheWholeComputation(t *testing.T) {
	t.Parallel()
	run, cases := newOneTree(t)
	feed, stopFeed := workflowFeed(t, run)
	run.deps.Workflow = feed
	if changed := run.pass(t); len(changed) == 0 {
		t.Fatalf("the whole read of %s changed no row", run.fixture.Project)
	}
	narrowPass(t, run, cases)
	if difference := wholeDifference(t, run); difference != "" {
		t.Fatalf("after the narrow pass, the stored rows are not the whole computation:\n%s", difference)
	}

	unseen, otherUnseen := treeIssue(run.fixture, secondUnseenTree, openChild), treeIssue(run.fixture, thirdUnseenTree, openChild)
	seen, otherSeen, thirdSeen := treeIssue(run.fixture, 1, openChild), treeIssue(run.fixture, 2, openChild), treeIssue(run.fixture, 3, openChild)
	planned := treeIssue(run.fixture, plannedTree, openChild)
	gaining := treeIssue(run.fixture, 4, openChild)
	movedRoot := treeIssue(run.fixture, thirdUnseenTree, 0)
	person := `{"kind":"user","id":"alice"}`
	unseenImplementer := actorID(t, legiontest.SessionActor("implementer", unseen))

	steps := []warmStep{
		{"a status event", []string{unseen}, func(t *testing.T, run *consumer) {
			run.writeEvent(t, unseen, "implementer", "issue.updated", `{"status":"needs_review"}`, run.at.Add(-30*time.Second))
		}},
		{"a claim the daemon observed", []string{seen}, func(t *testing.T, run *consumer) {
			run.observe(t, seen, legion.ClaimFieldPrefix+"implementer", "idle", run.at.Add(-30*time.Second))
		}},
		{"a phase the daemon observed", []string{otherSeen}, func(t *testing.T, run *consumer) {
			run.observe(t, otherSeen, legion.FieldPhase, legion.PhaseReviewing, run.at.Add(-30*time.Second))
		}},
		{"an ask a reviewer opened and a person answered", []string{thirdSeen}, func(t *testing.T, run *consumer) {
			run.writeEvent(t, thirdSeen, "reviewer", "ask.opened", `{"id":"ask-kept-1"}`, run.at.Add(-40*time.Second))
			run.writeEventAs(t, thirdSeen, person, "ask.answered", `{"id":"ask-kept-1"}`, run.at.Add(-20*time.Second))
		}},
		{"a handoff", []string{otherUnseen}, func(t *testing.T, run *consumer) {
			at := run.at.Add(-30 * time.Second)
			actor := legiontest.SessionActor("implementer", otherUnseen)
			run.exec(t, "record a handoff of "+otherUnseen, `
				insert into handoffs (issue_key, phase, version, body, author, created_at)
				select $1, 'implement', coalesce(max(version), 0) + 1, '{}', $2::jsonb, $3
				from handoffs where issue_key = $1 and phase = 'implement'`, otherUnseen, actor, at)
			run.writeEventAs(t, otherUnseen, actor, "handoff.recorded", `{"phase":"implement"}`, at)
		}},
		{"a retitle that takes a session's work from one issue to another", []string{unseen}, func(t *testing.T, run *consumer) {
			run.writeEventAs(t, gaining, sessionActorJSON(unseenImplementer, "Legion implementer · "+gaining), "comment.created", `{}`,
				run.at.Add(-30*time.Second))
		}},
		{"a plan write the workflow feed signals", []string{planned}, func(t *testing.T, run *consumer) {
			writePlan(t, run, ownerPlan(run, planned, 2, "implementer", "tester", "reviewer"), run.at.Add(-30*time.Second))
			requireSignalled(t, run, feed, planned, "after the plan write")
		}},
		{"a run write the workflow feed signals", []string{planned}, func(t *testing.T, run *consumer) {
			step := planStep(run, planned, 2, "tester")
			started := run.at.Add(-30 * time.Second)
			step.StartedAt = &started
			writeRun(t, run, step, started)
			requireSignalled(t, run, feed, planned, "after the run write")
		}},
		{"a merge", []string{seen}, func(t *testing.T, run *consumer) {
			run.exec(t, "merge a pull request of "+seen, `
				insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, issue_key)
				values ('cybermonklabs/legion', 9101, 'A pull request', 'https://example.test/pull/9101', 'alice', $1, $2, $3)
			`, run.at.Add(-time.Hour), run.at.Add(-30*time.Second), seen)
		}},
		{"a move of the admission block", nil, func(t *testing.T, run *consumer) {
			run.observe(t, legion.AdmissionKey, legion.FieldAdmission, legion.Admission{Waiting: []string{seen}}, run.at.Add(-30*time.Second))
		}},
		{"a move of a tree out of the one tree", []string{movedRoot}, func(t *testing.T, run *consumer) {
			run.exec(t, "move "+movedRoot+" out of the one tree", `update issues set parent_key = null where key = $1`, movedRoot)
			run.writeEventAs(t, movedRoot, person, "issue.updated", `{"changed":["parent"]}`, run.at.Add(-30*time.Second))
		}},
		{"a filing", nil, func(t *testing.T, run *consumer) {
			run.fileIssue(t, run.fixture.Project, 950, seen, legiontest.SessionActor("implementer", seen), run.at.Add(-30*time.Second))
		}},
	}
	for _, step := range steps {
		run.at = run.at.Add(time.Minute)
		step.write(t, run)
		changed := run.pass(t)
		for _, key := range step.moves {
			if !slices.Contains(changed, key) {
				t.Errorf("after %s, the pass changed %v and not %s, so the step moved no fact of it", step.name, changed, key)
			}
		}
		if difference := wholeDifference(t, run); difference != "" {
			t.Errorf("after %s, the stored rows and filings are not the whole computation:\n%s", step.name, difference)
		}
	}

	// A run write while no listener holds a connection signals nobody; the listener of the next
	// process start (a new WorkflowSignals) owes the compare, which finds it.
	stopFeed()
	run.at = run.at.Add(time.Minute)
	unheard := planStep(run, planned, 3, "reviewer")
	started := run.at.Add(-30 * time.Second)
	unheard.StartedAt = &started
	writeRun(t, run, unheard, started)
	run.deps.Workflow, _ = workflowFeed(t, run)
	if changed := run.pass(t); !slices.Contains(changed, planned) {
		t.Errorf("after a run write no listener heard, the pass that compared changed %v and not %s", changed, planned)
	}
	if difference := wholeDifference(t, run); difference != "" {
		t.Errorf("after the compare of a run write no listener heard, the stored rows are not the whole computation:\n%s", difference)
	}

	// The control: an input no feed names, then an observation that names its issue. The compare
	// above forgot every issue's keyed inputs, and the tree of otherUnseen, which left the one tree,
	// was in no computation since, so a pass after a claim of it first reads them again.
	run.at = run.at.Add(time.Minute)
	run.observe(t, otherUnseen, legion.ClaimFieldPrefix+"implementer", "idle", run.at.Add(-30*time.Second))
	run.pass(t)
	run.at = run.at.Add(time.Minute)
	before := computedWhole(t, run)[otherUnseen]
	requireOneRow(t, run, "rewrite the newest status of "+otherUnseen+" in place", `
		update events set payload = jsonb_set(payload, '{status}',
			case when payload->>'status' = 'needs_review' then '"in_progress"'::jsonb else '"needs_review"'::jsonb end)
		where id = (select max(id) from events where issue_key = $1 and type like 'issue.%' and payload->>'status' is not null)`, otherUnseen)
	if after := computedWhole(t, run)[otherUnseen]; rowDifference(after, before) == "" {
		t.Fatalf("the control's rewrite of %s's newest status moves no fact of its row, so it cannot show what the process kept", otherUnseen)
	}
	run.observe(t, otherUnseen, legion.ClaimFieldPrefix+"implementer", "working", run.at.Add(-30*time.Second))
	run.pass(t)
	difference := wholeDifference(t, run)
	if difference == "" {
		t.Fatalf("after an input no feed names, the next pass still writes the whole computation, so the comparison cannot see what the process kept")
	}
	t.Logf("the control's input, which no feed names, makes the comparison fail:\n%s", difference)
}

// TestAProcessThatDidNotRunTheLastPassReadsCold (constraint 4, restart and lease move): a process
// holds its issues' inputs only while its own passes follow each other. A process that starts
// again holds none (restart), and a process whose pass another process's pass came before, the
// lease having moved there and back, holds inputs that process's feeds moved and its own did not,
// so it reads every issue of its scope cold. Each case runs on the one tree's history after the
// whole read and a narrow pass, which leave the process holding every issue of the one tree; its
// pass is traced, and must send the read of its scope's whole observations, and write the whole
// computation (wholeDifference).
//
// In the lease move, a second process of the same build reads a status event of an open child,
// so the first process's inputs of that child are stale; the first process's pass after an
// observation of the child must read it again rather than compute it from what it holds.
func TestAProcessThatDidNotRunTheLastPassReadsCold(t *testing.T) {
	t.Parallel()
	for _, move := range []struct {
		name  string
		write func(t *testing.T, run *consumer, issue string)
	}{
		{"a restart", func(t *testing.T, run *consumer, issue string) {
			run.restart()
		}},
		{"a lease move", func(t *testing.T, run *consumer, issue string) {
			other := startConsumer(run.history, testBuild, run.at)
			other.writeEvent(t, issue, "implementer", "issue.updated", `{"status":"needs_review"}`, run.at.Add(-30*time.Second))
			if changed := other.pass(t); !slices.Contains(changed, issue) {
				t.Fatalf("the other process's pass after a status event of %s changed %v and not it", issue, changed)
			}
		}},
	} {
		t.Run(move.name, func(t *testing.T) {
			t.Parallel()
			run, cases := newOneTree(t)
			run.pass(t)
			narrowPass(t, run, cases)
			issue := treeIssue(run.fixture, secondUnseenTree, openChild)
			run.at = run.at.Add(time.Minute)
			move.write(t, run, issue)
			run.at = run.at.Add(time.Minute)
			run.observe(t, issue, legion.ClaimFieldPrefix+"implementer", "working", run.at.Add(-30*time.Second))
			recorder := &storetest.StatementRecorder{}
			run.deps.Pool = storetest.Traced(t, run.database.Pool, recorder, nil)
			run.pass(t)
			run.deps.Pool = run.database.Pool
			cold := slices.ContainsFunc(recorder.Statements(), func(statement string) bool {
				compact := compactSQL(statement)
				return strings.Contains(compact, "fromlegion_observations") && keyedByIssue.MatchString(compact)
			})
			if !cold {
				t.Errorf("after %s, the pass sent no read of its scope's whole observations, so it computed from inputs it held", move.name)
			}
			if difference := wholeDifference(t, run); difference != "" {
				t.Errorf("after %s, the stored rows and filings are not the whole computation:\n%s", move.name, difference)
			}
		})
	}
}
