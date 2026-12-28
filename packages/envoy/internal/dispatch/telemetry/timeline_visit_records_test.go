package telemetry_test

import (
	"cmp"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// recordsQuery reads one issue's visits with the columns the records that start and end a visit
// give it, in start order.
const recordsQuery = "SELECT stage, visit, formatDateTime(started_at, '%H:%i'), start_record, formatDateTime(ended_at, '%H:%i'), end_record, minutes, " +
	"slug, attempt, model, exit_code, return_row, return_number, session FROM events.stage_visits WHERE project = 'TL' AND issue_key = '%s' ORDER BY started_at, vid"

// A Legion step run and a farm launch (a `Stage started` comment) of the same stage and session
// whose times overlap are one visit, as agent-infra's issue-stages-fill.py makes them (merge_steps,
// issue-stages-fill.py:446-465; its fixture VLX-9011): the step run's start, the later of the two
// ends, and the launch's name, model and exit code, the step run's attempt where the launch's name
// has no -r<n>, and the step run's return. TL-31 is VLX-9011's records: three visits, not four.
// TL-32's launches each stay a visit of their own: one of another session that overlaps the step
// run, and one of the step run's session after the step run ended. Control: the rule before this
// change, which makes the step run and its launch two visits.
func TestAStepRunAndItsOverlappingLaunchAreOneVisit(t *testing.T) {
	store := migratedStoreWith(t, telemetrytest.EnvOptions())
	holdTimelineRefreshes(t, store)
	f := newTimelineFixture(t)
	d := func(hm string) string { return "2026-12-20T" + hm + ":00Z" }
	for _, key := range []string{"TL-31", "TL-32"} {
		f.issue(key, "issue.created", d("07:00"), d("07:00"), "todo", []string{"type:proof"}, []string{}, "")
	}
	f.record("TL-31", d("09:00"), map[string]any{"id": "st-31-1", "kind": "step", "role": "planner", "session": "s-plan", "model": "m-plan",
		"attempt": 1, "started_at": d("08:00"), "ended_at": d("09:00"), "result": "passed"})
	f.record("TL-31", d("10:00"), map[string]any{"id": "st-31-2", "kind": "step", "role": "implementer", "session": "s-impl", "model": "m-impl",
		"attempt": 2, "started_at": d("09:10"), "ended_at": d("10:00"), "result": "failed", "returned_to": 1})
	f.comment("TL-31", d("09:11"), farm, "Stage started: implementer tl-31-implementer-planv1\n\nSession: s-impl\nModel: m-impl-line")
	f.comment("TL-31", d("10:05"), farm, "Stage ended: tl-31-implementer-planv1, exit 0")
	f.record("TL-31", d("10:10"), map[string]any{"id": "st-31-3", "kind": "step", "role": "tester", "session": "s-test", "model": "m-test",
		"attempt": 1, "started_at": d("10:10")})
	f.record("TL-32", d("10:00"), map[string]any{"id": "st-32-1", "kind": "step", "role": "implementer", "session": "s-a", "model": "m-a",
		"attempt": 1, "started_at": d("09:10"), "ended_at": d("10:00"), "result": "passed"})
	f.comment("TL-32", d("09:20"), farm, "Stage started: implementer tl-32-implementer\n\nSession: s-b\nModel: m-b")
	f.comment("TL-32", d("09:50"), farm, "Stage ended: tl-32-implementer, exit 0")
	f.comment("TL-32", d("10:30"), farm, "Stage started: implementer tl-32-implementer-r2\n\nSession: s-a\nModel: m-a")
	f.comment("TL-32", d("10:40"), farm, "Stage ended: tl-32-implementer-r2, exit 1")
	f.send(store)

	if os.Getenv("LINE414_ALONE") != "" {
		kinds := []string{"", "EXPLAIN PIPELINE ", "EXPLAIN PLAN "}
		if n, _ := strconv.Atoi(os.Getenv("TEST_RUN_NUMBER")); n%2 == 0 {
			kinds = []string{"EXPLAIN PIPELINE ", "", "EXPLAIN PLAN "}
		}
		for i := range 10 {
			for _, kind := range kinds {
				if kind == "EXPLAIN PLAN " && i > 2 {
					continue
				}
				began := time.Now()
				_, err := store.Client(telemetrytest.DispatchReader).Query(t.Context(), kind+on(recordsQuery, "TL-31")+" FORMAT TabSeparated")
				fmt.Printf("ALONE\t%d\t%s\t%d\t%.120v\n", i+1, strings.ReplaceAll(cmp.Or(strings.TrimSpace(kind), "SELECT"), " ", "_"), time.Since(began).Milliseconds(), err)
			}
		}
		return
	}

	visits := func() string {
		t.Helper()
		return timelineRows(t, store, on(recordsQuery, "TL-31")) + "\n--\n" + timelineRows(t, store, on(recordsQuery, "TL-32"))
	}
	want := strings.Join([]string{
		"planner\t1\t08:00\tstep\t09:00\tstep\t60\t\t1\tm-plan\t\\N\t\t\\N\ts-plan",
		"implementer\t1\t09:10\tstep\t10:05\tstage_ended\t55\ttl-31-implementer-planv1\t2\tm-impl-line\t0\tstep\t\\N\ts-impl",
		"tester\t1\t10:10\tstep\t\\N\t\t\\N\t\t1\tm-test\t\\N\t\t\\N\ts-test",
		"--",
		"implementer\t1\t09:10\tstep\t10:00\tstep\t50\t\t1\tm-a\t\\N\t\t\\N\ts-a",
		"implementer\t2\t09:20\tstage_started\t09:50\tstage_ended\t30\ttl-32-implementer\t\\N\tm-b\t0\t\t\\N\ts-b",
		"implementer\t3\t10:30\tstage_started\t10:40\tstage_ended\t10\ttl-32-implementer-r2\t2\tm-a\t1\t\t\\N\ts-a",
	}, "\n")
	if got := visits(); got != want {
		t.Errorf("events.stage_visits of TL-31 and TL-32:\n got %s\nwant %s", got, want)
	}
	restore := changedView(t, store, "stage_visits", "[arrayFirst(l -> l.stage = x.stage AND", "[arrayFirst(l -> 0 AND l.stage = x.stage AND")
	if got := visits(); got == want {
		t.Errorf("control: events.stage_visits that keeps a step run and its launch apart still gives %s", got)
	} else if count := strings.Count(strings.TrimSpace(strings.SplitN(got, "--", 2)[0]), "\n") + 1; count != 4 {
		t.Errorf("control: events.stage_visits that keeps a step run and its launch apart gives TL-31 %d visits, want 4:\n%s", count, got)
	}
	restore()
}

// A `Stage ended: <launch>, exit ` comment with no exit code ends its launch's visit, as the fill's
// ENDED pattern reads it (`exit ?(\S*)`, issue-stages-fill.py:58 and 513-518; its fixture VLX-9012):
// the launch's first Stage ended ends it, and a later one (`exit unknown`, which the launcher writes
// when it reads no code) is a record of the same visit, which a return's Record line can name (the
// fill's later_ends). TL-33 is VLX-9012's records with a planner launch between the two ends: the
// architect's visit ends at 06:50 after 20 minutes with no exit code, and the return that names
// the 21:11 comment marks it, not the planner's visit, the newest visit ended before the return.
// Controls: the end pattern before this change, which needs a code (the visit runs to 21:11), and
// a launch whose records hold no later Stage ended (the return marks the planner's visit).
func TestAStageEndedWithNoExitCodeEndsItsVisit(t *testing.T) {
	store := migratedStoreWith(t, telemetrytest.EnvOptions())
	holdTimelineRefreshes(t, store)
	f := newTimelineFixture(t)
	d := func(hm string) string { return "2026-12-20T" + hm + ":00Z" }
	f.issue("TL-33", "issue.created", d("06:00"), d("06:00"), "todo", []string{"type:spec-change"}, []string{}, "ann@example.com")
	f.comment("TL-33", d("06:30"), farm, "Stage started: architect tl-33-architect-admit\n\nSession: s-33\nModel: astra")
	f.comment("TL-33", d("06:50"), farm, "Stage ended: tl-33-architect-admit, exit ")
	f.comment("TL-33", d("07:00"), farm, "Stage started: planner tl-33-planner\n\nSession: s-33p\nModel: astra")
	f.comment("TL-33", d("08:00"), farm, "Stage ended: tl-33-planner, exit 0")
	unknown := f.comment("TL-33", d("21:11"), farm, "Stage ended: tl-33-architect-admit, exit unknown")
	f.comment("TL-33", d("21:17"), farm, "Return 1: B6\n\nRecord: dispatch://TL-33/comment/"+unknown+
		"\nRow B6 of .legion/spec-change/transitions.tsv: Stage ended: tl-33-architect-admit, exit unknown, with no hand-off of the architect.")
	f.send(store)

	want := strings.Join([]string{
		"architect\t1\t06:30\tstage_started\t06:50\tstage_ended\t20\ttl-33-architect-admit\t\\N\tastra\t\\N\tB6\t1\ts-33",
		"planner\t1\t07:00\tstage_started\t08:00\tstage_ended\t60\ttl-33-planner\t\\N\tastra\t0\t\t\\N\ts-33p",
	}, "\n")
	if got := timelineRows(t, store, on(recordsQuery, "TL-33")); got != want {
		t.Errorf("events.stage_visits of TL-33:\n got %s\nwant %s", got, want)
	}
	for _, control := range []struct {
		what         string
		gives        string
		replacements []string
	}{
		{"needs an exit code", "architect\t1\t06:30\tstage_started\t21:11\tstage_ended\t881\t",
			[]string{`'^Stage ended: (\\S+), exit ?\\S*$'`, `'^Stage ended: (.+), exit \\S+$'`, `', exit ?(\\S*)$'`, `', exit (\\S+)$'`}},
		{"keeps no later Stage ended of a launch", "\tB6\t1\ts-33p",
			[]string{"AND x.at >= e.at AND (n.id = '' OR x.at < n.at)", "AND 0"}},
	} {
		changedView(t, store, "stage_visits", control.replacements...)
		if got := timelineRows(t, store, on(recordsQuery, "TL-33")); got == want || !strings.Contains(got, control.gives) {
			t.Errorf("control: events.stage_visits that %s gives TL-33's visits as\n%s\nwant a change holding %q", control.what, got, control.gives)
		}
	}
}
