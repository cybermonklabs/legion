package legionfacts

import (
	"testing"
	"time"
)

func computedWholeAt(t *testing.T, run *consumer) map[string]time.Time {
	t.Helper()
	rows, err := run.database.Pool.Query(t.Context(), `select project_key, computed_at from issue_facts_computed`)
	if err != nil {
		t.Fatalf("read the projects computed whole: %v", err)
	}
	defer rows.Close()
	marks := map[string]time.Time{}
	for rows.Next() {
		var project string
		var at time.Time
		if err := rows.Scan(&project, &at); err != nil {
			t.Fatalf("read the projects computed whole: %v", err)
		}
		marks[project] = at.UTC()
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the projects computed whole: %v", err)
	}
	return marks
}

func TestAProjectWhoseIssuesCarryNoWorkIsComputedWholeOnceAndNotAgain(t *testing.T) {
	run := newConsumer(t, 2)
	const quiet = "QUIET"
	run.exec(t, "seed a second project", `insert into projects (key, name, default_assignee) values ($1, 'The quiet project', 'alice')`, quiet)
	run.exec(t, "seed the daemon's observation of "+quiet, `
		insert into legion_observations (project, issue_key, field, value, observed_at)
		values ($1, $2, 'phase', '"implementing"'::jsonb, $3)
	`, quiet, quiet+"-1", run.at.Add(-time.Hour))

	first := run.at
	run.pass(t)
	marked := computedWholeAt(t, run)
	stored, err := readStored(t.Context(), run.database.Pool, quiet, run.at)
	if err != nil {
		t.Fatalf("read the stored facts of %s: %v", quiet, err)
	}
	if len(stored) > 0 {
		t.Fatalf("%s holds %d stored rows, so it is not a project whose computation answers none and this test examined nothing",
			quiet, len(stored))
	}
	at, has := marked[quiet]
	switch {
	case !has:
		t.Fatalf("the pass that computed %s whole recorded no mark, so nothing can clear the backfill", quiet)
	case !at.Equal(first):
		t.Errorf("%s is marked computed whole as of %s, want the moment the pass computed as of, %s", quiet, at, first.UTC())
	}

	run.at = run.at.Add(time.Minute)
	run.pass(t)
	again := computedWholeAt(t, run)
	if !again[quiet].Equal(at) {
		t.Errorf("the second pass computed %s whole again, marking it as of %s, and it had been computed whole at %s",
			quiet, again[quiet], at)
	}
	judged, err := legionProjects(t.Context(), run.database.Pool, process{build: run.deps.Build, started: run.sched.started}, run.at, time.Time{}, false)
	if err != nil {
		t.Fatalf("read the projects Legion works: %v", err)
	}
	projects := judged.projects
	if standing, known := projects[quiet]; !known || standing.whole {
		t.Errorf("%s stands as a whole read after two passes (known %t, whole %t)", quiet, known, standing.whole)
	}
	t.Logf("%s holds a daemon observation, no issue with Legion phase work and %d stored rows: the first pass computed it whole as of %s, the second pass left that mark where it was and the rule now answers whole=%t",
		quiet, len(stored), at, projects[quiet].whole)
}

func TestALostChangeCursorCostsOneWholeProjectPass(t *testing.T) {
	run := newConsumer(t, 2)
	run.pass(t)
	run.pass(t)
	run.exec(t, "prune the whole change log", `delete from delivery_changes`)
	if at := run.cursors(t)[changesCursor].position; at == 0 {
		t.Fatal("the change cursor stands at 0, which has read nothing and lost nothing: this test examined nothing")
	}
	before := computedWholeAt(t, run)

	run.at = run.at.Add(time.Minute)
	lostAt := run.at
	run.pass(t)
	after := computedWholeAt(t, run)
	cursor := run.cursors(t)[changesCursor].position
	project := run.fixture.Project
	if !after[project].Equal(lostAt) {
		t.Errorf("the pass that read a lost change cursor marked %s computed whole as of %s, want the moment it computed as of, %s; the mark before it was %s",
			project, after[project], lostAt.UTC(), before[project])
	}
	if cursor != 0 {
		t.Errorf("after the pass that acted on the loss the change cursor stands at %d, want 0, the newest seq the emptied log holds", cursor)
	}

	run.at = run.at.Add(time.Minute)
	run.pass(t)
	settled := computedWholeAt(t, run)
	if !settled[project].Equal(after[project]) {
		t.Errorf("the pass after the loss computed %s whole again, marking it as of %s: one loss cost more than one whole-project pass",
			project, settled[project])
	}
	t.Logf("a change cursor pruned out of an empty log: the pass that met the loss computed %s whole as of %s and left the cursor at %d, and the pass after it computed nothing whole (the mark stands at %s)",
		project, after[project], cursor, settled[project])
}
