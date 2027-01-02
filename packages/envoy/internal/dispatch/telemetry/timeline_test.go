package telemetry_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/eventstoreaccess"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

func TestTheTimelineOfAFarmRunIssue(t *testing.T) {
	store := fixtureStore(t)

	wantLife := "spec-change\t\t12-10 08:00\tdone\t['08:00','08:05','14:30']\t['triage','todo','done']\t['08:00','08:05','08:08']\t[[],['TL-9'],[]]\t['ann@example.com','bob@example.com']\t12-10 14:30\t1"
	if got := timelineRows(t, store, on(livesQuery, "TL-1")); got != wantLife {
		t.Errorf("events.issue_lives of TL-1:\n got %q\nwant %q", got, wantLife)
	}
	restore := changedView(t, store, "issue_lives", "    WHERE issue_key != ''\n    GROUP BY", "    WHERE issue_key != '' AND type != 'issue.updated'\n    GROUP BY")
	if got := timelineRows(t, store, on(livesQuery, "TL-1")); got == wantLife {
		t.Errorf("control: events.issue_lives that drops issue.updated still gives TL-1's life %q", got)
	}
	restore()

	wantVisits := strings.Join([]string{
		"architect\t1\t08:10\tstage_started\t08:20\tstage_ended\t10\tses_arch\t\t\tnone\t\\N\t\\N\t\\N\t\\N",
		"planner\t1\t08:30\tfirst_record\t09:00\thandoff\t30\tses_plan\t\t\tnone\t\\N\t\\N\t\\N\t\\N",
		"implementer\t1\t09:10\tstage_started\t10:05\tstage_ended\t55\tses_impl\t\t\tnone\t\\N\t\\N\t\\N\t\\N",
		"tester\t1\t10:20\tstage_started\t10:50\thandoff\t30\tses_test\tB6\timplementer\tnone\t\\N\t\\N\t\\N\t\\N",
		"implementer\t2\t11:00\tstage_started\t11:45\tstage_ended\t45\tses_impl2\t\t\tnone\t\\N\t\\N\t\\N\t2",
		"tester\t2\t11:50\tstage_started\t12:10\tstage_ended\t20\tses_test2\t\t\tnone\t\\N\t\\N\t\\N\t2",
		"reviewer\t1\t12:15\tstage_started\t12:46\tstage_ended\t31\tses_rev\t\t\tnone\t\\N\t\\N\t\\N\t\\N",
		"reviewer\t2\t12:20\tstage_started\t12:40\thandoff\t20\tses_rev2\t\t\tnone\t\\N\t\\N\t\\N\t\\N",
		"architect\t2\t14:10\tstage_started\t14:20\tstage_ended\t10\tses_arch2\t\t\tnone\t\\N\t\\N\t\\N\t2",
	}, "\n")
	if got := timelineRows(t, store, on(visitsQuery, "TL-1")); got != wantVisits {
		t.Errorf("events.stage_visits of TL-1:\n got %s\nwant %s", got, wantVisits)
	}
	for _, control := range []struct {
		what, view   string
		replacements []string
	}{
		{"drops handoff.recorded", "stage_visit_lists", []string{"type IN ('comment.created', 'comment.deleted', 'handoff.recorded')", "type IN ('comment.created', 'comment.deleted')"}},
		{"joins a hand-off to its stage's newest visit whatever its session", "stage_visit_lists", []string{"\n                        AND (x.session = '' OR h.session = '' OR x.session = h.session), record_list)", ", record_list)"}},
		{"ignores a return's Record line", "stage_visits", []string{"(x.record_comment != '' AND has(y.comment_ids, x.record_comment))\n            OR (x.record_handoff != '' AND has(y.handoff_ids, x.record_handoff))", "0"}},
	} {
		restore := changedView(t, store, control.view, control.replacements...)
		if got := timelineRows(t, store, on(visitsQuery, "TL-1")); got == wantVisits {
			t.Errorf("control: events.%s that %s still gives TL-1's visits", control.view, control.what)
		}
		restore()
	}

	const pullQuery = "SELECT repo, number, formatDateTime(opened_at, '%H:%i'), formatDateTime(reviewed_at, '%H:%i'), formatDateTime(approved_at, '%H:%i'), " +
		"formatDateTime(queued_at, '%H:%i'), formatDateTime(merged_at, '%H:%i'), code_owner_wait_s, queue_wait_s, queue_removals " +
		"FROM events.issue_pull_requests WHERE project = 'TL' AND issue_key = 'TL-1'"
	const wantPull = "acme/widgets\t7\t12:30\t12:44\t13:30\t13:32\t14:00\t2760\t1680\t0"
	if got := timelineRows(t, store, pullQuery); got != wantPull {
		t.Errorf("events.issue_pull_requests of TL-1: got %q, want %q", got, wantPull)
	}
	restore = changedView(t, store, "issue_pull_requests", "arrayLastIndex(x -> x.2 = 'reviewed' AND x.3 NOT IN", "arrayFirstIndex(x -> x.2 = 'reviewed' AND x.3 NOT IN")
	if got := timelineRows(t, store, pullQuery); got == wantPull {
		t.Errorf("control: events.issue_pull_requests that takes the first review still gives %q", got)
	}
	restore()
	restore = refilledPullRequestFacts(t, store, "ifNull(multiIf(kind = 'review', parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'submitted_at'), 3, 'UTC'), "+
		"event = 'merged', parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'merged_at'), 3, 'UTC'), "+
		"parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'updated_at'), 3, 'UTC')), received_at)")
	if got := timelineRows(t, store, pullQuery); got == wantPull {
		t.Errorf("control: events.pull_request_facts that dates a queue move by updated_at still gives %q", got)
	}
	restore()
	if got := timelineRows(t, store, pullQuery); got != wantPull {
		t.Errorf("events.issue_pull_requests of TL-1 after the agent's fill again: got %q, want %q", got, wantPull)
	}

	const waitsQuery = "SELECT ask_id, ask_kind, person, formatDateTime(from_at, '%H:%i'), formatDateTime(to_at, '%H:%i'), minutes, open " +
		"FROM events.person_waits WHERE project = 'TL' AND issue_key = 'TL-1' ORDER BY from_at"
	const wantWaits = "ask-1\tquestion\tann@example.com\t08:40\t09:05\t25\t0\nask-1\tquestion\tbob@example.com\t09:05\t09:20\t15\t0"
	if got := timelineRows(t, store, waitsQuery); got != wantWaits {
		t.Errorf("events.person_waits of TL-1:\n got %q\nwant %q", got, wantWaits)
	}
	restore = changedView(t, store, "person_waits", "arrayConcat(arrayMap(x -> x.1, ev), arrayMap(x -> x.1, assignees), arrayMap(x -> x.1, defaults))", "arrayMap(x -> x.1, ev)")
	if got := timelineRows(t, store, waitsQuery); got == wantWaits {
		t.Errorf("control: events.person_waits that does not cut a wait at a change of assignee still gives %q", got)
	}
	restore()

	wantIntervals := strings.Join([]string{
		"1\t08:00\t08:05\t5\twait\tnot ready\t\t\ttriage",
		"2\t08:05\t08:08\t3\twait\tblocked by another issue\t\t\tTL-9",
		"3\t08:08\t08:10\t2\twait\tbefore first stage\t\t\t",
		"4\t08:10\t08:20\t10\tstage\tarchitect\t\t\t1",
		"5\t08:20\t08:30\t10\twait\thandover\t\t\t",
		"6\t08:30\t09:00\t30\tstage\tplanner\t\t\t1",
		"7\t09:00\t09:05\t5\twait\ton a person\t\tann@example.com\tquestion",
		"8\t09:05\t09:10\t5\twait\ton a person\t\tbob@example.com\tquestion",
		"9\t09:10\t10:05\t55\tstage\timplementer\t\t\t1",
		"10\t10:05\t10:20\t15\twait\thandover\t\t\t",
		"11\t10:20\t10:50\t30\tstage\ttester\t\t\t1",
		"12\t10:50\t11:00\t10\twait\thandover\t\t\t",
		"13\t11:00\t11:45\t45\tstage\timplementer\t\t\t2",
		"14\t11:45\t11:50\t5\twait\thandover\t\t\t",
		"15\t11:50\t12:10\t20\tstage\ttester\t\t\t2",
		"16\t12:10\t12:15\t5\twait\thandover\t\t\t",
		"17\t12:15\t12:46\t31\tstage\treviewer\t\t\t1",
		"18\t12:46\t13:30\t44\twait\tcode owner approval\t\t\t",
		"19\t13:30\t13:32\t2\twait\tmerge\t\t\t",
		"20\t13:32\t14:00\t28\twait\tmerge queue\t\t\t",
		"21\t14:00\t14:10\t10\twait\tmerge\t\t\t",
		"22\t14:10\t14:20\t10\tstage\tarchitect\t\t\t2",
		"23\t14:20\t14:30\t10\twait\tto done\t\t\t",
	}, "\n")
	if got := timelineRows(t, store, on(intervalsQuery, "TL-1")); got != wantIntervals {
		t.Errorf("events.issue_intervals of TL-1:\n got %s\nwant %s", got, wantIntervals)
	}
	if got := timelineRows(t, store, "SELECT sum(minutes) FROM events.issue_intervals WHERE project = 'TL' AND issue_key = 'TL-1'"); got != "390" {
		t.Errorf("TL-1's segments add to %s minutes, want its 390 minutes from filing to done", got)
	}
	restore = changedView(t, store, "issue_intervals", "FROM events.issue_pull_requests\n", "FROM events.issue_pull_requests WHERE 0\n")
	if got := timelineRows(t, store, on(intervalsQuery, "TL-1")); got == wantIntervals {
		t.Errorf("control: events.issue_intervals that reads no pull request still gives TL-1's timeline")
	}
	restore()

	const eventsQuery = "SELECT source, count() FROM events.issue_events WHERE project = 'TL' AND issue_key = 'TL-1' GROUP BY source ORDER BY source"
	const wantEvents = "dispatch\t31\ngithub\t7"
	if got := timelineRows(t, store, eventsQuery); got != wantEvents {
		t.Errorf("events.issue_events of TL-1 by source: got %q, want %q", got, wantEvents)
	}
	restore = changedView(t, store, "pull_request_credits", "argMax(to_issue, (issued_at, event_id)) AS issue_key", "argMin(to_issue, (issued_at, event_id)) AS issue_key")
	if got := timelineRows(t, store, eventsQuery); got == wantEvents {
		t.Errorf("control: events.issue_events over the oldest credit of each pull request still gives %q", got)
	}
	restore()
}

func TestTheTimelineOfALegionRunIssue(t *testing.T) {
	store := fixtureStore(t)

	wantVisits := strings.Join([]string{
		"architect\t1\t09:01\tphase\t09:12\tphase\t11\t\t\t\tclaim\t8\t2\t1\t\\N",
		"planner\t1\t09:45\tphase\t10:30\tphase\t45\t\t\t\tclaim\t33\t10\t2\t\\N",
		"implementer\t1\t10:30\tphase\t11:30\tphase\t60\t\t\t\tclaim\t48\t10\t2\t\\N",
		"tester\t1\t11:30\tphase\t12:00\tphase\t30\t\t\t\tclaim\t19\t10\t0\t\\N",
		"reviewer\t1\t12:00\tphase\t12:30\tphase\t30\t\tphase\timplementer\tclaim\t20\t10\t0\t\\N",
		"implementer\t2\t12:30\tphase\t13:00\tphase\t30\t\t\t\tclaim\t19\t10\t0\t\\N",
		"reviewer\t2\t13:00\tphase\t13:15\tphase\t15\t\t\t\tclaim\t10\t5\t0\t\\N",
		"merger\t1\t13:15\tphase\t13:30\tphase\t15\t\t\t\tclaim\t5\t10\t0\t\\N",
	}, "\n")
	if got := timelineRows(t, store, on(visitsQuery, "TL-2")); got != wantVisits {
		t.Errorf("events.stage_visits of TL-2:\n got %s\nwant %s", got, wantVisits)
	}
	for _, control := range []struct {
		what         string
		replacements []string
	}{
		{"reads no claim state", []string{"claim_row), field = 'claim'),", "claim_row), field = 'claim' AND 0),"}},
		{"starts a phase's visit at its entry, not its slot", []string{"if(empty(slots), p.started_at,", "if(1, p.started_at,"}},
	} {
		restore := changedView(t, store, "stage_visit_lists", control.replacements...)
		if got := timelineRows(t, store, on(visitsQuery, "TL-2")); got == wantVisits {
			t.Errorf("control: events.stage_visit_lists that %s still gives TL-2's visits", control.what)
		}
		restore()
	}

	wantIntervals := strings.Join([]string{
		"1\t09:00\t09:01\t1\twait\tbefore first stage\t\t\t",
		"2\t09:01\t09:02\t1\tstage\tarchitect\tqueued\t\t1",
		"3\t09:02\t09:10\t8\tstage\tarchitect\tworking\t\t1",
		"4\t09:10\t09:12\t2\tstage\tarchitect\tidle\t\t1",
		"5\t09:12\t09:40\t28\twait\ton a person\t\tdee@example.com\tquestion",
		"6\t09:40\t09:45\t5\twait\tslot\t\t\tplanner",
		"7\t09:45\t09:47\t2\tstage\tplanner\tqueued\t\t1",
		"8\t09:47\t10:20\t33\tstage\tplanner\tworking\t\t1",
		"9\t10:20\t10:30\t10\tstage\tplanner\tidle\t\t1",
		"10\t10:30\t10:32\t2\tstage\timplementer\tqueued\t\t1",
		"11\t10:32\t11:20\t48\tstage\timplementer\tworking\t\t1",
		"12\t11:20\t11:30\t10\tstage\timplementer\tidle\t\t1",
		"13\t11:30\t11:31\t1\tstage\ttester\t\t\t1",
		"14\t11:31\t11:50\t19\tstage\ttester\tworking\t\t1",
		"15\t11:50\t12:00\t10\tstage\ttester\tidle\t\t1",
		"16\t12:00\t12:20\t20\tstage\treviewer\tworking\t\t1",
		"17\t12:20\t12:30\t10\tstage\treviewer\tidle\t\t1",
		"18\t12:30\t12:31\t1\tstage\timplementer\t\t\t2",
		"19\t12:31\t12:50\t19\tstage\timplementer\tworking\t\t2",
		"20\t12:50\t13:00\t10\tstage\timplementer\tidle\t\t2",
		"21\t13:00\t13:10\t10\tstage\treviewer\tworking\t\t2",
		"22\t13:10\t13:15\t5\tstage\treviewer\tidle\t\t2",
		"23\t13:15\t13:20\t5\tstage\tmerger\tworking\t\t1",
		"24\t13:20\t13:30\t10\tstage\tmerger\tidle\t\t1",
	}, "\n")
	if got := timelineRows(t, store, on(intervalsQuery, "TL-2")); got != wantIntervals {
		t.Errorf("events.issue_intervals of TL-2:\n got %s\nwant %s", got, wantIntervals)
	}
	restore := changedView(t, store, "person_waits", "defaults[arrayLastIndex(x -> x.1 <= c, defaults)].2,", "'unknown',")
	if got := timelineRows(t, store, on(intervalsQuery, "TL-2")); got == wantIntervals {
		t.Errorf("control: events.person_waits that ignores the project's default assignee still gives TL-2's timeline")
	}
	restore()
}

func TestTheTimelineOfStepsAReopenAndAnOpenVisit(t *testing.T) {
	store := fixtureStore(t)

	wantVisits := strings.Join([]string{
		"tester\t1\t10:10\tstep\t10:40\tstep\t30\tses_t3\t\t\tnone\t\\N\t\\N\t\\N\t1",
		"implementer\t1\t10:45\tstep\t11:30\tstep\t45\tses_i3\tstep\ttester\tnone\t\\N\t\\N\t\\N\t1",
		"tester\t2\t11:35\tstep\t11:50\tstep\t15\tses_t3b\t\t\tnone\t\\N\t\\N\t\\N\t2",
		"implementer\t2\t13:10\tprompt\t13:30\thandoff\t20\tses_i3\t\t\tnone\t\\N\t\\N\t\\N\t\\N",
		"merger\t1\t14:00\tstep\t14:30\tstep\t30\t\t\t\tnone\t\\N\t\\N\t\\N\t\\N",
	}, "\n")
	if got := timelineRows(t, store, on(visitsQuery, "TL-3")); got != wantVisits {
		t.Errorf("events.stage_visits of TL-3:\n got %s\nwant %s", got, wantVisits)
	}
	for _, control := range []struct {
		what, view   string
		replacements []string
	}{
		{"takes a record's oldest write", "stage_visit_lists", []string{"argMax(payload, event_id) AS record", "argMin(payload, event_id) AS record"}},
		{"keeps a refused prompt", "stage_visit_lists", []string{"lane_kind = 'prompt' AND refused_sends < sends", "lane_kind = 'prompt'"}},
		{"takes a claim state though it overlaps no visit", "stage_visits", []string{
			"(y.stage, assumeNotNull(y.started_at), toUInt8(1),", "(y.stage, toDateTime64(0, 3, 'UTC'), toUInt8(1),",
			"(y.stage, ifNull(y.ended_at, as_of), toUInt8(2),", "(y.stage, toDateTime64('2200-01-01 00:00:00', 3, 'UTC'), toUInt8(2),"}},
	} {
		restore := changedView(t, store, control.view, control.replacements...)
		if got := timelineRows(t, store, on(visitsQuery, "TL-3")); got == wantVisits {
			t.Errorf("control: events.%s that %s still gives TL-3's visits", control.view, control.what)
		}
		restore()
	}

	wantIntervals := strings.Join([]string{
		"1\t10:00\t10:10\t10\twait\tbefore first stage\t\t\t",
		"2\t10:10\t10:40\t30\tstage\ttester\t\t\t1",
		"3\t10:40\t10:45\t5\twait\thandover\t\t\t",
		"4\t10:45\t11:30\t45\tstage\timplementer\t\t\t1",
		"5\t11:30\t11:35\t5\twait\thandover\t\t\t",
		"6\t11:35\t11:50\t15\tstage\ttester\t\t\t2",
		"7\t11:50\t12:00\t10\twait\thandover\t\t\t",
		"8\t12:00\t13:00\t60\twait\tdone\t\t\tdone",
		"9\t13:00\t13:10\t10\twait\thandover\t\t\t",
		"10\t13:10\t13:30\t20\tstage\timplementer\t\t\t2",
		"11\t13:30\t14:00\t30\twait\thandover\t\t\t",
		"12\t14:00\t14:30\t30\tstage\tmerger\t\t\t1",
		"13\t14:30\t15:00\t30\twait\tto done\t\t\t",
	}, "\n")
	if got := timelineRows(t, store, on(intervalsQuery, "TL-3")); got != wantIntervals {
		t.Errorf("events.issue_intervals of TL-3:\n got %s\nwant %s", got, wantIntervals)
	}
	const wantLife = "proof\t\t12-12 10:00\tdone\t['10:00','12:00','13:00','15:00']\t['todo','done','in_progress','done']\t['10:00']\t[[]]\t['']\t12-12 15:00\t2"
	if got := timelineRows(t, store, on(livesQuery, "TL-3")); got != wantLife {
		t.Errorf("events.issue_lives of TL-3:\n got %q\nwant %q", got, wantLife)
	}

	if got, want := timelineRows(t, store, on(intervalsQuery, "TL-4")), "1\t09:00\t10:00\t60\twait\tno stage\t\t\t"; got != want {
		t.Errorf("events.issue_intervals of TL-4: got %q, want %q", got, want)
	}
	if got, want := timelineRows(t, store, "SELECT issue_type, type_reason FROM events.issue_lives WHERE project = 'TL' AND issue_key = 'TL-4'"), "unknown\tno type: label"; got != want {
		t.Errorf("events.issue_lives of TL-4: got %q, want %q", got, want)
	}

	open := timelineRows(t, store, "SELECT stage, open, minutes IS NULL, end_record, age_minutes > dateDiff('minute', toDateTime64('2026-12-12 20:10:00', 3, 'UTC'), now64(3, 'UTC')) - 1 "+
		"FROM events.stage_visits WHERE project = 'TL' AND issue_key = 'TL-5'")
	if want := "implementer\t1\t1\t\t1"; open != want {
		t.Errorf("events.stage_visits of TL-5's open visit (stage, open, no length, no end, age to now): got %q, want %q", open, want)
	}
	if got, want := timelineRows(t, store, "SELECT segment, open FROM events.issue_intervals WHERE project = 'TL' AND issue_key = 'TL-5' ORDER BY position"), "before first stage\t0\nimplementer\t1"; got != want {
		t.Errorf("events.issue_intervals of TL-5: got %q, want %q", got, want)
	}
}

// TestTheFiguresLeaveOutTheStepsOfAnotherProjectsDaemon: the board's readers need not see every project whose daemon
// recorded a step on an issue. So each of the four figures leaves out a step that another project's daemon recorded first,
// for every reader alike, and keeps the steps of the issue's own daemon and of a person. TL-81 has both kinds: HID's tester
// from 10:50 to 11:20, HID's planner from 12:10 to 12:40 and the step of an agent that is no daemon count nowhere, and a
// later write by the other daemon changes neither side. TL-82 has HID's tester alone, so it has the phase that its own
// daemon ran, as an issue without steps has.
func TestTheFiguresLeaveOutTheStepsOfAnotherProjectsDaemon(t *testing.T) {
	store := migratedStore(t)
	holdTimelineRefreshes(t, store)
	f := newTimelineFixture(t)
	d := func(hm string) string { return "2026-12-12T" + hm + ":00Z" }
	step := func(actor model.Actor, issue, written, id, kind, role, started, ended string) {
		t.Helper()
		payload := map[string]any{"id": id, "kind": kind, "role": role, "session": "ses_" + id, "started_at": d(started)}
		if ended != "" {
			payload["ended_at"], payload["result"] = d(ended), "passed"
		}
		f.recordBy(actor, issue, d(written), payload)
	}
	other := session("legion-daemon:HID")
	proof := []string{"type:proof"}
	f.issue("TL-81", "issue.created", d("10:00"), d("10:00"), "todo", proof, []string{}, "")
	step(daemon, "TL-81", "10:40", "own-tester", "step", "tester", "10:10", "10:40")
	step(other, "TL-81", "11:20", "other-tester", "step", "tester", "10:50", "11:20")
	step(daemon, "TL-81", "11:30", "own-implementer", "step", "implementer", "11:30", "")
	step(other, "TL-81", "12:00", "own-implementer", "step", "implementer", "11:30", "12:00")
	step(other, "TL-81", "12:10", "other-planner", "step", "planner", "12:10", "")
	step(daemon, "TL-81", "12:40", "other-planner", "step", "planner", "12:10", "12:40")
	step(session("ses_an-agent"), "TL-81", "12:44", "agent-architect", "step", "architect", "12:41", "12:44")
	step(person, "TL-81", "12:55", "person-merger", "merge", "merger", "12:45", "12:55")
	f.issue("TL-81", "issue.closed", d("13:00"), d("10:00"), "done", proof, []string{}, "")
	f.issue("TL-82", "issue.created", d("10:00"), d("10:00"), "todo", proof, []string{}, "")
	f.state("TL-82", d("10:05"), change("phase", nil, "reviewing"), change("slot", nil, 0))
	step(other, "TL-82", "10:40", "other-alone", "step", "tester", "10:10", "10:40")
	f.state("TL-82", d("10:45"), change("phase", "reviewing", "done"), change("slot", 0, nil))
	f.issue("TL-82", "issue.closed", d("11:00"), d("10:00"), "done", proof, []string{}, "")
	f.send(store)
	refreshTimeline(t, store)

	const window = "issues = 'TL-8%', since = '2026-12-12 00:00:00', until = '2026-12-13 00:00:00'"
	figures := []struct{ view, query, want string }{
		{"issue_stage_figures", "SELECT issue_key, stage, visits, repeat_visits, minutes FROM events.issue_stage_figures WHERE project = 'TL' ORDER BY issue_key, stage",
			strings.Join([]string{
				"TL-81\timplementer\t1\t0\t30",
				"TL-81\tmerger\t1\t0\t10",
				"TL-81\ttester\t1\t0\t30",
				"TL-82\treviewer\t1\t0\t40",
			}, "\n")},
		{"issue_segment_figures", "SELECT issue_key, kind, segment, segments, minutes FROM events.issue_segment_figures WHERE project = 'TL' ORDER BY issue_key, kind, segment",
			strings.Join([]string{
				"TL-81\tstage\timplementer\t1\t30",
				"TL-81\tstage\tmerger\t1\t10",
				"TL-81\tstage\ttester\t1\t30",
				"TL-81\twait\tbefore first stage\t1\t10",
				"TL-81\twait\thandover\t2\t95",
				"TL-81\twait\tto done\t1\t5",
				"TL-82\tstage\treviewer\t1\t40",
				"TL-82\twait\tbefore first stage\t1\t5",
				"TL-82\twait\tto done\t1\t15",
			}, "\n")},
		{"stage_stats", "SELECT segment, ended, round(hours * 60) FROM events.stage_stats(" + window + ") WHERE kind = 'stage' ORDER BY segment",
			"implementer\t1\t30\nmerger\t1\t10\nreviewer\t1\t40\ntester\t1\t30"},
		{"issue_type_summaries", "SELECT issue_type, finished, largest_segment FROM events.issue_type_summaries(" + window + ") ORDER BY issue_type",
			"proof\t2\twait handover"},
	}
	for _, figure := range figures {
		if got := timelineRows(t, store, figure.query); got != figure.want {
			t.Errorf("events.%s:\n got %s\nwant %s", figure.view, got, figure.want)
		}
	}
	restore := changedView(t, store, "stage_visit_lists",
		"HAVING argMin(actor_kind, event_id) != 'session' OR argMin(actor_id, event_id) = concat('legion-daemon:', project)\n", "")
	defer restore()
	refreshIssue(t, store, "TL", "TL-81")
	refreshIssue(t, store, "TL", "TL-82")
	for _, figure := range figures {
		if got := timelineRows(t, store, figure.query); got == figure.want {
			t.Errorf("control: with the steps of every daemon in events.stage_visit_lists, events.%s still gives\n%s", figure.view, got)
		}
	}
}

func TestTheTimelinesFiguresByIssueType(t *testing.T) {
	store := fixtureStore(t)
	admin := store.Client(telemetrytest.Admin)
	const window = "issues = 'TL-%', since = '2026-12-10 00:00:00', until = '2026-12-13 00:00:00'"

	finishedQuery := "SELECT issue_type, period, period_start, finished, round(p50_hours, 4), round(p90_hours, 4) FROM events.issues_finished(" + window + ") ORDER BY issue_type, period, period_start"
	wantFinished := strings.Join([]string{
		"docs\tday\t2026-12-12\t1\t0.6667\t0.6667",
		"docs\tweek\t2026-12-07\t1\t0.6667\t0.6667",
		"proof\tday\t2026-12-11\t1\t4.5\t4.5",
		"proof\tday\t2026-12-12\t1\t5\t5",
		"proof\tweek\t2026-12-07\t2\t4.75\t4.95",
		"spec-change\tday\t2026-12-10\t1\t6.5\t6.5",
		"spec-change\tweek\t2026-12-07\t1\t6.5\t6.5",
		"unknown\tday\t2026-12-12\t1\t1\t1",
		"unknown\tweek\t2026-12-07\t1\t1\t1",
	}, "\n")
	const markFigures = "INSERT INTO events.timeline_changes (project, issue_key) SELECT DISTINCT project, issue_key FROM events.issue_facts"
	refreshFigures := func(phase string) {
		t.Helper()
		if err := admin.Exec(t.Context(), markFigures); err != nil {
			t.Fatalf("mark finish times for %s: %v", phase, err)
		}
		// This fixture fits in one batch. Compare its rows instead of aging the marks.
		refreshTimeline(t, store)
		const stored = "SELECT issue_key, life.done_at FROM events.issue_timeline_rows FINAL WHERE project = 'TL' AND life.done_at IS NOT NULL ORDER BY issue_key"
		const live = "SELECT issue_key, done_at FROM events.issue_lives WHERE project = 'TL' AND done_count > 0 AND done_at IS NOT NULL ORDER BY issue_key"
		if got, want := timelineRows(t, store, stored), timelineRows(t, store, live); got != want {
			t.Errorf("finish times differ after %s:\nstored %s\n  live %s", phase, got, want)
		}
	}
	if got := timelineRows(t, store, finishedQuery); got != wantFinished {
		t.Errorf("events.issues_finished:\n got %s\nwant %s", got, wantFinished)
	}
	restore := changedView(t, store, "issue_lives", "toNullable(status_at[-1]), first_closed) AS done_at",
		"toNullable(status_at[indexOf(status_to, 'done')]), first_closed) AS done_at")
	refreshFigures("first completion")
	if got := timelineRows(t, store, finishedQuery); got == wantFinished {
		t.Errorf("control: events.issues_finished over a first move to done still gives %s", got)
	}
	restore()
	refreshFigures("restored completion")

	statsQuery := "SELECT issue_type, kind, segment, ended, round(p50_minutes, 4), round(p90_minutes, 4), round(hours, 4), round(share, 4) " +
		"FROM events.stage_stats(" + window + ") WHERE (issue_type, kind, segment) IN (('spec-change', 'stage', 'implementer'), " +
		"('spec-change', 'wait', 'handover'), ('spec-change', 'wait', 'before first stage'), ('spec-change', 'wait', 'merge'), " +
		"('spec-change', 'stage', 'reviewer'), ('proof', 'stage', 'implementer'), ('proof', 'wait', 'done'), ('docs', 'stage', 'writer'), " +
		"('docs', 'wait', 'before first stage')) ORDER BY issue_type, kind, segment"
	wantStats := strings.Join([]string{
		"docs\tstage\twriter\t0\t\\N\t\\N\t0.5\t0.75",
		"docs\twait\tbefore first stage\t1\t10\t10\t0.1667\t0.25",
		"proof\tstage\timplementer\t4\t37.5\t55.5\t2.5833\t0.2719",
		"proof\twait\tdone\t1\t60\t60\t1\t0.1053",
		"spec-change\tstage\timplementer\t2\t50\t54\t5.5\t0.5238",
		"spec-change\tstage\treviewer\t2\t25.5\t29.9\t0.5167\t0.0492",
		"spec-change\twait\tbefore first stage\t2\t6\t9.2\t0.2\t0.019",
		"spec-change\twait\thandover\t5\t10\t13\t0.75\t0.0714",
		"spec-change\twait\tmerge\t2\t6\t9.2\t0.2\t0.019",
	}, "\n")
	if got := timelineRows(t, store, statsQuery); got != wantStats {
		t.Errorf("events.stage_stats:\n got %s\nwant %s", got, wantStats)
	}
	const wantShares = "docs\t1\nproof\t1\nspec-change\t1\nunknown\t1"
	const sharesQuery = "SELECT issue_type, round(sum(share), 9) FROM events.stage_stats(" + window + ") GROUP BY issue_type ORDER BY issue_type"
	if got := timelineRows(t, store, sharesQuery); got != wantShares {
		t.Errorf("events.stage_stats' shares by type: got %q, want %q", got, wantShares)
	}
	restore = changedView(t, store, "stage_stats", "OVER (PARTITION BY project, issue_type)", "OVER (PARTITION BY project)")
	if got := timelineRows(t, store, sharesQuery); got == wantShares {
		t.Errorf("control: events.stage_stats with a share over every type still gives each type's shares adding to 1")
	}
	restore()

	summaryQuery := "SELECT issue_type, finished, finished_last_7_days, round(p50_hours_to_finish, 4), round(p90_hours_to_finish, 4), open_visits, " +
		"length(open_visit_minutes), largest_segment, round(largest_share, 4) FROM events.issue_type_summaries(" + window + ") ORDER BY issue_type"
	wantSummary := strings.Join([]string{
		"docs\t1\t1\t0.6667\t0.6667\t0\t0\tstage writer\t0.75",
		"proof\t2\t2\t4.75\t4.95\t0\t0\tstage implementer\t0.2719",
		"spec-change\t1\t1\t6.5\t6.5\t1\t1\tstage implementer\t0.5238",
		"unknown\t1\t1\t1\t1\t0\t0\twait no stage\t1",
	}, "\n")
	if got := timelineRows(t, store, summaryQuery); got != wantSummary {
		t.Errorf("events.issue_type_summaries:\n got %s\nwant %s", got, wantSummary)
	}
	restore = changedView(t, store, "issue_type_summaries", "AND open AND started_at IS NOT NULL AND NOT issue_done", "AND open AND started_at IS NOT NULL")
	if got := timelineRows(t, store, summaryQuery); got == wantSummary {
		t.Errorf("control: events.issue_type_summaries that counts an open visit of a done issue as stuck still gives %s", got)
	}
	restore()

	f := newTimelineFixture(t)
	f.event = 97000
	at := "2026-12-12T12:00:00Z"
	f.issue("TL-7", "issue.created", at, at, "todo", []string{"type:chore"}, []string{}, "")
	f.issue("TL-7", "issue.closed", at, at, "done", []string{"type:chore"}, []string{}, "")
	f.send(store)
	refreshTimeline(t, store)
	const choreFinished = "SELECT period, period_start, finished, p50_hours FROM events.issues_finished(" + window + ") WHERE issue_type = 'chore' ORDER BY period"
	const wantChoreFinished = "day\t2026-12-12\t1\t0\nweek\t2026-12-07\t1\t0"
	const choreSummary = "SELECT finished, p50_hours_to_finish FROM events.issue_type_summaries(" + window + ") WHERE issue_type = 'chore'"
	const wantChoreSummary = "1\t0"
	if got := timelineRows(t, store, choreFinished); got != wantChoreFinished {
		t.Errorf("events.issues_finished of TL-7, filed and done in one instant: got %q, want %q", got, wantChoreFinished)
	}
	if got := timelineRows(t, store, choreSummary); got != wantChoreSummary {
		t.Errorf("events.issue_type_summaries of TL-7, filed and done in one instant: got %q, want %q", got, wantChoreSummary)
	}
	if got := timelineRows(t, store, "SELECT count() FROM events.issue_intervals WHERE project = 'TL' AND issue_key = 'TL-7'"); got != "0" {
		t.Errorf("events.issue_intervals gives TL-7 %s segments, want none, so the controls below test what they should", got)
	}
	restore = changedView(t, store, "issues_finished", "AND life.done_at IS NOT NULL AND done", "AND notEmpty(segments) AND life.done_at IS NOT NULL AND done")
	if got := timelineRows(t, store, choreFinished); got == wantChoreFinished {
		t.Errorf("control: events.issues_finished that needs a segment still counts TL-7: %q", got)
	}
	restore()
	restore = changedView(t, store, "issue_type_summaries", "AND life.done_at IS NOT NULL AND at", "AND notEmpty(segments) AND life.done_at IS NOT NULL AND at")
	if got := timelineRows(t, store, choreSummary); got == wantChoreSummary {
		t.Errorf("control: events.issue_type_summaries that needs a segment still counts TL-7: %q", got)
	}
	restore()
}

func TestLegionReaderReadsTheTimelineOfAPublicProjectAlone(t *testing.T) {
	store := fixtureStore(t)
	const segments = "SELECT (SELECT count() FROM events.issue_intervals_public WHERE project = 'TL' AND issue_key = 'TL-1'), " +
		"(SELECT count() FROM events.issue_timeline_public WHERE project = 'TL' AND issue_key = 'TL-1')"
	const pulls = "SELECT (SELECT count() FROM events.issue_pull_requests_public WHERE project = 'TL' AND issue_key = 'TL-1'), " +
		"(SELECT count() FROM events.issue_events_public WHERE project = 'TL' AND issue_key = 'TL-1' AND source = 'github'), " +
		"(SELECT countIf(ref LIKE 'pr/%') FROM events.issue_intervals_public WHERE project = 'TL' AND issue_key = 'TL-1'), " +
		"(SELECT countIf(ref LIKE 'pr/%') FROM events.issue_timeline_public WHERE project = 'TL' AND issue_key = 'TL-1')"
	if got := store.Query(t, telemetrytest.Reader, segments); got != "0\t0" {
		t.Errorf("legion_reader reads %q segments of TL-1 in issue_intervals_public and issue_timeline_public before TL is marked public, want none", got)
	}
	for _, view := range []string{"issue_intervals", "issue_timeline"} {
		if _, err := store.Client(telemetrytest.Reader).Query(t.Context(), "SELECT count() FROM events."+view); !eventstoreaccess.IsCode(err, accessDenied) {
			t.Errorf("legion_reader reading events.%s = %v, want ACCESS_DENIED", view, err)
		}
	}

	f := newTimelineFixture(t)
	f.event = 90000
	f.dispatch("", "project.access_changed", "2026-12-13T00:00:00Z", person, map[string]any{"visibility": "public"})
	f.send(store)
	if got := store.Query(t, telemetrytest.Reader, segments); got != "23\t23" {
		t.Errorf("legion_reader reads %q segments of TL-1 in issue_intervals_public and issue_timeline_public once a stream event marks TL public, want its 23 of each", got)
	}
	if got := store.Query(t, telemetrytest.Reader, pulls); got != "0\t0\t0\t0" {
		t.Errorf("legion_reader reads TL-1's pull requests, GitHub deliveries and pull-request refs of both segment views %q before any snapshot, want none", got)
	}

	snapshot := func(projects ...telemetry.Visibility) {
		t.Helper()
		if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), projects); err != nil {
			t.Fatal(err)
		}
	}
	snapshot(telemetry.Visibility{Project: "TL", EventID: 90001, Visibility: model.ProjectPublic, Repositories: []string{"acme/widgets"}})
	if got := store.Query(t, telemetrytest.Reader, pulls); got != "1\t7\t2\t2" {
		t.Errorf("control: legion_reader reads TL-1's pull requests, GitHub deliveries and pull-request refs of both segment views %q once a snapshot names its repository public, want 1, 7, 2 and 2", got)
	}
	snapshot(telemetry.Visibility{Project: "TL", EventID: 90002, Visibility: model.ProjectPublic, Repositories: []string{"acme/widgets"}},
		telemetry.Visibility{Project: "PV", EventID: 90002, Visibility: "private", Repositories: []string{"acme/widgets"}})
	if got := store.Query(t, telemetrytest.Reader, pulls); got != "0\t0\t0\t0" {
		t.Errorf("legion_reader reads TL-1's pull requests, GitHub deliveries and pull-request refs of both segment views %q once a private project names the repository, want none", got)
	}
	if got := store.Query(t, telemetrytest.Reader, segments); got != "23\t23" {
		t.Errorf("legion_reader reads %q segments of TL-1 in issue_intervals_public and issue_timeline_public once a private project names its repository, want its 23 of each, the pull-request waits without a ref", got)
	}
	window := "issues = 'TL-%', since = '2026-12-10 00:00:00', until = '2026-12-13 00:00:00'"
	if got := store.Query(t, telemetrytest.Reader, "SELECT count() FROM events.issue_type_summaries_public("+window+")"); got != "4" {
		t.Errorf("legion_reader reads %s type rows of TL, want 4", got)
	}
}

const (
	treeFactsVersion = 20261222030200
	treeFactsSchema  = "schema/20261222030200_tree_facts.up.sql"
)

func rootsQuery(view, issues, at string) string {
	return fmt.Sprintf("SELECT project, issue_key, parent, root, depth FROM events.%s(issues = '%s', at = '%s') ORDER BY issue_key", view, issues, at)
}

func checkTreeFacts(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	const filed, moved, before, closed = "2026-12-15 09:00:00", "2026-12-17 10:00:00.125", "2026-12-17 10:00:00.124", "2026-12-19 09:00:00"
	whole := func(parent, status string) string {
		return fmt.Sprintf(`{"parent":"%s","status":"%s","labels":[]}`, parent, status)
	}
	exec := func(t *testing.T, login eventstoreaccess.Login, sql string) {
		t.Helper()
		if err := store.Client(login).Exec(t.Context(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	row := func(table string, id int, event, project, key, at, parent, status string) {
		t.Helper()
		dispatchRow(t, store, table, id, event, project, key, at, whole(parent, status))
	}
	row(liveEvents, 9500001, "issue.created", "TR", "TR-1", filed, "", "todo")
	row(liveEvents, 9500002, "issue.created", "TR", "TR-2", filed, "TR-1", "todo")
	row(historyEvents, 9500003, "issue.created", "TR", "TR-3", filed, "TR-2", "todo")
	row(historyEvents, 9500004, "issue.closed", "TR", "TR-3", closed, "TR-2", "done")
	row(liveEvents, 9500005, "issue.created", "TR", "TR-4", filed, "TR-1", "todo")
	row(historyEvents, 9500005, "issue.created", "TR", "TR-90", filed, "TR-99", "todo")
	exec(t, telemetrytest.Admin, `INSERT INTO events.issue_facts (event_id, type, project, issue_key, issued_at, payload, source_rank)
SELECT event_id, type, project, issue_key, issued_at, payload, 0 FROM events.dispatch_events_history WHERE event_id = 9500005`)

	migration, migrations := treeFactsMigrations(t)
	apply := func(t *testing.T) {
		for _, sql := range migrations {
			exec(t, telemetrytest.Schema, sql)
		}
	}
	apply(t)
	check := func(t *testing.T, login eventstoreaccess.Login, query, want string) {
		t.Helper()
		if got := store.Query(t, login, query); got != want {
			t.Errorf("%s: got %q, want %q", query, got, want)
		}
	}
	checkRoots := func(t *testing.T, issues, at, want string) {
		t.Helper()
		refreshTreeFacts(t, store)
		check(t, telemetrytest.DispatchReader, rootsQuery("issue_roots", issues, at), want)
	}

	t.Run("Refill", func(t *testing.T) {
		const old = "SELECT issue_key, parent FROM events.issue_facts FINAL WHERE project = 'TR' AND event_id IN (9500002, 9500004, 9500005) ORDER BY issue_key"
		check(t, telemetrytest.DispatchReader, old, "TR-2\t\nTR-3\t\nTR-4\t\nTR-90\t")
		for _, first := range []string{
			"INSERT INTO events.issue_facts (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at)",
			"-- (a)",
		} {
			for _, sql := range referenceSQL(t, first) {
				if strings.HasPrefix(sql, "INSERT INTO events.issue_facts ") || strings.Contains(sql, "\nINSERT INTO events.issue_facts ") {
					exec(t, telemetrytest.Schema, sql)
				}
			}
		}
		check(t, telemetrytest.DispatchReader, old, "TR-2\tTR-1\nTR-3\tTR-2\nTR-4\tTR-1")
	})
	t.Run("TwoLevels", func(t *testing.T) {
		checkRoots(t, "TR-%", filed, "TR\tTR-1\t\tTR-1\t0\nTR\tTR-2\tTR-1\tTR-1\t1\nTR\tTR-3\tTR-2\tTR-1\t2\nTR\tTR-4\tTR-1\tTR-1\t1")
		checkRoots(t, "TR-2", "2026-12-15 08:59:59.999", "")
	})
	row(liveEvents, 9500010, "issue.created", "XR", "XR-1", filed, "", "todo")
	row(liveEvents, 9500011, "issue.updated", "TR", "TR-2", moved, "XR-1", "in_progress")
	dispatchRow(t, store, liveEvents, 9500012, "issue.claimed", "TR", "TR-2", moved, `{"status":"in_progress","parent":"TR-99"}`)
	t.Run("ParentMove", func(t *testing.T) {
		checkRoots(t, "TR-3", before, "TR\tTR-3\tTR-2\tTR-1\t2")
		checkRoots(t, "TR-3", moved, "TR\tTR-3\tTR-2\tXR-1\t2")
	})
	t.Run("ParentRemoved", func(t *testing.T) {
		const claimed, removed, justBefore = "2026-12-16 09:00:00", "2026-12-18 09:00:00.500", "2026-12-18 09:00:00.499"
		dispatchRow(t, store, liveEvents, 9500060, "issue.created", "RM", "RM-1", filed, whole("", "todo"))
		dispatchRow(t, store, liveEvents, 9500061, "issue.created", "RM", "RM-2", filed, whole("RM-1", "todo"))
		dispatchRow(t, store, liveEvents, 9500062, "issue.created", "RM", "RM-3", filed, whole("RM-2", "todo"))
		dispatchRow(t, store, liveEvents, 9500063, "issue.claimed", "RM", "RM-2", claimed, `{"status":"in_progress"}`)
		dispatchRow(t, store, liveEvents, 9500064, "issue.updated", "RM", "RM-2", removed, `{"parent":null,"status":"in_progress","labels":[]}`)
		checkRoots(t, "RM-%", justBefore, "RM\tRM-1\t\tRM-1\t0\nRM\tRM-2\tRM-1\tRM-1\t1\nRM\tRM-3\tRM-2\tRM-1\t2")
		checkRoots(t, "RM-%", removed, "RM\tRM-1\t\tRM-1\t0\nRM\tRM-2\t\tRM-2\t0\nRM\tRM-3\tRM-2\tRM-2\t1")
	})
	exec(t, telemetrytest.Admin, "SYSTEM STOP MERGES events.issue_facts")
	t.Run("LiveWins", func(t *testing.T) {
		row(historyEvents, 9500020, "issue.updated", "TR", "TR-4", moved, "TR-2", "todo")
		row(liveEvents, 9500020, "issue.updated", "TR", "TR-4", moved, "TR-1", "todo")
		check(t, telemetrytest.DispatchReader, "SELECT parent FROM events.issue_facts WHERE project = 'TR' AND issue_key = 'TR-4' AND event_id = 9500020 ORDER BY parent", "TR-1\nTR-2")
		check(t, telemetrytest.DispatchReader, "SELECT parent FROM events.issue_facts FINAL WHERE project = 'TR' AND issue_key = 'TR-4' AND event_id = 9500020", "TR-1")
		checkRoots(t, "TR-4", moved, "TR\tTR-4\tTR-1\tTR-1\t1")
		checkRoots(t, "TR-90", moved, "")
	})
	exec(t, telemetrytest.Admin, "SYSTEM START MERGES events.issue_facts")
	t.Run("HistoryOnly", func(t *testing.T) {
		checkRoots(t, "TR-3", closed, "TR\tTR-3\tTR-2\tXR-1\t2")
		const live = `(SELECT project, issue_key, event_id, issued_at,
    type IN ('issue.created', 'issue.updated', 'issue.closed') AND JSONHas(payload, 'labels') AS whole,
    JSONExtractString(payload, 'parent') AS parent FROM events.dispatch_events FINAL)`
		for _, sql := range migration {
			if !strings.Contains(sql, "CREATE OR REPLACE VIEW events.issue_root_paths\n") {
				continue
			}
			control := strings.Replace(sql, "VIEW events.issue_root_paths\n", "VIEW control.issue_root_paths\n", 1)
			control = strings.Replace(control, "events.issue_facts FINAL", live, 1)
			exec(t, telemetrytest.Admin, "CREATE DATABASE control")
			exec(t, telemetrytest.Admin, control)
			query := func(key string) string {
				return fmt.Sprintf("SELECT issue_key, root FROM control.issue_root_paths(issues = '%s', at = '%s', scope = 'all')", key, closed)
			}
			check(t, telemetrytest.Admin, query("TR-2"), "TR-2\tXR-1")
			check(t, telemetrytest.Admin, query("TR-3"), "")
			return
		}
		t.Fatal("migration did not define events.issue_root_paths for the live-only control")
	})
	t.Run("FirstStart", func(t *testing.T) {
		row(liveEvents, 9500030, "issue.updated", "TR", "TR-2", closed, "XR-1", "in_progress")
		exec(t, telemetrytest.Admin, `INSERT INTO events.dispatch_events (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload)
VALUES (9500031, 'issue.updated', 'TR', 'TR-2', 'session', 'later-id', '2026-12-17 10:00:00.125', '{"labels":[],"status":"in_progress","parent":"XR-1"}')`)
		refreshTreeFacts(t, store)
		check(t, telemetrytest.DispatchReader, "SELECT project, issue_key, at, actor_kind, actor_id FROM events.first_starts WHERE project = 'TR'",
			"TR\tTR-2\t2026-12-17 10:00:00.125\tuser\tann@example.com")
	})
	exec(t, telemetrytest.Admin, "SYSTEM STOP MERGES events.issue_facts")
	t.Run("FirstStartFromHistory", func(t *testing.T) {
		start := func(table string, id int, key, at, actor string) {
			t.Helper()
			exec(t, telemetrytest.Admin, fmt.Sprintf(`INSERT INTO events.%s (event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at)
VALUES (%d, 'issue.updated', 'FS', '%s', '', 'session', '%s', '%s', '%s', '', 'FS', '', [], now64(3))`, table, id, key, actor, at, whole("", "in_progress")))
		}
		start(historyEvents, 9500070, "FS-1", "2026-12-16 08:00:00.250", "history-actor")
		start(liveEvents, 9500071, "FS-1", "2026-12-17 08:00:00.250", "live-actor")
		start(historyEvents, 9500072, "FS-2", "2026-12-16 07:00:00.250", "history-copy")
		start(liveEvents, 9500072, "FS-2", "2026-12-16 09:00:00.250", "live-copy")
		check(t, telemetrytest.DispatchReader, "SELECT actor_id FROM events.issue_facts WHERE project = 'FS' AND issue_key = 'FS-2' ORDER BY actor_id", "history-copy\nlive-copy")
		dispatchRow(t, store, liveEvents, 9500066, "issue.created", "FS", "FS-1", filed, whole("", "todo"))
		dispatchRow(t, store, liveEvents, 9500067, "issue.created", "FS", "FS-2", filed, whole("", "todo"))
		refreshTreeFacts(t, store)
		check(t, telemetrytest.DispatchReader, "SELECT issue_key, at, actor_kind, actor_id FROM events.first_starts WHERE project = 'FS' ORDER BY issue_key",
			"FS-1\t2026-12-16 08:00:00.250\tsession\thistory-actor\nFS-2\t2026-12-16 09:00:00.250\tsession\tlive-copy")
	})
	exec(t, telemetrytest.Admin, "SYSTEM START MERGES events.issue_facts")
	t.Run("Cycle", func(t *testing.T) {
		row(liveEvents, 9500040, "issue.created", "CY", "CY-1", filed, "CY-2", "todo")
		row(liveEvents, 9500041, "issue.created", "CY", "CY-2", filed, "CY-1", "todo")
		checkRoots(t, "CY-1", filed, "CY\tCY-1\tCY-2\tCY-2\t1")
	})
	t.Run("DepthCap", func(t *testing.T) {
		exec(t, telemetrytest.Admin, `INSERT INTO events.dispatch_events (event_id, type, project, issue_key, issued_at, payload)
SELECT 9500100 + number, 'issue.created', 'DP', concat('DP-', toString(number)),
    toDateTime64('2026-12-15 09:00:00', 3, 'UTC'),
    concat('{"labels":[],"parent":"', if(number = 33, '', concat('DP-', toString(number+1))), '"}')
FROM numbers(34)`)
		checkRoots(t, "DP-0", filed, "DP\tDP-0\tDP-1\tDP-32\t32")
	})
	t.Run("Public", func(t *testing.T) {
		dispatchRow(t, store, liveEvents, 9500051, "project.created", "TR", "", filed, `{"visibility":"public"}`)
		refreshTreeFacts(t, store)
		check(t, telemetrytest.Reader, rootsQuery("issue_roots_public", "TR-3", closed), "TR\tTR-3\tTR-2\tTR-2\t1")
		check(t, telemetrytest.Reader, rootsQuery("issue_roots_public", "TR-2", closed), "TR\tTR-2\t\tTR-2\t0")
		check(t, telemetrytest.Reader, rootsQuery("issue_roots_public", "XR-%", closed), "")
		check(t, telemetrytest.Reader, "SELECT issue_key FROM events.first_starts_public WHERE project = 'TR'", "TR-2")
	})
	row(liveEvents, 9500042, "issue.created", "CY", "CY-3", filed, "", "todo")
	t.Run("Reapply", func(t *testing.T) {
		apply(t)
		checkRoots(t, "CY-3", filed, "CY\tCY-3\t\tCY-3\t0")
	})
}
