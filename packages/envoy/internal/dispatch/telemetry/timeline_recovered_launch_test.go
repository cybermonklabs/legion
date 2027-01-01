package telemetry_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry/telemetrytest"
)

const recoveredLine = "Posted by tools/vm/farm-runner.py: the launcher started this stage and its own post of this comment failed."

// A launch whose Stage started comment the farm runner posted late, after its own post failed,
// starts its visit at the launch its `Launched at:` line states (migration
// 20261227063300_stage_visits_phase_session_end). TL-41 is VLX-4845's architect visits: posted at
// 20:00 for a 10:00 launch, so its worker's 11:30 hand-off joins and ends it rather than making a
// visit of its own while the launch's visit stays open. TL-42's launch ends at its Stage ended
// comment, posted before the recovery post. The post time still wins for a comment that is no
// recovery post (TL-43, whose `Launched at:` line no recovery line backs), for a recovery post whose
// line is no RFC 3339 UTC time (TL-44, two forms), and where the stated time is after the post
// (TL-45). TL-46 holds the launcher's own post and a recovery post of one launch and session: one
// visit, from the earlier start. TL-47's two launches were posted in the reverse of their launch
// order, and number by launch. TL-48's implementer visits, one with a missing start, are decided
// by their own records whatever its recovered architect launch gives. Controls: the view that reads
// no recovery post, and one that keeps every Stage started comment of a launch.
func TestARecoveredLaunchStartsAtItsLaunch(t *testing.T) {
	store := migratedStoreWith(t, telemetrytest.EnvOptions())
	holdTimelineRefreshes(t, store)
	f := newTimelineFixture(t)
	d := func(hm string) string { return "2026-12-20T" + hm + ":00Z" }
	started := func(stage, launch, session, launched string, recovered bool) string {
		body := "Stage started: " + stage + " " + launch + "\nSession: " + session + "\nModel: model-a"
		if launched != "" {
			body += "\nLaunched at: " + launched
		}
		if recovered {
			body += "\n" + recoveredLine
		}
		return body
	}
	for _, key := range []string{"TL-41", "TL-42", "TL-43", "TL-44", "TL-45", "TL-46", "TL-47", "TL-48"} {
		f.issue(key, "issue.created", d("07:00"), d("07:00"), "todo", []string{"type:spec-change"}, []string{}, "ann@example.com")
	}
	f.handoff("TL-41", d("11:30"), "ses_a41", "architect")
	f.comment("TL-41", d("20:00"), farm, started("architect", "tl-41-architect-admit", "ses_a41", "2026-12-20T10:00:00Z", true))

	f.comment("TL-42", d("11:00"), farm, "Stage ended: tl-42-architect, exit 0")
	f.comment("TL-42", d("20:00"), farm, started("architect", "tl-42-architect", "ses_a42", "2026-12-20T10:00:00Z", true))

	f.comment("TL-43", d("10:00"), farm, started("architect", "tl-43-architect", "ses_a43", "2026-12-20T08:00:00Z", false))
	f.comment("TL-43", d("11:00"), farm, "Stage ended: tl-43-architect, exit 0")

	f.comment("TL-44", d("10:00"), farm, started("architect", "tl-44-architect", "ses_a44", "2026-12-20 08:00:00", true))
	f.comment("TL-44", d("11:00"), farm, "Stage ended: tl-44-architect, exit 0")
	f.comment("TL-44", d("12:00"), farm, started("planner", "tl-44-planner", "ses_p44", "2026-12-20T08:00:00Z, retried", true))
	f.comment("TL-44", d("13:00"), farm, "Stage ended: tl-44-planner, exit 0")

	f.comment("TL-45", d("10:00"), farm, started("architect", "tl-45-architect", "ses_a45", "2026-12-20T12:00:00Z", true))
	f.comment("TL-45", d("11:00"), farm, "Stage ended: tl-45-architect, exit 0")

	f.comment("TL-46", d("10:01"), farm, started("architect", "tl-46-architect", "ses_a46", "", false))
	f.handoff("TL-46", d("11:30"), "ses_a46", "architect")
	f.comment("TL-46", d("20:00"), farm, started("architect", "tl-46-architect", "ses_a46", "2026-12-20T10:00:00Z", true))

	f.comment("TL-47", d("10:30"), farm, "Stage ended: tl-47-architect, exit 0")
	f.comment("TL-47", d("11:30"), farm, "Stage ended: tl-47-architect-r1, exit 0")
	f.comment("TL-47", d("20:00"), farm, started("architect", "tl-47-architect-r1", "ses_a47b", "2026-12-20T11:00:00Z", true))
	f.comment("TL-47", d("20:01"), farm, started("architect", "tl-47-architect", "ses_a47", "2026-12-20T10:00:00Z", true))

	f.handoff("TL-48", d("09:00"), "ses_a48", "architect")
	f.comment("TL-48", d("09:30"), session("ses_i48"), "Working notes.")
	f.handoff("TL-48", d("10:00"), "ses_i48", "implement")
	f.handoff("TL-48", d("11:00"), "ses_i48", "implement")
	f.comment("TL-48", d("20:00"), farm, started("architect", "tl-48-architect", "ses_a48", "2026-12-20T08:00:00Z", true))
	f.send(store)

	const query = "SELECT stage, visit, formatDateTime(started_at, '%H:%i'), start_record, formatDateTime(ended_at, '%H:%i'), end_record, session " +
		"FROM events.stage_visits WHERE project = 'TL' AND issue_key = '%s' ORDER BY stage, visit"
	want := map[string]string{
		"TL-41": "architect\t1\t10:00\tstage_started\t11:30\thandoff\tses_a41",
		"TL-42": "architect\t1\t10:00\tstage_started\t11:00\tstage_ended\tses_a42",
		"TL-43": "architect\t1\t10:00\tstage_started\t11:00\tstage_ended\tses_a43",
		"TL-44": "architect\t1\t10:00\tstage_started\t11:00\tstage_ended\tses_a44\nplanner\t1\t12:00\tstage_started\t13:00\tstage_ended\tses_p44",
		"TL-45": "architect\t1\t10:00\tstage_started\t11:00\tstage_ended\tses_a45",
		"TL-46": "architect\t1\t10:00\tstage_started\t11:30\thandoff\tses_a46",
		"TL-47": "architect\t1\t10:00\tstage_started\t10:30\tstage_ended\tses_a47\narchitect\t2\t11:00\tstage_started\t11:30\tstage_ended\tses_a47b",
		"TL-48": strings.Join([]string{
			"architect\t1\t08:00\tstage_started\t09:00\thandoff\tses_a48",
			"implementer\t1\t09:30\tfirst_record\t10:00\thandoff\tses_i48",
			"implementer\t2\t\\N\tmissing\t11:00\thandoff\tses_i48",
		}, "\n"),
	}
	for _, key := range []string{"TL-41", "TL-42", "TL-43", "TL-44", "TL-45", "TL-46", "TL-47", "TL-48"} {
		if got := timelineRows(t, store, on(query, key)); got != want[key] {
			t.Errorf("events.stage_visits of %s:\n got %s\nwant %s", key, got, want[key])
		}
	}

	for _, control := range []struct {
		what         string
		issues       []string
		replacements []string
	}{
		{"reads no recovery post", []string{"TL-41", "TL-42", "TL-47"},
			[]string{"AND position(body, '\\nPosted by tools/vm/farm-runner.py:", "AND 0 AND position(body, '\\nPosted by tools/vm/farm-runner.py:"}},
		{"keeps every Stage started comment of a launch", []string{"TL-46"},
			[]string{"c.kind = 'start' AND (c.session = '' OR k = 1)", "c.kind = 'start'"}},
	} {
		restore := changedView(t, store, "stage_visit_lists", control.replacements...)
		for _, key := range control.issues {
			if got := timelineRows(t, store, on(query, key)); got == want[key] {
				t.Errorf("control: events.stage_visits that %s still gives %s %q", control.what, key, got)
			}
		}
		restore()
	}
}

func TestADuplicateLaunchPostCannotBeAnotherSessionsNextStart(t *testing.T) {
	store := migratedStoreWith(t, telemetrytest.EnvOptions())
	holdTimelineRefreshes(t, store)
	f := newTimelineFixture(t)
	d := func(hm string) string { return "2026-12-20T" + hm + ":00Z" }
	f.issue("TL-49", "issue.created", d("07:00"), d("07:00"), "todo", []string{"type:spec-change"}, []string{}, "")
	f.comment("TL-49", d("08:30"), farm, "Stage ended: tl-49-architect, exit 0")
	f.comment("TL-49", d("09:00"), farm, "Stage started: architect tl-49-architect\nSession: ses_b49\nModel: model-a")
	f.comment("TL-49", d("09:30"), farm, "Stage ended: tl-49-architect, exit 0")
	f.comment("TL-49", d("11:00"), farm, "Stage started: architect tl-49-architect\nSession: ses_a49\nModel: model-a")
	laterEnd := f.comment("TL-49", d("12:00"), farm, "Stage ended: tl-49-architect, exit unknown")
	f.comment("TL-49", d("12:30"), farm, "Stage started: planner tl-49-planner\nSession: ses_p49\nModel: model-a")
	f.comment("TL-49", d("13:00"), farm, "Stage ended: tl-49-planner, exit 0")
	f.comment("TL-49", d("13:10"), farm, "Return 1: B6\n\nRecord: dispatch://TL-49/comment/"+laterEnd)
	f.comment("TL-49", d("20:00"), farm, "Stage started: architect tl-49-architect\nSession: ses_a49\nModel: model-a\nLaunched at: 2026-12-20T08:00:00Z\n"+recoveredLine)
	f.send(store)

	const query = "SELECT stage, visit, formatDateTime(started_at, '%H:%i'), formatDateTime(ended_at, '%H:%i'), session, return_row, return_number " +
		"FROM events.stage_visits WHERE project = 'TL' AND issue_key = 'TL-49' ORDER BY stage, visit"
	want := strings.Join([]string{
		"architect\t1\t08:00\t08:30\tses_a49\t\t\\N",
		"architect\t2\t09:00\t09:30\tses_b49\tB6\t1",
		"planner\t1\t12:30\t13:00\tses_p49\t\t\\N",
	}, "\n")
	if got := timelineRows(t, store, query); got != want {
		t.Errorf("a duplicate post changed another visit's records:\n got %s\nwant %s", got, want)
	}
}
