package legionfacts

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion/legiontest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

func TestAFilingOutsideTheScopeHoldsTheRootTheProjectComputedWhole(t *testing.T) {
	run := newConsumer(t, 3)
	project := run.fixture.Project
	pool := run.database.Pool
	filer := run.fixture.Keys[1]
	at := run.at.Add(-2 * time.Hour)

	parent := run.fileIssue(t, project, 901, "", `{"kind":"user","id":"alice"}`, at)
	run.writeEventAs(t, parent, legiontest.SessionActor("planner", parent), "comment.created", `{}`, at.Add(time.Minute))
	filed := run.fileIssue(t, project, 902, parent, legiontest.SessionActor("implementer", filer), at.Add(2*time.Minute))

	_, whole, err := ComputeProject(t.Context(), pool, project, run.at)
	if err != nil {
		t.Fatalf("compute the project whole: %v", err)
	}
	want, held := Filing{}, false
	for _, filing := range whole {
		if filing.Key == filed {
			want, held = filing, true
		}
	}
	if !held {
		t.Fatalf("the project computed whole holds no filing of %s, so this history states nothing", filed)
	}
	if want.Root != parent {
		t.Fatalf("the project computed whole roots %s at %q, want %s, the parent whose phase work makes it a Legion issue",
			filed, want.Root, parent)
	}

	_, alone, err := computeKeys(t.Context(), pool, project, []string{filer}, []string{filed}, run.at, nil)
	if err != nil {
		t.Fatalf("compute %s with the filing of %s: %v", filer, filed, err)
	}
	got, held := Filing{}, false
	for _, filing := range alone {
		if filing.Key == filed {
			got, held = filing, true
		}
	}
	switch {
	case !held:
		t.Errorf("computing %s with the filing of %s answered the filings %v and none of %s", filer, filed, alone, filed)
	case !sameFiling(got, want):
		t.Errorf("the filing of %s computed with %s is %s, and computed with its project %s", filed, filer, showFiling(got), showFiling(want))
	}
	t.Logf("%s, filed by %s's implementer under %s, which the daemon reports nothing of and whose one Legion standing is a planner's event: computed with %s alone %s, and with its project %s",
		filed, filer, parent, filer, showFiling(got), showFiling(want))
}

var eventLogStatement = regexp.MustCompile(`\bevents\b`)

func TestANarrowPassReadsTheEventLogOnlyByIssueOrByItsPage(t *testing.T) {
	run := newConsumer(t, 3)
	run.pass(t)
	open := run.fixture.Open[0]
	run.writeEvent(t, open, "implementer", "issue.updated", `{"status":"in_progress"}`, run.at.Add(-time.Minute))

	recorder := &timedTracer{}
	run.deps.Pool = storetest.Traced(t, run.database.Pool, recorder, nil)
	changed := run.pass(t)
	if !slices.Contains(changed, open) {
		t.Fatalf("the pass after an event on %s changed %v, which does not hold it, so it computed nothing this test can judge", open, changed)
	}

	read, byIndex, unkeyed := 0, map[string]int{}, []string{}
	for _, statement := range recorder.Statements() {
		if !eventLogStatement.MatchString(statement.SQL) {
			continue
		}
		read++
		plan, text := explaintest.AnalyzedPlan(t, t.Context(), run.database.Pool, statement.SQL, statement.Args...)
		for _, node := range explaintest.Nodes(t, plan) {
			onEvents := node.Relation == "events" || (node.Relation == "" && strings.HasPrefix(node.Index, "events"))
			switch {
			case !onEvents:
			case node.Type == "Seq Scan":
				t.Errorf("the narrow pass reads the event log whole:\n%s\n%s", strings.TrimSpace(statement.SQL), text)
			case node.Index != "" && node.IndexCond == "":
				unkeyed = append(unkeyed, node.Index+": "+strings.Join(strings.Fields(statement.SQL), " "))
			case node.Index != "":
				byIndex[node.Index+" ("+node.IndexCond+")"]++
			}
		}
	}
	if read == 0 || !slices.ContainsFunc(slices.Sorted(maps.Keys(byIndex)), func(read string) bool { return strings.Contains(read, "issue_key") }) {
		t.Fatalf("the narrow pass read the event log %d times and never through an index on its issues (%v), so it computed nothing this test can judge", read, byIndex)
	}
	t.Logf("the pass after an event on %s read the event log %d times, through %v; read through an index under no condition at the rig's size: %v", open, read, byIndex, unkeyed)
}
