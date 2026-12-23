package telemetry_test

import (
	"context"
	"maps"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// testRoleVersion is the version of the migration that gives a `test` hand-off the stage of the
// step run whose record names it: a store of the release before it reads every `test` hand-off as
// the tester's.
const testRoleVersion = 20261223190831

// daemonHandoff adds a hand-off of phase that the Legion daemon writes as itself, as it writes the
// hand-off of a step's completion, and answers its id.
func (f *timelineFixture) daemonHandoff(issue, when, phase string) string {
	f.t.Helper()
	id := uuid.NewString()
	f.dispatch(issue, "handoff.recorded", when, daemon, map[string]any{"handoff_id": id, "phase": phase, "version": 1})
	return id
}

// testingRoleIssues adds three issues of project TL whose testing work each ends with a `test`
// hand-off, on 2026-12-21:
//   - TL-41: an implementer's step run, then a testing step run of `checker`, a role the issue's plan
//     defines; the daemon writes the checker's hand-off as itself, and the run's end names it as its
//     report, as the daemon's step record does.
//   - TL-42: the same testing step run of the built-in tester.
//   - TL-43: a farm launch of the tester, whose own session hands off: no step run names its hand-off.
func testingRoleIssues(f *timelineFixture) {
	f.t.Helper()
	d := func(hm string) string { return "2026-12-21T" + hm + ":00Z" }
	for _, key := range []string{"TL-41", "TL-42", "TL-43"} {
		f.issue(key, "issue.created", d("08:00"), d("08:00"), "todo", []string{"type:proof"}, []string{}, "")
	}
	f.record("TL-41", d("09:30"), map[string]any{"id": "st-41-1", "kind": "step", "role": "implementer", "type": "implementation",
		"session": "s-i41", "model": "m-i41", "attempt": 1, "started_at": d("09:00"), "ended_at": d("09:30"), "result": "passed"})
	for _, run := range []struct{ issue, id, role, session string }{
		{"TL-41", "st-41-2", "checker", "s-c41"},
		{"TL-42", "st-42-1", "tester", "s-t42"},
	} {
		started := map[string]any{"id": run.id, "kind": "step", "role": run.role, "type": "testing", "session": run.session,
			"model": "m-" + run.session, "attempt": 1, "started_at": d("09:40")}
		f.record(run.issue, d("09:40"), started)
		handoff := f.daemonHandoff(run.issue, d("10:00"), "test")
		ended := map[string]any{"ended_at": d("10:05"), "result": "passed", "report": handoff}
		maps.Copy(ended, started)
		f.record(run.issue, d("10:05"), ended)
	}
	f.comment("TL-43", d("09:40"), farm, "Stage started: tester tl-43-tester\n\nSession: s-t43\nModel: m-t43")
	f.handoff("TL-43", d("10:00"), "s-t43", "test")
	f.comment("TL-43", d("10:05"), farm, "Stage ended: tl-43-tester, exit 0")
}

// testingRoleStored reads the stored visits of TL-41 to TL-43: each visit's stage, number, whether a
// hand-off starts it, the phase of the hand-off that joined it last and how many joined it.
const testingRoleStored = "SELECT issue_key, v.stage, v.visit, v.vid LIKE 'handoff/%', v.handoff_phase, length(v.handoff_ids) " +
	"FROM events.issue_timeline_rows FINAL ARRAY JOIN visits AS v WHERE project = 'TL' AND issue_key IN ('TL-41', 'TL-42', 'TL-43') " +
	"ORDER BY issue_key, v.stage, v.visit"

// testingRoleLive is testingRoleStored read from the live view.
const testingRoleLive = "SELECT issue_key, stage, visit, vid LIKE 'handoff/%', handoff_phase, length(handoff_ids) " +
	"FROM events.stage_visits WHERE project = 'TL' AND issue_key IN ('TL-41', 'TL-42', 'TL-43') ORDER BY issue_key, stage, visit"

// testingRoleVisits is testingRoleStored's answer where each `test` hand-off joins the visit of the
// step run that names it: the checker's hand-off joins the checker's visit, the tester's the
// tester's, and the farm tester's, which no run names, its launch's visit.
var testingRoleVisits = strings.Join([]string{
	"TL-41\tchecker\t1\t0\ttest\t1",
	"TL-41\timplementer\t1\t0\t\t0",
	"TL-42\ttester\t1\t0\ttest\t1",
	"TL-43\ttester\t1\t0\ttest\t1",
}, "\n")

// A `test` hand-off is of the stage of the step run whose record names it as its report, so the
// hand-off of a testing step of a role the issue's plan defines is its role's, and the built-in
// tester's is the tester's. TL-41's checker hands off through the daemon, which writes the hand-off
// as itself and names it in the run's record: the hand-off joins the checker's visit and ends it with
// a `test` hand-off, and makes no tester's visit of its own, which reading every `test` hand-off as
// the tester's gave. TL-42's built-in tester, the same records, keeps its hand-off in the tester's
// visit, and TL-43's tester, whose hand-off no run names, keeps it in its launch's tester visit. The
// stored rows carry the stages as the live view gives them. Controls: the view that finds no run's
// hand-off (TL-41's hand-off is a tester's visit of its own again), and the one that gives a hand-off
// no run names no stage (TL-43's hand-off leaves its launch's visit).
func TestATestHandOffIsOfTheStageOfTheStepRunThatNamesIt(t *testing.T) {
	store := migratedStoreWith(t, telemetrytest.EnvOptions())
	holdTimelineRefreshes(t, store)
	f := newTimelineFixture(t)
	testingRoleIssues(f)
	f.send(store)
	refreshTimeline(t, store)

	// Each issue is read on its own, as a reader names the issue it wants, under
	// legion_dispatch_reader's limits.
	const visitsQuery = "SELECT issue_key, stage, visit, vid LIKE 'handoff/%', formatDateTime(started_at, '%H:%i'), start_record, " +
		"formatDateTime(ended_at, '%H:%i'), end_record, handoff_phase, length(handoff_ids) " +
		"FROM events.stage_visits WHERE project = 'TL' AND issue_key = '%s' ORDER BY stage, visit"
	visits := func() string {
		t.Helper()
		var rows []string
		for _, key := range []string{"TL-41", "TL-42", "TL-43"} {
			rows = append(rows, timelineRows(t, store, on(visitsQuery, key)))
		}
		return strings.Join(rows, "\n")
	}
	wantVisits := strings.Join([]string{
		"TL-41\tchecker\t1\t0\t09:40\tstep\t10:05\tstep\ttest\t1",
		"TL-41\timplementer\t1\t0\t09:00\tstep\t09:30\tstep\t\t0",
		"TL-42\ttester\t1\t0\t09:40\tstep\t10:05\tstep\ttest\t1",
		"TL-43\ttester\t1\t0\t09:40\tstage_started\t10:05\tstage_ended\ttest\t1",
	}, "\n")
	if got := visits(); got != wantVisits {
		t.Errorf("events.stage_visits of TL-41 to TL-43:\n got %s\nwant %s", got, wantVisits)
	}
	if stored, live := store.Query(t, telemetrytest.Admin, testingRoleStored), store.Query(t, telemetrytest.Admin, testingRoleLive); stored != testingRoleVisits || live != testingRoleVisits {
		t.Errorf("the stored and live visits of TL-41 to TL-43:\nstored %s\n  live %s\n  want %s", stored, live, testingRoleVisits)
	}

	for _, control := range []struct {
		what         string
		replacements []string
	}{
		{"finds no run's hand-off", []string{"arrayFilter(s -> s.report = h.id, steps)", "arrayFilter(s -> 0, steps)"}},
		{"gives a hand-off no run names no stage", []string{"if(r = '', h.stage, r)", "r"}},
	} {
		restore := changedView(t, store, "stage_visits", control.replacements...)
		if got := visits(); got == wantVisits {
			t.Errorf("control: events.stage_visits that %s still gives the visits of TL-41 to TL-43", control.what)
		}
		restore()
	}
}

// TestTheMigrationMarksTheIssuesOfTestHandOffsStoredBeforeIt: on a store of the release before the
// migration, the refresh stored TL-41's checker hand-off as a tester's visit of its own; the
// migration marks the issue changed, so one refresh stores it in the checker's visit. Control: the
// migration's statements but the marks give the live view's new visits and leave the stored ones as
// they were after a refresh.
func TestTheMigrationMarksTheIssuesOfTestHandOffsStoredBeforeIt(t *testing.T) {
	store := telemetrytest.Start(t, telemetrytest.EnvOptions())
	schema := store.Client(telemetrytest.Schema)
	if _, err := telemetry.MigrateBefore(t.Context(), schema, testRoleVersion); err != nil {
		t.Fatalf("apply the migrations before %d: %v", testRoleVersion, err)
	}
	store.StartReader(t)
	holdTimelineRefreshes(t, store)
	f := newTimelineFixture(t)
	testingRoleIssues(f)
	f.send(store)
	settleTimeline(t, store)
	before := store.Query(t, telemetrytest.Admin, testingRoleStored)
	wantBefore := strings.Join([]string{
		"TL-41\tchecker\t1\t0\t\t0",
		"TL-41\timplementer\t1\t0\t\t0",
		"TL-41\ttester\t1\t1\ttest\t1",
		"TL-42\ttester\t1\t0\ttest\t1",
		"TL-43\ttester\t1\t0\ttest\t1",
	}, "\n")
	if before != wantBefore {
		t.Fatalf("the stored visits of TL-41 to TL-43 on the release before the migration:\n got %s\nwant %s", before, wantBefore)
	}

	// Control: the migration with no marks.
	statements, err := telemetry.Statements(statementFile(t, testRoleVersion))
	if err != nil {
		t.Fatal(err)
	}
	marks := 0
	for _, statement := range statements {
		if strings.Contains(statement, "INSERT INTO events.timeline_changes") {
			marks++
			continue
		}
		if err := schema.Exec(t.Context(), statement); err != nil {
			t.Fatalf("control: %s: %v", statement, err)
		}
	}
	if marks != 1 {
		t.Fatalf("control: the migration holds %d statements that mark issues changed, want 1", marks)
	}
	if got := store.Query(t, telemetrytest.Admin, testingRoleLive); got != testingRoleVisits {
		t.Fatalf("control: the live visits of TL-41 to TL-43 after the view:\n got %s\nwant %s", got, testingRoleVisits)
	}
	refreshTimeline(t, store)
	if got := store.Query(t, telemetrytest.Admin, testingRoleStored); got != before {
		t.Errorf("control: with no marks, the stored visits of TL-41 to TL-43 changed after a refresh:\n got %s\nwant %s", got, before)
	}

	// The migration as the runner applies it, every statement of it again, the marks among them.
	if _, err := telemetry.Migrate(t.Context(), schema, func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }); err != nil {
		t.Fatalf("apply the migration %d: %v", testRoleVersion, err)
	}
	refreshTimeline(t, store)
	if got := store.Query(t, telemetrytest.Admin, testingRoleStored); got != testingRoleVisits {
		t.Errorf("the stored visits of TL-41 to TL-43 after the migration and one refresh:\n got %s\nwant %s", got, testingRoleVisits)
	}
}
