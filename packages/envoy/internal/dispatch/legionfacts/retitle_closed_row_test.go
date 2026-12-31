package legionfacts

import (
	"maps"
	"slices"
	"testing"
	"time"
)

func TestARetitleThatTakesWorkFromAClosedIssueRewritesItsRow(t *testing.T) {
	run := newConsumer(t, 3)
	run.pass(t)
	target := closedWithLateWork(t, run)
	before := run.rows(t)[target]
	const session = "s-one-role"
	run.writeEventAs(t, target, `{"kind":"user","id":"alice"}`, "issue.updated", `{"status":"todo"}`, before.OpenedAt.Add(time.Minute))
	writeRoleEvent(t, run.history, session, target, before.OpenedAt.Add(2*time.Minute))
	run.at = run.at.Add(time.Minute)
	run.pass(t)
	gained := run.rows(t)[target]
	t.Logf("%s: work_hours before=%g after the session's event=%g", target, before.WorkHours, gained.WorkHours)

	other := run.fixture.PhaseWork[0]
	if other == target {
		other = run.fixture.PhaseWork[1]
	}
	writeProjectTitledEvent(t, run, session, other, run.at)
	run.at = run.at.Add(time.Minute)
	run.pass(t)
	run.at = run.at.Add(time.Minute)
	run.pass(t)
	stored, has := run.rows(t)[target]
	if !has {
		t.Fatalf("%s lost its row", target)
	}
	fresh, _, err := computeKeys(t.Context(), run.database.Pool, run.fixture.Project, []string{target}, nil, run.at, nil)
	if err != nil {
		t.Fatalf("compute %s on its own: %v", target, err)
	}
	if len(fresh) != 1 {
		t.Fatalf("the computation answers %d rows for %s, want the one row its handoff earns it, so this test examined nothing",
			len(fresh), target)
	}
	t.Logf("%s after retitle and two passes: stored work_hours=%g first=%v; computed now work_hours=%g first=%v",
		target, stored.WorkHours, stored.WorkFirstAt, fresh[0].WorkHours, fresh[0].WorkFirstAt)
	if fresh[0].WorkHours == gained.WorkHours {
		t.Fatalf("%s holds %g work hours with the session's events and the same after the retitle took them, so this test examined nothing",
			target, gained.WorkHours)
	}
	if stored.WorkHours != fresh[0].WorkHours {
		t.Errorf("the stored row of closed %s says %g work hours and the computation says %g",
			target, stored.WorkHours, fresh[0].WorkHours)
	}
}

func closedWithLateWork(t *testing.T, run *consumer) string {
	t.Helper()
	handed := map[string]bool{}
	hrows, err := run.database.Pool.Query(t.Context(), `select distinct issue_key from handoffs`)
	if err != nil {
		t.Fatalf("read the issues a handoff names: %v", err)
	}
	defer hrows.Close()
	for hrows.Next() {
		var key string
		if err := hrows.Scan(&key); err != nil {
			t.Fatalf("scan an issue a handoff names: %v", err)
		}
		handed[key] = true
	}
	if err := hrows.Err(); err != nil {
		t.Fatalf("read the issues a handoff names: %v", err)
	}

	rows := run.rows(t)
	for _, key := range slices.Sorted(maps.Keys(rows)) {
		row := rows[key]
		if row.ClosedAt != nil && handed[key] && row.WorkFirstAt != nil && row.WorkFirstAt.Sub(row.OpenedAt) > 2*time.Hour {
			return key
		}
	}
	t.Fatal("no closed handed-off issue whose work starts 2h after it opened")
	return ""
}

// TestATitleThatChangesBackBelowAnOpenWriteTakesTheWorkBack: a session titled for one issue wrote on
// a closed one. While an open write holds the safe horizon, it takes the closed issue's title, which
// gives that issue its hours, and then its old title again, in an event that names no other issue.
// The events cursor stands below both titles and the title at the cursor is the old one, so only the
// event taken in between says that the closed issue's row must be computed again.
func TestATitleThatChangesBackBelowAnOpenWriteTakesTheWorkBack(t *testing.T) {
	run := newConsumer(t, 3)
	run.pass(t)
	target := closedWithLateWork(t, run)
	other := run.fixture.PhaseWork[0]
	if other == target {
		other = run.fixture.PhaseWork[1]
	}
	const session = "s-titled-twice"
	opened := run.rows(t)[target].OpenedAt
	run.writeEventAs(t, target, `{"kind":"user","id":"alice"}`, "issue.updated", `{"status":"todo"}`, opened.Add(time.Minute))
	writeTitledEvent(t, run, session, target, other, opened.Add(2*time.Minute))
	run.at = run.at.Add(time.Minute)
	run.pass(t)
	before := run.rows(t)[target]

	run.openLowerWrite(t, run.fixture.Open[0], "implementer", run.at)
	titledFor := func(issue string) Row {
		t.Helper()
		writeProjectTitledEvent(t, run, session, issue, run.at)
		run.at = run.at.Add(time.Minute)
		if _, _, err := pass(t.Context(), run.deps, run.sched); err != nil {
			t.Fatalf("the pass after the session's title named %s: %v", issue, err)
		}
		return run.rows(t)[target]
	}
	if gained := titledFor(target); gained.WorkHours <= before.WorkHours {
		t.Fatalf("closed %s holds %g work hours under the title that names it and %g without, so this test examined nothing",
			target, gained.WorkHours, before.WorkHours)
	}
	if back := titledFor(other); back.WorkHours != before.WorkHours {
		t.Errorf("closed %s holds %g work hours once the session's title names %s again, want the %g it held before",
			target, back.WorkHours, other, before.WorkHours)
	}
}
