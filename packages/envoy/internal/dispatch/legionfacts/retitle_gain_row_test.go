package legionfacts

import (
	"testing"
	"time"
)

func TestAClosedIssueThatGainsPhaseWorkOnNoIssueGetsItsRow(t *testing.T) {
	run := newConsumer(t, 3)
	run.pass(t)

	gain := run.closedWithNoRow(t)
	const session = "s-one-role"
	other := run.fixture.PhaseWork[0]
	writeTitledEvent(t, run, session, gain, other, run.at.Add(-3*time.Hour))
	run.at = run.at.Add(time.Minute)
	run.pass(t)
	if _, has := run.rows(t)[gain]; has {
		t.Fatalf("%s has a row before the retitle, so this test examined nothing", gain)
	}
	writeProjectTitledEvent(t, run, session, gain, run.at)
	run.at = run.at.Add(time.Minute)
	run.pass(t)
	run.at = run.at.Add(time.Minute)
	run.pass(t)
	fresh, _, err := computeKeys(t.Context(), run.database.Pool, run.fixture.Project, []string{gain}, nil, run.at, nil)
	if err != nil {
		t.Fatalf("compute %s on its own: %v", gain, err)
	}
	_, has := run.rows(t)[gain]
	t.Logf("%s: computation answers %d row(s); stored row present=%t", gain, len(fresh), has)
	if len(fresh) != 1 {
		t.Fatalf("the computation answers %d rows for closed %s, want the one row the title it gained earns it, so this test examined nothing",
			len(fresh), gain)
	}
	if !has {
		t.Errorf("closed %s carries Legion phase work by the computation and has no stored row", gain)
	}
}
