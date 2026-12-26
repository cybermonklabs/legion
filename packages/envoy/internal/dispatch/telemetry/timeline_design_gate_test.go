package telemetry_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

func gate(step string, old, new any) map[string]any {
	c := change("designGate", old, new)
	if step != "" {
		c["step"] = step
	}
	return c
}

func TestADesignGateChangeOfNoStepEndsEveryStepsGateSpan(t *testing.T) {
	store := migratedStore(t)
	f := newTimelineFixture(t)
	d := func(hm string) string { return "2026-12-15T" + hm + ":00Z" }
	proof := []string{"type:proof"}
	f.issue("TL-21", "issue.created", d("09:00"), d("09:00"), "todo", proof, []string{}, "")
	f.state("TL-21", d("09:10"), gate("spec", nil, "closed"))
	f.state("TL-21", d("09:40"), gate("", "closed", "open"))
	f.issue("TL-21", "issue.closed", d("09:50"), d("09:00"), "done", proof, []string{}, "")
	f.issue("TL-22", "issue.created", d("10:00"), d("10:00"), "todo", proof, []string{}, "")
	f.state("TL-22", d("10:10"), gate("", nil, "closed"))
	f.state("TL-22", d("10:40"), gate("", "closed", "open"))
	f.issue("TL-23", "issue.created", d("11:00"), d("11:00"), "todo", proof, []string{}, "")
	f.state("TL-23", d("11:10"), gate("spec", nil, "closed"))
	f.state("TL-23", d("11:50"), change("phase", nil, "done"))
	f.issue("TL-23", "issue.closed", d("11:50"), d("11:00"), "done", proof, []string{}, "")
	f.send(store)

	const spans = "SELECT issue_key, step, value, formatDateTime(started_at, '%H:%i'), formatDateTime(ended_at, '%H:%i') FROM events.issue_state_spans " +
		"WHERE project = 'TL' AND issue_key IN ('TL-21', 'TL-22', 'TL-23') AND field = 'designGate' ORDER BY issue_key, started_at, step"
	const wantSpans = "TL-21\tspec\tclosed\t09:10\t09:40\nTL-21\t\topen\t09:40\t\\N\n" +
		"TL-22\t\tclosed\t10:10\t10:40\nTL-22\t\topen\t10:40\t\\N\n" +
		"TL-23\tspec\tclosed\t11:10\t11:50"
	const waitsQuery = "SELECT issue_key, formatDateTime(from_at, '%H:%i'), formatDateTime(to_at, '%H:%i'), segment, detail, ref FROM events.issue_intervals " +
		"WHERE project = 'TL' AND issue_key = '%s' AND segment = 'design gate' ORDER BY position"
	waits := func() string {
		t.Helper()
		var rows []string
		for _, issue := range []string{"TL-21", "TL-22", "TL-23"} {
			if got := store.Query(t, telemetrytest.Admin, on(waitsQuery, issue)); got != "" {
				rows = append(rows, got)
			}
		}
		return strings.Join(rows, "\n")
	}
	const wantWaits = "TL-21\t09:10\t09:40\tdesign gate\tspec\tgate/spec\n" +
		"TL-22\t10:10\t10:40\tdesign gate\t\tgate\n" +
		"TL-23\t11:10\t11:50\tdesign gate\tspec\tgate/spec"
	check := func(when string) {
		t.Helper()
		if got := timelineRows(t, store, spans); got != wantSpans {
			t.Errorf("%s, the design-gate spans of events.issue_state_spans:\n got %q\nwant %q", when, got, wantSpans)
		}
		if got := waits(); got != wantWaits {
			t.Errorf("%s, the design-gate waits of events.issue_intervals:\n got %q\nwant %q", when, got, wantWaits)
		}
	}
	check("as migrated")

	const ends = "if(x.1 = 'designGate' AND gate IS NOT NULL AND (own IS NULL OR gate < own), gate, own)"
	const timelineEnds = "own"
	for _, control := range []struct {
		what         string
		replacements []string
		spans, waits string
	}{
		{"the timeline migration's view", []string{ends, timelineEnds}, "TL-21\tspec\tclosed\t09:10\t\\N", "TL-21\t09:10\t09:40\t"},
		{"a view a stepless change ends no span of a step in", []string{"(y.1 = 'designGate' AND y.3 = '') OR ", ""}, "TL-21\tspec\tclosed\t09:10\t\\N", "TL-21\t09:10\t09:40\t"},
		{"a view the move to done ends no span in", []string{" OR (y.1 = 'phase' AND y.4 = 'done')", ""}, "TL-23\tspec\tclosed\t11:10\t\\N", ""},
	} {
		restore := changedView(t, store, "issue_state_spans", control.replacements...)
		if got := timelineRows(t, store, spans); got == wantSpans || !containsLine(got, control.spans) {
			t.Errorf("control: %s gives the design-gate spans %q, want the line %q", control.what, got, control.spans)
		}
		if control.waits != "" {
			if got := waits(); got == wantWaits || containsPrefix(got, control.waits) {
				t.Errorf("control: %s still gives TL-21's design-gate wait 09:10 to 09:40: %q", control.what, got)
			}
		}
		restore()
	}
	restore := changedView(t, store, "issue_intervals", "if(g.step = '', 'gate', concat('gate/', g.step))", "concat('gate/', g.step)")
	if got := waits(); got == wantWaits || !containsLine(got, "TL-22\t10:10\t10:40\tdesign gate\t\tgate/") {
		t.Errorf("control: events.issue_intervals that gives every gate gate/<step> gives the waits %q, want TL-22's ref gate/", got)
	}
	restore()
	check("once restored")
}

func containsLine(rows, line string) bool {
	for _, row := range strings.Split(rows, "\n") {
		if row == line {
			return true
		}
	}
	return false
}

func containsPrefix(rows, prefix string) bool {
	for _, row := range strings.Split(rows, "\n") {
		if strings.HasPrefix(row, prefix) {
			return true
		}
	}
	return false
}
