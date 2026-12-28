package telemetry_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// handoffOf adds a worker's hand-off of phase whose body is body, with the payload Dispatch's
// handoff write gives its handoff.recorded (model.HandoffRecordedEventPayload, its waits_for read
// from the body by model.HandoffWaitsFor), and answers its id.
func (f *timelineFixture) handoffOf(issue, when, worker, phase, body string) string {
	f.t.Helper()
	id := uuid.NewString()
	data, err := json.Marshal(model.HandoffRecordedEventPayload{HandoffID: id, Phase: phase, Version: 1, WaitsFor: model.HandoffWaitsFor(body)})
	if err != nil {
		f.t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		f.t.Fatal(err)
	}
	f.dispatch(issue, "handoff.recorded", when, session(worker), payload)
	return id
}

// A hand-off whose body names what it waits for (`waits_for`) is a wait inside its stage visit,
// not its end, as agent-infra's issue-stages-fill.py reads it (attach_handoff, waits_of): Dispatch's
// handoff.recorded carries the list, events.issue_facts keeps it sorted, and events.stage_visits
// keeps the visit open with each wait (wait_at, waits_for) until a hand-off that names no wait, or
// the visit's own end record, ends it. TL-21, a launched visit whose worker hands off twice with
// waits, stays open with both; TL-24's waits, then a hand-off with none, ends at that hand-off.
// TL-22's worker, whom no launch names, makes a visit with a waiting hand-off, which its next
// hand-off with no wait joins and ends, and then a second visit that waits, still open. The
// controls are the same records with no wait: TL-25 (an empty waits_for) and TL-23 (no waits_for,
// and one that is no list) end a visit at each hand-off, as every hand-off did before. The stored
// rows carry the waits as the live view gives them, and the type's summary counts an open visit
// that waits as waiting, not as an open visit (the fill's waiting and stuck visits). Controls: the
// view that reads no wait, one that makes each hand-off of no visit a visit of its own, and the
// summary that counts a waiting visit as open.
func TestAHandOffThatWaitsKeepsItsVisitOpenWithItsWaits(t *testing.T) {
	store := migratedStoreWith(t, telemetrytest.EnvOptions())
	holdTimelineRefreshes(t, store)
	f := newTimelineFixture(t)
	d := func(hm string) string { return "2026-12-20T" + hm + ":00Z" }
	spec := []string{"type:spec-change"}
	for _, key := range []string{"TL-21", "TL-22", "TL-23", "TL-24", "TL-25"} {
		f.issue(key, "issue.created", d("09:00"), d("09:00"), "todo", spec, []string{}, "ann@example.com")
	}
	f.comment("TL-21", d("10:10"), farm, "Stage started: architect tl-21-architect\nSession: ses_a21\nModel: model-a")
	f.handoffOf("TL-21", d("10:30"), "ses_a21", "architect", `{"verdict":"PLANNED","waits_for":["b/requests/TL-21.md","a/requests/TL-21.md"]}`)
	f.handoffOf("TL-21", d("11:00"), "ses_a21", "architect", `{"waits_for":["TL-23"]}`)
	f.comment("TL-24", d("10:10"), farm, "Stage started: architect tl-24-architect\nSession: ses_a24\nModel: model-a")
	f.handoffOf("TL-24", d("10:30"), "ses_a24", "architect", `{"waits_for":["TL-21"]}`)
	f.handoffOf("TL-24", d("12:00"), "ses_a24", "architect", `{"verdict":"PLANNED"}`)
	f.comment("TL-25", d("10:10"), farm, "Stage started: architect tl-25-architect\nSession: ses_a25\nModel: model-a")
	f.handoffOf("TL-25", d("10:30"), "ses_a25", "architect", `{"verdict":"PLANNED","waits_for":[]}`)
	f.comment("TL-22", d("09:05"), session("ses_p22"), "Planning notes.")
	f.handoffOf("TL-22", d("09:30"), "ses_p22", "plan", `{"waits_for":["TL-21"]}`)
	f.handoffOf("TL-22", d("10:00"), "ses_p22", "plan", `{"verdict":"PLANNED"}`)
	f.handoffOf("TL-22", d("10:40"), "ses_p22", "plan", `{"waits_for":["TL-24"]}`)
	f.comment("TL-23", d("09:05"), session("ses_p23"), "Planning notes.")
	f.handoffOf("TL-23", d("09:30"), "ses_p23", "plan", `{"verdict":"PLANNED"}`)
	f.handoffOf("TL-23", d("10:00"), "ses_p23", "plan", `{"verdict":"PLANNED"}`)
	f.handoffOf("TL-23", d("10:40"), "ses_p23", "plan", `{"waits_for":"TL-24"}`)
	f.send(store)
	refreshTimeline(t, store)

	// The event carries the list as the body gives it; the fact is the list sorted, as the fill sorts it.
	const factsQuery = "SELECT JSONExtractRaw(e.payload, 'waits_for'), f.waits_for FROM events.dispatch_events AS e FINAL " +
		"INNER JOIN (SELECT event_id, waits_for FROM events.issue_facts FINAL WHERE project = 'TL' AND issue_key = 'TL-21') AS f ON f.event_id = e.event_id " +
		"WHERE e.project = 'TL' AND e.issue_key = 'TL-21' AND e.type = 'handoff.recorded' ORDER BY e.event_id"
	const wantFacts = "[\"b/requests/TL-21.md\",\"a/requests/TL-21.md\"]\t['a/requests/TL-21.md','b/requests/TL-21.md']\n[\"TL-23\"]\t['TL-23']"
	if got := store.Query(t, telemetrytest.Admin, factsQuery); got != wantFacts {
		t.Errorf("TL-21's handoff.recorded waits and their facts:\n got %s\nwant %s", got, wantFacts)
	}

	// Each issue is read on its own, as a reader names the issue it wants (the view's comment), so
	// that each read stays under legion_dispatch_reader's limits.
	const waitsQuery = "SELECT issue_key, stage, visit, formatDateTime(started_at, '%H:%i'), start_record, formatDateTime(ended_at, '%H:%i'), end_record, open, " +
		"formatDateTime(handoff_at, '%H:%i'), arrayMap(x -> formatDateTime(x, '%H:%i'), wait_at), waits_for " +
		"FROM events.stage_visits WHERE project = 'TL' AND issue_key = '%s' ORDER BY stage, visit"
	visits := func(issue string) string {
		t.Helper()
		return timelineRows(t, store, on(waitsQuery, issue))
	}
	shipped := map[string]string{}
	var rows []string
	for _, issue := range []string{"TL-21", "TL-22", "TL-23", "TL-24", "TL-25"} {
		shipped[issue] = visits(issue)
		rows = append(rows, shipped[issue])
	}
	wantVisits := strings.Join([]string{
		"TL-21\tarchitect\t1\t10:10\tstage_started\t\\N\t\t1\t\\N\t['10:30','11:00']\t[['a/requests/TL-21.md','b/requests/TL-21.md'],['TL-23']]",
		"TL-22\tplanner\t1\t09:05\tfirst_record\t10:00\thandoff\t0\t10:00\t['09:30']\t[['TL-21']]",
		"TL-22\tplanner\t2\t\\N\tmissing\t\\N\t\t1\t\\N\t['10:40']\t[['TL-24']]",
		"TL-23\tplanner\t1\t09:05\tfirst_record\t09:30\thandoff\t0\t09:30\t[]\t[]",
		"TL-23\tplanner\t2\t\\N\tmissing\t10:00\thandoff\t0\t10:00\t[]\t[]",
		"TL-23\tplanner\t3\t\\N\tmissing\t10:40\thandoff\t0\t10:40\t[]\t[]",
		"TL-24\tarchitect\t1\t10:10\tstage_started\t12:00\thandoff\t0\t12:00\t['10:30']\t[['TL-21']]",
		"TL-25\tarchitect\t1\t10:10\tstage_started\t10:30\thandoff\t0\t10:30\t[]\t[]",
	}, "\n")
	if got := strings.Join(rows, "\n"); got != wantVisits {
		t.Errorf("events.stage_visits of TL-21 to TL-25:\n got %s\nwant %s", got, wantVisits)
	}

	const storedQuery = "SELECT issue_key, v.stage, v.visit, v.open, v.wait_at, v.waits_for FROM events.issue_timeline_rows FINAL ARRAY JOIN visits AS v " +
		"WHERE project = 'TL' ORDER BY issue_key, v.stage, v.visit"
	const liveQuery = "SELECT issue_key, stage, visit, open, wait_at, waits_for FROM events.stage_visits WHERE project = 'TL' ORDER BY issue_key, stage, visit"
	if stored, live := store.Query(t, telemetrytest.Admin, storedQuery), store.Query(t, telemetrytest.Admin, liveQuery); stored != live {
		t.Errorf("the stored visits' waits differ from the live view's:\nstored %s\n  live %s", stored, live)
	}

	const summaryQuery = "SELECT issue_type, open_visits, oldest_open_visit_minutes IS NULL, waiting_visits FROM events.issue_type_summaries(" +
		"issues = 'TL-%', since = '2026-12-20 00:00:00', until = '2026-12-21 00:00:00')"
	const wantSummary = "spec-change\t0\t1\t2"
	if got := timelineRows(t, store, summaryQuery); got != wantSummary {
		t.Errorf("events.issue_type_summaries (type, open visits, no oldest, waiting visits): got %q, want %q", got, wantSummary)
	}
	restore := changedView(t, store, "issue_type_summaries", "AND NOT issue_done AND empty(wait_at)", "AND NOT issue_done")
	if got := timelineRows(t, store, summaryQuery); got == wantSummary {
		t.Errorf("control: events.issue_type_summaries that counts a waiting visit as open still gives %q", got)
	}
	restore()

	// The loop leaves events.stage_visits as its last control made it: a check of the shipped view goes above.
	for _, control := range []struct {
		what, issue  string
		replacements []string
	}{
		{"reads no hand-off's wait", "TL-21", []string{"actor_id, ''), waits_for),", "actor_id, ''), CAST([] AS Array(String))),"}},
		{"makes each hand-off that joins no visit a visit of its own", "TL-22", []string{
			"n = 1 OR x.session != p.session OR x.stage != p.stage OR empty(p.waits)", "1"}},
	} {
		changedView(t, store, "stage_visits", control.replacements...)
		if got := visits(control.issue); got == shipped[control.issue] {
			t.Errorf("control: events.stage_visits that %s still gives %s's visits", control.what, control.issue)
		}
	}
}
