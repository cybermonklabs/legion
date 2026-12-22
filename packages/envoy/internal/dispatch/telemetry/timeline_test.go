package telemetry_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// TL-1, a farm-run issue, against a hand count of its fixture: its life, its nine stage visits
// (two of one resumed stage, two reviewers at once, a return named by its record), its pull
// request's waits, its waits on a person across a change of assignee, and its open time cut into
// 23 segments that add to its 390 minutes. Each number's control is the view made again with one
// rule broken or one event type dropped, which gives a different answer.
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

	// A farm launch's attempt is the n of its -r<n>; a launch with no -r and a hand-off's visit give none.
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
		what         string
		replacements []string
	}{
		{"drops handoff.recorded", []string{"type IN ('comment.created', 'comment.deleted', 'handoff.recorded')", "type IN ('comment.created', 'comment.deleted')"}},
		{"joins a hand-off to its stage's newest visit whatever its session", []string{"\n                        AND (x.session = '' OR h.session = '' OR x.session = h.session), record_list)", ", record_list)"}},
		{"ignores a return's Record line", []string{"(x.record_comment != '' AND has(y.comment_ids, x.record_comment))\n            OR (x.record_handoff != '' AND has(y.handoff_ids, x.record_handoff))", "0"}},
	} {
		restore := changedView(t, store, "stage_visits", control.replacements...)
		if got := timelineRows(t, store, on(visitsQuery, "TL-1")); got == wantVisits {
			t.Errorf("control: events.stage_visits that %s still gives TL-1's visits", control.what)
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
	// The queue moves carry the opening's 12:30 as updated_at: a rule that dates them by it, made
	// again in events.pull_request_facts and filled again by the agent's statement, gives TL-1
	// another queued_at and queue wait.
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

	// Every event of the issue, once each, from the outbox and GitHub's lane: the fixture's 31
	// Dispatch events of TL-1 and the 7 deliveries of its pull request 7, but none of pull request 8,
	// which a newer credit moved to TL-2. The control reads the oldest credit.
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

// TL-2, a Legion-run issue, against a hand count: its phases are its visits, each from the moment
// it holds a slot, each split by the role's claim states into working, idle and starting minutes;
// the move back from reviewing marks a return; the wait on a person names the project's default
// assignee; and its timeline is 24 segments that add to its 270 minutes. The controls drop the
// claims and the slot.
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
		restore := changedView(t, store, "stage_visits", control.replacements...)
		if got := timelineRows(t, store, on(visitsQuery, "TL-2")); got == wantVisits {
			t.Errorf("control: events.stage_visits that %s still gives TL-2's visits", control.what)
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

// TL-3, TL-4 and TL-5 against a hand count: step records make the visits (the newest write of a
// record counts, a merge run is the merger's, a retro run is none, a failed run with a return sends
// its visit back), a worker resumed by a hand-off starts at its first prompt that was not refused,
// a tester's claim state after the issue is done gives the tester's visits no working time, a
// reopened issue's time while done is `done`; an issue with no visit is one `no stage` segment; an
// open visit is open with no length. Controls: the oldest write of a record, a refused prompt kept,
// a claim state taken though it overlaps no visit.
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
		what         string
		replacements []string
	}{
		{"takes a record's oldest write", []string{"argMax(payload, event_id) AS record", "argMin(payload, event_id) AS record"}},
		{"keeps a refused prompt", []string{"lane_kind = 'prompt' AND refused_sends < sends", "lane_kind = 'prompt'"}},
		{"takes a claim state though it overlaps no visit", []string{"if(v.started_at IS NULL OR NOT arrayExists(c -> c.role = v.stage\n" +
			"        AND c.started_at < ifNull(v.ended_at, as_of) AND ifNull(c.ended_at, as_of) > assumeNotNull(v.started_at), claims)",
			"if(v.started_at IS NULL OR NOT arrayExists(c -> c.role = v.stage, claims)"}},
	} {
		restore := changedView(t, store, "stage_visits", control.replacements...)
		if got := timelineRows(t, store, on(visitsQuery, "TL-3")); got == wantVisits {
			t.Errorf("control: events.stage_visits that %s still gives TL-3's visits", control.what)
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

// The window views over 2026-12-10 to 2026-12-13, read from the stored rows after a refresh,
// against a hand count of the fixture: each issue type's finished issues by day and week (TL-3, done
// twice, counts once on its last move), where the time went (TL-5's open visit counted to the
// window's end) with shares that add to 1 for each type, and each type's summary row, in which
// TL-6's open visit of a done issue is no stuck work. Then TL-7, filed and done in one instant, so
// with no segment, counts as finished with 0 hours. The controls: an issue counted at its first move
// to done, a share over every type, an open visit of a done issue counted as stuck, and a finished
// issue that needs a segment, which leaves TL-7 out.
func TestTheTimelinesFiguresByIssueType(t *testing.T) {
	store := fixtureStore(t)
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
	if got := timelineRows(t, store, finishedQuery); got != wantFinished {
		t.Errorf("events.issues_finished:\n got %s\nwant %s", got, wantFinished)
	}
	// The control makes issue_lives take the first move to done, then stores every issue again.
	restore := changedView(t, store, "issue_lives", "if(status_to[-1] = 'done', toNullable(status_at[-1]), NULL) AS done_at",
		"if(has(status_to, 'done'), toNullable(status_at[indexOf(status_to, 'done')]), NULL) AS done_at")
	restoreAll(t, store)
	if got := timelineRows(t, store, finishedQuery); got == wantFinished {
		t.Errorf("control: events.issues_finished over a first move to done still gives %s", got)
	}
	restore()
	restoreAll(t, store)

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
	restore = changedView(t, store, "issue_type_summaries", "AND v.open AND v.started_at IS NOT NULL AND NOT v.issue_done", "AND v.open AND v.started_at IS NOT NULL")
	if got := timelineRows(t, store, summaryQuery); got == wantSummary {
		t.Errorf("control: events.issue_type_summaries that counts an open visit of a done issue as stuck still gives %s", got)
	}
	restore()

	// TL-7, filed and done at 12:00 on 2026-12-12.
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

// legion_reader reads each timeline view only through its public view, which keeps a project
// marked public and keeps out one that is not, and keeps out every pull request until Dispatch's
// first snapshot and a pull request a private project's repository holds after it. In order:
// before TL is marked public it reads nothing of TL; once a stream event marks TL public, it reads
// TL-1's segments, live and stored, but none of its pull requests, deliveries or pull-request refs,
// as no snapshot says which repositories are private; once a snapshot names acme/widgets as public
// TL's alone, it reads them (the control, which shows the guard can let them through); and once a
// newer snapshot names acme/widgets as private PV's too, it reads them no more. legion_reader is
// refused the views themselves.
func TestLegionReaderReadsTheTimelineOfAPublicProjectAlone(t *testing.T) {
	store := fixtureStore(t)
	const segments = "SELECT (SELECT count() FROM events.issue_intervals_public WHERE project = 'TL' AND issue_key = 'TL-1'), " +
		"(SELECT count() FROM events.issue_timeline_public WHERE project = 'TL' AND issue_key = 'TL-1')"
	const pulls = "SELECT (SELECT count() FROM events.issue_pull_requests_public WHERE project = 'TL' AND issue_key = 'TL-1'), " +
		"(SELECT count() FROM events.issue_events_public WHERE project = 'TL' AND issue_key = 'TL-1' AND source = 'github'), " +
		"(SELECT countIf(ref LIKE 'pr/%') FROM events.issue_intervals_public WHERE project = 'TL' AND issue_key = 'TL-1'), " +
		"(SELECT countIf(ref LIKE 'pr/%') FROM events.issue_timeline_public WHERE project = 'TL' AND issue_key = 'TL-1')"
	if got := store.Query(t, telemetrytest.Reader, segments); got != "0\t0" {
		t.Errorf("legion_reader reads %q live and stored segments of TL-1 before TL is marked public, want none", got)
	}
	for _, view := range []string{"issue_intervals", "issue_timeline"} {
		if _, err := store.Client(telemetrytest.Reader).Query(t.Context(), "SELECT count() FROM events."+view); !telemetry.IsCode(err, accessDenied) {
			t.Errorf("legion_reader reading events.%s = %v, want ACCESS_DENIED", view, err)
		}
	}

	f := newTimelineFixture(t)
	f.event = 90000
	f.dispatch("", "project.access_changed", "2026-12-13T00:00:00Z", person, map[string]any{"visibility": "public"})
	f.send(store)
	if got := store.Query(t, telemetrytest.Reader, segments); got != "23\t23" {
		t.Errorf("legion_reader reads %q live and stored segments of TL-1 once a stream event marks TL public, want its 23 of each", got)
	}
	if got := store.Query(t, telemetrytest.Reader, pulls); got != "0\t0\t0\t0" {
		t.Errorf("legion_reader reads TL-1's pull requests, GitHub deliveries and live and stored pull-request refs %q before any snapshot, want none", got)
	}

	snapshot := func(projects ...telemetry.Visibility) {
		t.Helper()
		if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), projects); err != nil {
			t.Fatal(err)
		}
	}
	snapshot(telemetry.Visibility{Project: "TL", EventID: 90001, Visibility: model.ProjectPublic, Repositories: []string{"acme/widgets"}})
	if got := store.Query(t, telemetrytest.Reader, pulls); got != "1\t7\t2\t2" {
		t.Errorf("control: legion_reader reads TL-1's pull requests, GitHub deliveries and live and stored pull-request refs %q once a snapshot names its repository public, want 1, 7, 2 and 2", got)
	}
	snapshot(telemetry.Visibility{Project: "TL", EventID: 90002, Visibility: model.ProjectPublic, Repositories: []string{"acme/widgets"}},
		telemetry.Visibility{Project: "PV", EventID: 90002, Visibility: "private", Repositories: []string{"acme/widgets"}})
	if got := store.Query(t, telemetrytest.Reader, pulls); got != "0\t0\t0\t0" {
		t.Errorf("legion_reader reads TL-1's pull requests, GitHub deliveries and live and stored pull-request refs %q once a private project names the repository, want none", got)
	}
	if got := store.Query(t, telemetrytest.Reader, segments); got != "23\t23" {
		t.Errorf("legion_reader reads %q live and stored segments of TL-1 once a private project names its repository, want its 23 of each, the pull-request waits without a ref", got)
	}
	window := "issues = 'TL-%', since = '2026-12-10 00:00:00', until = '2026-12-13 00:00:00'"
	if got := store.Query(t, telemetrytest.Reader, "SELECT count() FROM events.issue_type_summaries_public("+window+")"); got != "4" {
		t.Errorf("legion_reader reads %s type rows of TL, want 4", got)
	}
}
