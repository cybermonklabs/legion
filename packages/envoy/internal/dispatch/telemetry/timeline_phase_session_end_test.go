package telemetry_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// A phase visit is the earlier visit of each session whose hand-off joined it (migration
// 20261226083000_stage_visits_phase_session_end, row 63's class G2). In TL-51, VLX-5145's shape, the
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
	f.send(store)

	// One ordered read of every named issue a view, its rows split by issue, so the case plans the view
	// once a read rather than once an issue.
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

	restore := changedView(t, store, "stage_visits",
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
}
