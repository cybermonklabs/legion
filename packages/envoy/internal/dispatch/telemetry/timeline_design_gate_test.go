package telemetry_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// gate is a designGate change of the state lane, of step, or of no step where step is "", as a
// daemon from cybermonklabs/legion#11628 on writes it.
func gate(step string, old, new any) map[string]any {
	c := change("designGate", old, new)
	if step != "" {
		c["step"] = step
	}
	return c
}

// A designGate change that names no step ends every design-gate span of the issue that is still
// open, and a span ends no later than the issue's move to done. TL-21's spec gate, closed by an
// older daemon's change of the step, ends at the stepless open that follows it. TL-22's stepless
// closed and open give one design-gate wait, whose ref is `gate` with no step after it. TL-23's
// spec gate, closed with no stepless change after it, ends when its phase moves to done. The
// controls: the view as the timeline migration writes it, which leaves TL-21's and TL-23's spans
// open and extends TL-21's wait to its Dispatch close; the views that drop one of the two ends;
// and the intervals' view that gives every gate `gate/<step>`, which gives TL-22's wait `gate/`.
func TestADesignGateChangeOfNoStepEndsEveryStepsGateSpan(t *testing.T) {
	setupStarted := time.Now()
	store := migratedStore(t)
	t.Logf("setting up the migrated store and reader took %s", time.Since(setupStarted))
	holdTimelineRefreshes(t, store)
	f := newTimelineFixture(t)
	d := func(hm string) string { return "2026-12-15T" + hm + ":00Z" }
	proof := []string{"type:proof"}
	f.issue("TL-21", "issue.created", d("09:00"), d("09:00"), "todo", proof, []string{}, "")
	f.state("TL-21", d("09:10"), gate("spec", nil, "closed"))
	f.state("TL-21", d("09:40"), gate("", "closed", "open"))
	// Close the issue in Dispatch without a daemon phase change. If the gate span stays open,
	// the wait ends at this close instead of at the current time, which could also print as 09:40.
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
	// Each issue's segments are read on their own, as a reader names one issue, and as the admin
	// login: a live read of events.issue_intervals takes about a second of 2 CPUs, and on a busy
	// machine passed legion_dispatch_reader's 5 s. This test checks the rules; the reader's limits
	// are TestTheTimelineReadsOneIssueInUnderASecond's.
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

	// The end rule as 20261222201500_issue_state_spans_linear writes it: a design gate ends at the
	// earlier of its own end and its other end (the next designGate change that names no step, or
	// the next move of the phase to done). The timeline migration's view ended it at its own end
	// alone: the next change of the same field, role and step.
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

// containsLine says whether one line of rows is line.
func containsLine(rows, line string) bool {
	for _, row := range strings.Split(rows, "\n") {
		if row == line {
			return true
		}
	}
	return false
}

// containsPrefix says whether a line of rows starts with prefix.
func containsPrefix(rows, prefix string) bool {
	for _, row := range strings.Split(rows, "\n") {
		if strings.HasPrefix(row, prefix) {
			return true
		}
	}
	return false
}
