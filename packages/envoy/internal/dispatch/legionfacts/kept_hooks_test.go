//go:build testhooks

package legionfacts

import (
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion/legiontest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion/metrics"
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
