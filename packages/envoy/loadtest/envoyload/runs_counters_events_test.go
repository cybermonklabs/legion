package envoyload

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"
)

// sideBEventRuns are side B's event runs, each with the side A run whose schedule it repeats.
var sideBEventRuns = []struct{ sideA, sideB string }{
	{"runs/h-v-events.yaml", "runs/h-v-events-counters.yaml"},
	{"runs/h-v-events-count-at-send.yaml", "runs/controls/events-count-at-send.yaml"},
}

// scheduleDifferences names each field of the run file in which b differs from a, but checks,
// observers, must_pass and expect_fail, which each side sets for its own check: the profile and
// durations of each phase, the seed, programs, builds, events and faults among them.
func scheduleDifferences(a, b *RunFile) []string {
	ca, cb := *a, *b
	for _, rf := range []*RunFile{&ca, &cb} {
		rf.Checks, rf.Observers, rf.MustPass, rf.ExpectFail = nil, nil, false, nil
	}
	return runFileDifferences(ca, cb, "side A's run", "side B's")
}

// runFileDifferences names each field of the run file in which b differs from a, each with its
// value in a, called aName, and in b, called bName.
func runFileDifferences(a, b RunFile, aName, bName string) []string {
	var diffs []string
	va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
	for i := range va.NumField() {
		if x, y := va.Field(i).Interface(), vb.Field(i).Interface(); !reflect.DeepEqual(x, y) {
			diffs = append(diffs, fmt.Sprintf("%s: %+v in %s, %+v in %s", va.Type().Field(i).Name, x, aName, y, bName))
		}
	}
	return diffs
}

// Side B's own runs of side A's event schedule, read with side A's run-file parser, repeat that
// schedule: the profile, durations, seed, programs, builds, events and faults are the same, and
// only checks, observers, must_pass and expect_fail differ. A planted difference in any part of
// the schedule is named.
func TestSideBsEventRunsRepeatSideAsSchedule(t *testing.T) {
	t.Parallel()
	for _, pair := range sideBEventRuns {
		a, b := readCommittedRun(t, pair.sideA), readCommittedRun(t, pair.sideB)
		for _, d := range scheduleDifferences(a, b) {
			t.Errorf("%s and %s differ in their schedule: %s", pair.sideA, pair.sideB, d)
		}
	}
	t.Run("a planted difference of the schedule is named", func(t *testing.T) {
		t.Parallel()
		base := readCommittedRun(t, sideBEventRuns[0].sideA)
		changes := map[string]func(rf *RunFile){
			"the seed":            func(rf *RunFile) { rf.Seed++ },
			"a phase's duration":  func(rf *RunFile) { rf.Phases[0].Duration = "29m" },
			"a phase's profile":   func(rf *RunFile) { rf.Phases[0].Profile = "r1-2026-12-14" },
			"an event's time":     func(rf *RunFile) { rf.Phases[0].Events[0].At = "6m" },
			"an event's argument": func(rf *RunFile) { rf.Phases[0].Events[1].Params = map[string]any{"share": 0.2} },
			"a build's tags":      func(rf *RunFile) { rf.Builds[0].Tags = []string{faultBuildTag} },
			"a program's address": func(rf *RunFile) { rf.Programs[0].Generations[0].Address = "127.0.0.1:18099" },
			"a planted fault": func(rf *RunFile) {
				rf.Phases[0].Fault = &PhaseFault{Fault: "count_at_send", Params: map[string]any{"absent_share": 0.1}}
			},
		}
		for _, name := range slices.Sorted(maps.Keys(changes)) {
			changed := readCommittedRun(t, sideBEventRuns[0].sideA)
			changes[name](changed)
			if diffs := scheduleDifferences(base, changed); len(diffs) == 0 {
				t.Errorf("a run with another %s repeats side A's schedule", name)
			}
		}
		own := readCommittedRun(t, sideBEventRuns[0].sideA)
		own.Checks, own.Observers, own.MustPass, own.ExpectFail = []string{"h-v-events"}, []string{"core", "counters"}, true, []string{"events.receipts"}
		if diffs := scheduleDifferences(base, own); len(diffs) > 0 {
			t.Errorf("a run that changes only its checks, observers, must_pass and expect_fail differs: %v", diffs)
		}
	})
}
