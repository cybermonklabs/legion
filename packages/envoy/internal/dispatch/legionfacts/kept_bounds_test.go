package legionfacts

import (
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion/legiontest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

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
	pool := storetest.Traced(t, run.database.Pool, tracer, nil)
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
