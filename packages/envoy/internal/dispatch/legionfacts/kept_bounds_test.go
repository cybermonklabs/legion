package legionfacts

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/pooltest"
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

// TestAnIssuesHistoryAgesFromItsFirstWholeRead (constraint 3 with R2's age, no early cold read):
// metrics.KeptAge counts, for each part of an issue the kept inputs hold, from the computation
// that read that part, so the phase work of an issue read for a filing's chain does not age its
// history, which a later computation read whole. A filer files under the parent of a new chain,
// and a computation of the filer at the test clock reads the parent's phase work alone. A
// computation of the parent 30 minutes later reads its whole observations (one statement of a
// scope's whole observations, keyedReads); one 60 minutes after the clock, 30 minutes after that
// whole read, reads none of them; and one 90 minutes after the clock, an hour after the whole
// read, reads them whole again, so the age still bounds the history. No test sleeps: each
// computation is given its moment.
func TestAnIssuesHistoryAgesFromItsFirstWholeRead(t *testing.T) {
	t.Parallel()
	run := newConsumer(t, 3)
	kept := metrics.NewKept(4_000_000)
	project, filer := run.fixture.Project, run.fixture.Keys[1]
	at := run.at.Add(-2 * time.Hour)
	parent := run.fileIssue(t, project, 901, "", `{"kind":"user","id":"alice"}`, at)
	run.writeEventAs(t, parent, legiontest.SessionActor("planner", parent), "comment.created", `{}`, at.Add(time.Second))
	filed := run.fileIssue(t, project, 902, parent, legiontest.SessionActor("implementer", filer), at.Add(2*time.Second))
	_, filings, err := computeKeys(t.Context(), run.database.Pool, project, []string{filer}, []string{filed}, run.at, kept)
	if err != nil {
		t.Fatal(err)
	}
	if index := slices.IndexFunc(filings, func(filing Filing) bool { return filing.Key == filed }); index < 0 || filings[index].Root != parent {
		t.Fatalf("the computation of %s did not place %s under %s, so it read no phase work of the chain", filer, filed, parent)
	}
	tracer := &timedTracer{}
	pool := pooltest.Traced(t, run.database.Pool, tracer, nil)
	wholeReads := func(after time.Duration) int {
		t.Helper()
		before := len(tracer.Statements())
		if _, err := metrics.ReadIssues(t.Context(), pool, project, []string{parent}, nil, run.at.Add(after), kept); err != nil {
			t.Fatal(err)
		}
		reads := 0
		for _, statement := range tracer.Statements()[before:] {
			if keyedReads[0].is(compactSQL(statement.SQL)) {
				reads++
			}
		}
		return reads
	}
	for _, step := range []struct {
		after time.Duration
		want  int
		why   string
	}{
		{30 * time.Minute, 1, "the first computation of its scope reads the parent's history whole"},
		{time.Hour, 0, "the history was read whole 30 minutes before, and only its phase work an hour before"},
		{90 * time.Minute, 1, "the history was read whole an hour before"},
	} {
		if got := wholeReads(step.after); got != step.want {
			t.Errorf("%s after the phase-only read: %d reads of a scope's whole observations, want %d: %s", step.after, got, step.want, step.why)
		}
	}
}
