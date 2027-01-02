package telemetry_test

import (
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A phase visit is the earlier visit of each session whose hand-off joined it (migration
// 20261227063300_stage_visits_phase_session_end, row 63's class G2). In TL-51, VLX-5145's shape, the
// architect's session ses_a51 writes at 09:05 and hands off at 09:10 inside the admitted phase's
// visit (09:01 to 09:30), then hands off again at 09:40, after the phase visit ended: that hand-off's
// visit has no start (no prompt after 09:30), not ses_a51's first record at 09:05, inside the phase
// visit. TL-52 is the same with a prompt to ses_a52 at 09:35, where its visit starts. TL-53's
// session has no visit before its hand-off at 09:40, so that visit is its first and starts at its
// first record, as before. Control: the view that ends a session's earlier visit by the visit's own
// session alone gives TL-51 and TL-52 the start inside the phase visit.
func TestAPhaseVisitIsTheEarlierVisitOfTheSessionsInIt(t *testing.T) {
	store := migratedStoreWith(t, telemetrytest.EnvOptions())
	holdTimelineRefreshes(t, store)
	f := newTimelineFixture(t)
	d := func(hm string) string { return "2026-12-20T" + hm + ":00Z" }
	for _, key := range []string{"TL-51", "TL-52", "TL-53"} {
		f.issue(key, "issue.created", d("09:00"), d("09:00"), "todo", []string{"type:proof"}, []string{}, "")
	}
	for _, key := range []string{"TL-51", "TL-52"} {
		worker := "ses_a" + strings.TrimPrefix(key, "TL-")
		f.state(key, d("09:01"), change("phase", nil, "admitted"), change("slot", nil, 0))
		f.state(key, d("09:01"), change("claim", nil, "working", "architect"))
		f.comment(key, d("09:05"), session(worker), "Architect notes.")
		f.handoff(key, d("09:10"), worker, "architect")
		f.state(key, d("09:30"), change("phase", "admitted", "planning"), change("slot", 0, nil))
		f.state(key, d("09:30"), change("claim", "working", nil, "architect"))
		f.handoff(key, d("09:40"), worker, "architect")
	}
	f.worker(d("09:35"), map[string]any{"kind": "prompt", "issue": "TL-52", "role": "architect", "session": "ses_a52", "delivery": "d52", "send": "s52", "reason": "architect start"})
	f.comment("TL-53", d("09:05"), session("ses_a53"), "Architect notes.")
	f.handoff("TL-53", d("09:40"), "ses_a53", "architect")
	const sharedVisit = "TL-57"
	const known, unknown = "ses_phase_public", "ses_phase_unknown"
	f.issue(sharedVisit, "issue.created", d("09:00"), d("09:00"), "todo", []string{"type:proof"}, []string{}, "")
	f.state(sharedVisit, d("09:01"), change("phase", nil, "admitted"), change("slot", nil, 0))
	f.state(sharedVisit, d("09:01"), change("claim", nil, "working", "architect"))
	f.comment(sharedVisit, d("09:05"),
		model.Actor{Kind: "session", ID: known, Project: new(timelineProject), Proven: true}, "First phase notes.")
	f.handoff(sharedVisit, d("09:10"), known, "architect")
	f.comment(sharedVisit, d("09:15"), session(unknown), "Second phase notes.")
	f.handoff(sharedVisit, d("09:20"), unknown, "architect")
	f.state(sharedVisit, d("09:30"), change("phase", "admitted", "planning"), change("slot", 0, nil))
	f.state(sharedVisit, d("09:30"), change("claim", "working", nil, "architect"))
	f.send(store)

	read := func(keys ...string) map[string]string {
		t.Helper()
		rows := timelineRows(t, store, "SELECT issue_key, stage, visit, formatDateTime(started_at, '%H:%i'), start_record, formatDateTime(ended_at, '%H:%i'), "+
			"end_record, session, sessions FROM events.stage_visits WHERE project = 'TL' AND issue_key IN ('"+strings.Join(keys, "', '")+"') ORDER BY issue_key, stage, visit")
		byIssue := map[string][]string{}
		for _, row := range strings.Split(rows, "\n") {
			if key, rest, ok := strings.Cut(row, "\t"); ok {
				byIssue[key] = append(byIssue[key], rest)
			}
		}
		got := map[string]string{}
		for _, key := range keys {
			got[key] = strings.Join(byIssue[key], "\n")
		}
		return got
	}
	want := map[string]string{
		"TL-51": "architect\t1\t09:01\tphase\t09:30\tphase\t\t['ses_a51']\narchitect\t2\t\\N\tmissing\t09:40\thandoff\tses_a51\t['ses_a51']",
		"TL-52": "architect\t1\t09:01\tphase\t09:30\tphase\t\t['ses_a52']\narchitect\t2\t09:35\tprompt\t09:40\thandoff\tses_a52\t['ses_a52']",
		"TL-53": "architect\t1\t09:05\tfirst_record\t09:40\thandoff\tses_a53\t['ses_a53']",
	}
	got := read("TL-51", "TL-52", "TL-53")
	for _, key := range []string{"TL-51", "TL-52", "TL-53"} {
		if got[key] != want[key] {
			t.Errorf("events.stage_visits of %s:\n got %s\nwant %s", key, got[key], want[key])
		}
	}

	restore := changedView(t, store, "stage_visit_lists",
		"arrayFlatten(arrayMap(x -> arrayMap(s -> CAST((s, assumeNotNull(x.ended_at)), session_at_row), x.sessions),\n"+
			"                                arrayFilter(x -> notEmpty(x.sessions) AND x.ended_at IS NOT NULL, record_rows))),",
		"arrayMap(x -> CAST((x.session, assumeNotNull(x.ended_at)), session_at_row), arrayFilter(x -> x.session != '' AND x.ended_at IS NOT NULL, record_rows)),")
	changed := read("TL-51", "TL-52")
	for _, key := range []string{"TL-51", "TL-52"} {
		if changed[key] == want[key] {
			t.Errorf("control: events.stage_visits that ends a session's earlier visit by its own session alone still gives %s %q", key, changed[key])
		}
	}
	restore()

	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: timelineProject, EventID: 1, Visibility: model.ProjectPublic},
	}); err != nil {
		t.Fatal(err)
	}
	refreshTimeline(t, store)
	const storedSessions = `SELECT arraySort(v.sessions) FROM events.issue_timeline_rows FINAL
		ARRAY JOIN visits AS v WHERE project = 'TL' AND issue_key = 'TL-57' AND v.start_record = 'phase'`
	if got, want := timelineRows(t, store, storedSessions), "['"+known+"','"+unknown+"']"; got != want {
		t.Fatalf("the stored phase has sessions %q, want %q", got, want)
	}
	const publicSessions = `SELECT arraySort(sessions) FROM events.stage_visits_public
		WHERE project = 'TL' AND issue_key = 'TL-57' AND start_record = 'phase'`
	if got, want := store.Query(t, telemetrytest.Reader, publicSessions), "['"+known+"']"; got != want {
		t.Errorf("the public phase has sessions %q, want %q", got, want)
	}
}

// TestAStoredRecoveredLaunchStartsAtItsPostUntilItsMarkAndRefresh: TL-54 is TL-41's shape. The
// release before 20261227063300_stage_visits_phase_session_end stored the launch that a recovery post
// stated for 10:00 with the start of the post, 20:00, and the 11:30 hand-off as a visit of its own.
// The migrations keep both visits; the statement that REFERENCE.md gives an agent to run once for the
// recovery posts ("Each issue's timeline") marks the issue, and the refresh after it corrects it.
func TestAStoredRecoveredLaunchStartsAtItsPostUntilItsMarkAndRefresh(t *testing.T) {
	f := newTimelineFixture(t)
	f.issue("TL-54", "issue.created", "2026-12-20T07:00:00Z", "2026-12-20T07:00:00Z", "todo", []string{"type:proof"}, []string{}, "")
	f.handoff("TL-54", "2026-12-20T11:30:00Z", "ses_a54", "architect")
	f.comment("TL-54", "2026-12-20T20:00:00Z", farm, "Stage started: architect tl-54-architect\nSession: ses_a54\nModel: model-a\nLaunched at: 2026-12-20T10:00:00Z\n"+recoveredLine)
	store := upgradedStoreWith(t, f, "TL-54\tarchitect\t1\t\\N\tmissing\t11:30\thandoff\tses_a54\t['ses_a54']\nTL-54\tarchitect\t2\t20:00\tstage_started\t\\N\t\tses_a54\t['ses_a54']")
	markAndRefresh(t, store, "events.issue_facts FINAL", "TL-54")
	requireStoredVisits(t, store, "after the recovery posts' mark and a refresh", "TL-54\tarchitect\t1\t10:00\tstage_started\t11:30\thandoff\tses_a54\t['ses_a54']", true)
}

// TestAStoredVisitAfterAPhaseVisitStartsInsideItUntilItsMarkAndRefresh: TL-55 is TL-51's shape. The
// same release stored the visit of the hand-off after the phase visit with the start of its session's
// first record, 09:05, inside the phase visit. The migrations keep that start; the statement that
// REFERENCE.md gives for the phase visits marks the issue, and after the next refresh the visit has no
// start.
func TestAStoredVisitAfterAPhaseVisitStartsInsideItUntilItsMarkAndRefresh(t *testing.T) {
	f := newTimelineFixture(t)
	architectPhase(f, "TL-55")
	f.comment("TL-55", "2026-12-20T09:05:00Z", session("ses_a55"), "Architect notes.")
	f.handoff("TL-55", "2026-12-20T09:10:00Z", "ses_a55", "architect")
	f.handoff("TL-55", "2026-12-20T09:40:00Z", "ses_a55", "architect")
	const phase = "TL-55\tarchitect\t1\t09:01\tphase\t09:30\tphase\t\t['ses_a55']\n"
	store := upgradedStoreWith(t, f, phase+"TL-55\tarchitect\t2\t09:05\tfirst_record\t09:40\thandoff\tses_a55\t['ses_a55']")
	markAndRefresh(t, store, "events.issue_timeline_rows FINAL", "TL-55")
	requireStoredVisits(t, store, "after the phase visits' mark and a refresh", phase+"TL-55\tarchitect\t2\t\\N\tmissing\t09:40\thandoff\tses_a55\t['ses_a55']", true)
}

// architectPhase publishes issue with an admitted phase, and so an architect's phase visit, from 09:01 to 09:30.
func architectPhase(f *timelineFixture, issue string) {
	f.issue(issue, "issue.created", "2026-12-20T07:00:00Z", "2026-12-20T07:00:00Z", "todo", []string{"type:proof"}, []string{}, "")
	f.state(issue, "2026-12-20T09:01:00Z", change("phase", nil, "admitted"), change("slot", nil, 0))
	f.state(issue, "2026-12-20T09:01:00Z", change("claim", nil, "working", "architect"))
	f.state(issue, "2026-12-20T09:30:00Z", change("phase", "admitted", "planning"), change("slot", 0, nil))
	f.state(issue, "2026-12-20T09:30:00Z", change("claim", "working", nil, "architect"))
}

// upgradedStoreWith stores the visits of f's issue on the release before
// 20261227063300_stage_visits_phase_session_end, applies every later migration, and requires old, the
// issue's visits as that release stored them, before and after the migrations, which mark no issue.
// It adds TL-56, which neither of REFERENCE.md's statements marks: its launch states its time in no
// recovery post, and no hand-off joined its phase visit.
// The target's prepared store holds every migration before that one. Its server starts the refreshes
// by itself: upgradedStoreWith stops them, and starts the timeline's over its rows once the one that
// the server started has ended, since a wait for a refresh fails where it sees one that a stop cut
// short.
func upgradedStoreWith(t *testing.T, f *timelineFixture, old string) *telemetrytest.Store {
	t.Helper()
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	exec := func(statement string) {
		t.Helper()
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	for view := range strings.FieldsSeq(store.Query(t, telemetrytest.Admin, "SELECT view FROM system.view_refreshes WHERE database = 'events'")) {
		exec("SYSTEM STOP VIEW events." + view)
	}
	store.GrantReaders(t)
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{{Project: timelineProject, EventID: 1, Visibility: model.ProjectPublic}}); err != nil {
		t.Fatal(err)
	}

	architectPhase(f, "TL-56")
	f.comment("TL-56", "2026-12-20T10:00:00Z", farm, "Stage started: architect tl-56-architect\nSession: ses_a56\nModel: model-a\nLaunched at: 2026-12-20T08:00:00Z")
	f.comment("TL-56", "2026-12-20T11:00:00Z", farm, "Stage ended: tl-56-architect, exit 0")
	insertBusIn(t, store, f.publish...)
	backdateTimelineChanges(t, store)
	testwait.Until(t, "the timeline's refresh to have stopped", func() (string, bool) {
		status := store.Query(t, telemetrytest.Admin, "SELECT status FROM system.view_refreshes WHERE database = 'events' AND view = '"+timelineRefresh+"'")
		return status, status == "Disabled"
	})
	exec("SYSTEM START VIEW events." + timelineRefresh)
	holdRefreshes(t, store, timelineRefresh)
	if staleIssues(t, store) != 0 {
		refreshUntilStored(t, store)
	}

	requireStoredVisits(t, store, "on the release before 20261227063300_stage_visits_phase_session_end", old, false)
	store.MigrateSchema(t)
	requireStoredVisits(t, store, "after the migrations", old, true)
	if marked := markedSinceRefresh(t, store); marked != "[]" {
		t.Fatalf("the migrations mark %s, want no issue", marked)
	}
	return store
}

// requireStoredVisits checks the visit timing and the session fields as each reader sees them.
func requireStoredVisits(t *testing.T, store *telemetrytest.Store, when, want string, projectWritersOnly bool) {
	t.Helper()
	want += "\nTL-56\tarchitect\t1\t09:01\tphase\t09:30\tphase\t\t[]\nTL-56\tarchitect\t2\t10:00\tstage_started\t11:00\tstage_ended\tses_a56\t['ses_a56']"
	const fields = "SELECT issue_key, stage, visit, formatDateTime(started_at, '%H:%i'), start_record, formatDateTime(ended_at, '%H:%i'), end_record, session, sessions FROM events."
	const ordering = " WHERE project = 'TL' ORDER BY issue_key, stage, visit"
	const stored = `SELECT issue_key, v.stage, v.visit, formatDateTime(v.started_at, '%H:%i'), v.start_record,
		formatDateTime(v.ended_at, '%H:%i'), v.end_record, v.session, v.sessions
		FROM events.issue_timeline_rows FINAL ARRAY JOIN visits AS v WHERE project = 'TL' ORDER BY issue_key, v.stage, v.visit`
	got := timelineRows(t, store, stored)
	if got != want {
		t.Fatalf("the stored visits %s:\n got %s\nwant %s", when, got, want)
	}
	if projectWritersOnly {
		rows := strings.Split(want, "\n")
		for i, row := range rows {
			columns := strings.Split(row, "\t")
			columns[7], columns[8] = "", "[]"
			rows[i] = strings.Join(columns, "\t")
		}
		want = strings.Join(rows, "\n")
	}
	if got := store.Query(t, telemetrytest.Reader, fields+"stage_visits_public"+ordering); got != want {
		t.Fatalf("the public visits %s:\n got %s\nwant %s", when, got, want)
	}
}

func markedSinceRefresh(t *testing.T, store *telemetrytest.Store) string {
	t.Helper()
	return store.Query(t, telemetrytest.Admin, "SELECT groupArray(issue_key) FROM events.timeline_changes WHERE changed_at > (SELECT max(computed_at) FROM events.issue_timeline_rows)")
}

// markAndRefresh runs REFERENCE.md's mark that selects from the table from, which marks issue alone,
// and a refresh, after which that page's read finds the mark done.
func markAndRefresh(t *testing.T, store *telemetrytest.Store, from, issue string) {
	t.Helper()
	statements := referenceSQL(t, "INSERT INTO events.timeline_changes (project, issue_key)\nSELECT DISTINCT project, issue_key FROM "+from)
	if len(statements) != 1 {
		t.Fatalf("REFERENCE.md's mark from %s is %d statements, want 1", from, len(statements))
	}
	inserted := store.Query(t, telemetrytest.Admin, "SELECT now64(3, 'UTC')")
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), statements[0]); err != nil {
		t.Fatalf("%s: %v", statements[0], err)
	}
	if marked, want := markedSinceRefresh(t, store), "['"+issue+"']"; marked != want {
		t.Fatalf("REFERENCE.md's mark from %s marks %s, want %s", from, marked, want)
	}
	olderRows := olderThanMark(t, statements[0], inserted)
	if got := count(t, store, olderRows); got != 1 {
		t.Errorf("before the refresh after its mark, %s reads %d, want 1, %s's row", olderRows, got, issue)
	}
	refreshTimeline(t, store)
	if got := count(t, store, olderRows); got != 0 {
		t.Errorf("after the refresh after its mark, %s reads %d, want 0", olderRows, got)
	}
}

// olderThanMark is REFERENCE.md's read of the stored rows of mark's issues that are older than
// inserted, the time mark ran: mark is done when it reads 0.
func olderThanMark(t *testing.T, mark, inserted string) string {
	t.Helper()
	page, err := os.ReadFile("REFERENCE.md")
	if err != nil {
		t.Fatal(err)
	}
	_, read, ok := strings.Cut(string(page), "It is done when none of those issues has a stored row older than the insert: `")
	if !ok {
		t.Fatal("REFERENCE.md gives no read of a mark's issues that are not stored again")
	}
	read, _, _ = strings.Cut(read, "`")
	_, issues, _ := strings.Cut(mark, "\n")
	return strings.NewReplacer("<the insert's time>", inserted, "<the same SELECT>", issues).Replace(read)
}
