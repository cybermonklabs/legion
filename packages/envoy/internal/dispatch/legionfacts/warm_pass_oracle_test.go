package legionfacts

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion/legiontest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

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

type warmStep struct {
	name  string
	moves []string
	write func(t *testing.T, run *consumer)
}

func TestEveryPassOfAProcessWritesTheWholeComputation(t *testing.T) {
	t.Parallel()
	everyPassWritesTheWholeComputation(t, testBuild)
}

func TestEveryPassOfAStampedProcessWritesTheWholeComputation(t *testing.T) {
	t.Parallel()
	everyPassWritesTheWholeComputation(t, stampedTestBuild)
}

func everyPassWritesTheWholeComputation(t *testing.T, build string) {
	run, cases := newOneTreeAs(t, build)
	feed, stopFeed := workflowFeed(t, run)
	run.deps.Workflow = feed
	if changed := run.pass(t); len(changed) == 0 {
		t.Fatalf("the whole read of %s changed no row", run.fixture.Project)
	}
	narrowPass(t, run, cases)
	if difference := wholeDifference(t, run); difference != "" {
		t.Fatalf("after the narrow pass, the stored rows are not the whole computation:\n%s", difference)
	}
	settle := func(what string) {
		t.Helper()
		if build != stampedTestBuild {
			return
		}
		untilIdle(t, run, what)
		if difference := wholeDifference(t, run); difference != "" {
			t.Errorf("once a pass was idle %s, the stored rows and filings are not the whole computation:\n%s", what, difference)
		}
	}
	settle("after the narrow pass")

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
		settle("after " + step.name)
	}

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
	settle("after the compare of a run write no listener heard")
}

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
