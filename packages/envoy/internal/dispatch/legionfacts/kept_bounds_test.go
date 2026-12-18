package legionfacts

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
)

// TestAFilingChainsPhaseWorkIsChargedToTheBudget (constraint 3, memory bounded): every issue the
// kept inputs hold costs the budget at least one row, so the budget's eviction can forget it. A
// narrow computation keeps the phase work of each issue above a filing (metrics.Kept's phase
// part), issues no scope of it holds, and three computations of a filer that each file under a
// parent of a new chain add an issue apiece. The kept inputs must charge each issue they add, and
// hold no more issues than rows: an issue they hold and charge nothing for is one no budget of
// rows ever forgets.
func TestAFilingChainsPhaseWorkIsChargedToTheBudget(t *testing.T) {
	t.Parallel()
	run := newConsumer(t, 3)
	project, filer := run.fixture.Project, run.fixture.Keys[1]
	kept := metrics.NewKept(4_000_000)
	if _, _, err := computeKeys(t.Context(), run.database.Pool, project, []string{filer}, nil, run.at, kept); err != nil {
		t.Fatal(err)
	}
	if kept.Rows() == 0 {
		t.Fatal("the first computation kept no row, so the test measures nothing")
	}
	issues, rows := kept.Issues(), kept.Rows()
	for chain := range 3 {
		at := run.at.Add(-2 * time.Hour).Add(time.Duration(chain) * time.Minute)
		parent := run.fileIssue(t, project, 901+2*chain, "", `{"kind":"user","id":"alice"}`, at)
		run.writeEventAs(t, parent, legiontest.SessionActor("planner", parent), "comment.created", `{}`, at.Add(time.Second))
		filed := run.fileIssue(t, project, 902+2*chain, parent, legiontest.SessionActor("implementer", filer), at.Add(2*time.Second))
		_, filings, err := computeKeys(t.Context(), run.database.Pool, project, []string{filer}, []string{filed}, run.at, kept)
		if err != nil {
			t.Fatal(err)
		}
		if at := slices.IndexFunc(filings, func(filing Filing) bool { return filing.Key == filed }); at < 0 || filings[at].Root != parent {
			t.Fatalf("the computation of chain %d did not place %s under %s, so it read no phase work of the chain", chain+1, filed, parent)
		}
		t.Logf("after chain %d: %d issues kept, %d rows charged", chain+1, kept.Issues(), kept.Rows())
	}
	added, charged := kept.Issues()-issues, kept.Rows()-rows
	if added <= 0 {
		t.Fatal("the three chains added no kept issue, so the test measures nothing")
	}
	if charged < added {
		t.Errorf("the three chains added %d kept issues and charged %d rows to the budget", added, charged)
	}
	if kept.Issues() > kept.Rows() {
		t.Errorf("the kept inputs hold %d issues and charge %d rows, so some issue costs the budget nothing", kept.Issues(), kept.Rows())
	}
}

// TestAnInPlaceStatusRewriteIsReadOnceTheKeptInputsAgeOut (R2, same facts, for an input no feed
// names): a status rewritten in place in the event log appends no event, observation, change or
// signal, so no feed tells a process that keeps the issue's inputs that they moved. A process reads
// each part of an issue it keeps from the database again once it read it more than metrics.KeptAge
// before (metrics.Kept), so the first computation of the issue after that writes the whole
// computation's row. The history is the one tree's (newOneTree): after the whole read and a narrow
// pass, which leaves every issue of the tree kept, the newest status of an open child is rewritten
// in place, which the test first requires to move that child's row in a computation of the whole
// project. The process's clock then moves past the age, an observation names the child, and every
// stored row and filing must be the whole computation's (wholeDifference).
func TestAnInPlaceStatusRewriteIsReadOnceTheKeptInputsAgeOut(t *testing.T) {
	t.Parallel()
	run, cases := newOneTree(t)
	if changed := run.pass(t); len(changed) == 0 {
		t.Fatalf("the whole read of %s changed no row", run.fixture.Project)
	}
	narrowPass(t, run, cases)
	issue := treeIssue(run.fixture, thirdUnseenTree, openChild)
	run.at = run.at.Add(time.Minute)
	before := computedWhole(t, run)[issue]
	requireOneRow(t, run, "rewrite the newest status of "+issue+" in place", `
		update events set payload = jsonb_set(payload, '{status}',
			case when payload->>'status' = 'needs_review' then '"in_progress"'::jsonb else '"needs_review"'::jsonb end)
		where id = (select max(id) from events where issue_key = $1 and type like 'issue.%' and payload->>'status' is not null)`, issue)
	if after := computedWhole(t, run)[issue]; rowDifference(after, before) == "" {
		t.Fatalf("the rewrite of %s's newest status moves no fact of its row, so the test shows nothing", issue)
	}
	run.at = run.at.Add(metrics.KeptAge + time.Minute)
	run.observe(t, issue, legion.ClaimFieldPrefix+"implementer", "working", run.at.Add(-30*time.Second))
	run.pass(t)
	if difference := wholeDifference(t, run); difference != "" {
		t.Errorf("%s after the kept inputs aged out, the stored rows and filings are not the whole computation:\n%s", metrics.KeptAge, difference)
	}
}
