package report

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

func fixture() Run {
	return Run{Models: []selection.Model{{Model: manifest.Model{ID: "fixture", Properties: []manifest.Property{
		{Name: "mutex", Kind: "hold"}, {Name: "bothEntered", Kind: "witness"}, {Name: "good", GoTest: "go"}, {Name: "bad", GoTest: "go"}, {Name: "unknown", GoTest: "go"},
	}}}}}
}

func result(prop, stage, status string, elapsed *time.Duration) Row {
	return Row{Model: "fixture", Property: prop, Stage: stage, Verdict: verdict.Verdict{Status: status, Detail: "detail"}, Backend: "checker", Elapsed: elapsed}
}

func eventsFor(r Run) []event { return slices.Collect(r.events) }
func propertyEvents(events []event, name string) []event {
	return slices.DeleteFunc(slices.Clone(events), func(e event) bool { return e.Test != name })
}
func actions(events []event) []string {
	var names []string
	for _, e := range events {
		names = append(names, e.Action)
	}
	return names
}

func TestReportFramesAndEnds(t *testing.T) {
	r := fixture()
	r.Rows = []Row{result("good", "go-tests", verdict.Pass, nil), result("bad", "go-tests", verdict.Fail, nil), result("unknown", "go-tests", verdict.NoResult, nil)}
	const raw = `{"Action":"start","Package":"example.com/checks"}`
	r.GoEvents = []string{raw}
	path := filepath.Join(t.TempDir(), "report.jsonl")
	if err := r.Write(path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.HasSuffix(string(data), raw+"\n") {
		t.Fatalf("missing baseline event: %v %s", err, data)
	}
	events := eventsFor(r)
	if events[0] != (event{Package: "models:fixture", Action: "start"}) {
		t.Fatalf("opening: %+v", events[0])
	}
	if e := events[len(events)-2]; e.Output != "FAIL\tmodels:fixture\t0.000s\n" || e.OutputType != "frame" {
		t.Fatalf("final output: %+v", e)
	}
	if e := events[len(events)-1]; e.Action != "fail" || e.Elapsed == nil || *e.Elapsed != 0 {
		t.Fatalf("end: %+v", e)
	}
	for _, e := range events {
		if e.Action == "output" && e.Elapsed != nil {
			t.Fatalf("elapsed on output: %+v", e)
		}
	}
	for _, row := range r.Rows {
		t.Run(row.Property, func(t *testing.T) {
			own := propertyEvents(events, row.Property)
			want := []string{"run", "output", "output"}
			if row.Verdict.Status != verdict.NoResult {
				want = append(want, "output", strings.ToLower(row.Verdict.Status))
			}
			if !slices.Equal(actions(own), want) || own[1].OutputType != "frame" || own[1].Output != "=== RUN   "+row.Property+"\n" || own[2].OutputType != "" || own[2].Output != row.Line()+"\n" || strings.Contains(own[2].Output, "time=") {
				t.Fatalf("events: %+v", own)
			}
			if len(want) > 3 {
				if own[3].OutputType != "frame" || own[3].Output != "--- "+row.Verdict.Status+": "+row.Property+" (0.00s)\n" || own[4].Elapsed == nil || *own[4].Elapsed != 0 {
					t.Fatalf("terminal: %+v", own)
				}
			}
		})
	}
}

func TestFaultEventsFollowPropertiesInManifestOrder(t *testing.T) {
	r := fixture()
	r.Models[0].Properties = r.Models[0].Properties[2:4] // good, then bad
	good := result("good", "go-tests", verdict.Pass, nil)
	bad := result("bad", "go-tests", verdict.Fail, nil)
	badFault, goodFault := bad, good
	badFault.Fault, goodFault.Fault = "break-bad", "break-good"
	r.Rows = []Row{good, bad, badFault, goodFault} // Fault order differs from property order.
	var got []string
	for _, e := range eventsFor(r) {
		if e.Test == "" {
			continue
		}
		if e.Action == "output" {
			got = append(got, e.Output)
		} else {
			got = append(got, e.Action+" "+e.Test)
		}
	}
	want := []string{
		"run good", "=== RUN   good\n", good.Line() + "\n",
		"run bad", "=== RUN   bad\n", bad.Line() + "\n",
		badFault.Line() + "\n", goodFault.Line() + "\n",
		"--- PASS: good (0.00s)\n", "pass good",
		"--- FAIL: bad (0.00s)\n", "fail bad",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("events = %q, want %q", got, want)
	}
}

func TestFaultStatusCountsTowardPropertyEnd(t *testing.T) {
	for _, tc := range []struct{ status, end string }{{verdict.NotRun, ""}, {verdict.Fail, "fail"}} {
		t.Run(tc.status, func(t *testing.T) {
			r := fixture()
			baseline := result("mutex", "exhaustive", verdict.Pass, nil)
			fault := result("mutex", "exhaustive", tc.status, nil)
			fault.Fault = "break-mutex"
			r.Rows = []Row{baseline, fault}
			want := []string{"run", "output", "output", "output"}
			if tc.end != "" {
				want = append(want, "output", tc.end)
			}
			if got := actions(propertyEvents(eventsFor(r), "mutex")); !slices.Equal(got, want) {
				t.Fatalf("property actions = %v, want %v", got, want)
			}
		})
	}
}

// A fault module's one call gives each fault of a property a row with the call's time.
func TestPropertyEndCountsEachCheckerCallOnce(t *testing.T) {
	hold, call, other := time.Second, 2*time.Second, 2*time.Second
	for _, tc := range []struct {
		name   string
		faults []*time.Duration
		end    float64
	}{
		{"one fault module call", []*time.Duration{&call, &call}, 3},
		{"a patch each", []*time.Duration{&call, &other}, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := fixture()
			r.Rows = []Row{result("mutex", "simulate", verdict.Pass, &hold)}
			for i, elapsed := range tc.faults {
				row := result("mutex", "simulate", verdict.Pass, elapsed)
				row.Fault = []string{"no-guard", "skip-guard"}[i]
				r.Rows = append(r.Rows, row)
			}
			e := propertyEvents(eventsFor(r), "mutex")
			if end := e[len(e)-1]; end.Action != "pass" || end.Elapsed == nil || *end.Elapsed != tc.end {
				t.Fatalf("end %s after %q, want pass after %.2fs", end.Action, e[len(e)-2].Output, tc.end)
			}
		})
	}
}

func TestPassingPackageOutputIsNotAFrame(t *testing.T) {
	r := fixture()
	duration := 2*time.Second + 12_345_590*time.Nanosecond
	r.Rows = []Row{result("good", "go-tests", verdict.Pass, &duration)}
	r.Time("fixture", "go-tests", "", &duration, Usage{})
	events := eventsFor(r)
	if e := events[len(events)-2]; e.Output != "ok  \tmodels:fixture\t2.012s\n" || e.OutputType != "" {
		t.Fatalf("final output: %+v", e)
	}
	if e := events[len(events)-1]; e.Action != "pass" || e.Elapsed == nil || *e.Elapsed != 2.012 {
		t.Fatalf("end: %+v", e)
	}
}

func TestReportReaderFindsPropertyTimesOnTerminalEvents(t *testing.T) {
	r := fixture()
	for _, tc := range []struct {
		prop, stage, status string
		duration            time.Duration
	}{
		{"", "typecheck", verdict.Pass, 500400 * time.Microsecond}, {"good", "build", verdict.Pass, 1254200 * time.Microsecond},
		{"good", "go-tests", verdict.Pass, 2001800 * time.Microsecond}, {"bad", "go-tests", verdict.Fail, 757800 * time.Microsecond},
	} {
		r.Rows = append(r.Rows, result(tc.prop, tc.stage, tc.status, &tc.duration))
		r.Time("fixture", tc.stage, "", &tc.duration, Usage{})
	}
	events := eventsFor(r)
	for _, tc := range []struct {
		name, frame string
		elapsed     float64
	}{{"good", "--- PASS: good (3.26s)\n", 3.26}, {"bad", "--- FAIL: bad (0.76s)\n", 0.76}} {
		e := propertyEvents(events, tc.name)
		if e[len(e)-2].Output != tc.frame || e[len(e)-1].Elapsed == nil || *e[len(e)-1].Elapsed != tc.elapsed {
			t.Fatalf("%s: %+v", tc.name, e)
		}
	}
	if events[len(events)-2].Output != "FAIL\tmodels:fixture\t4.514s\n" || *events[len(events)-1].Elapsed != 4.514 {
		t.Fatalf("package: %+v", events[len(events)-2:])
	}
}

func TestTypecheckIsNotAPropertyPass(t *testing.T) {
	r := fixture()
	r.Rows = []Row{result("", "typecheck", verdict.Pass, nil)}
	events := eventsFor(r)
	if events[1].Test != "" || events[1].Output != r.Rows[0].Line()+"\n" || !slices.Equal(actions(propertyEvents(events, "mutex")), []string{"run", "output"}) {
		t.Fatalf("events: %+v", events)
	}
}

func proofRun() Run {
	return Run{Models: []selection.Model{{Model: manifest.Model{ID: "fixture", Properties: []manifest.Property{{Name: "proof", Theorem: "M.proof"}}}}}}
}

func TestPropertyNeedsAllRowsToPass(t *testing.T) {
	for _, tc := range []struct{ status, end string }{{verdict.Pass, "pass"}, {verdict.Fail, "fail"}, {verdict.NoResult, ""}} {
		t.Run(tc.status, func(t *testing.T) {
			r := proofRun()
			r.Rows = []Row{result("proof", "build", verdict.Pass, nil), result("proof", "axioms", tc.status, nil)}
			want := []string{"run", "output", "output", "output"}
			if tc.end != "" {
				want = append(want, "output", tc.end)
			}
			if got := actions(propertyEvents(eventsFor(r), "proof")); !slices.Equal(got, want) {
				t.Fatalf("%v, want %v", got, want)
			}
		})
	}
}

func TestSimulationPassNeedsItsScheduledTLCResult(t *testing.T) {
	for _, tc := range []struct {
		name, exhaustive, end string
		awaiting              bool
	}{
		{name: "simulation alone", end: "pass"},
		{name: "interrupted TLC", awaiting: true},
		{name: "TLC without a result", exhaustive: verdict.NoResult, awaiting: true},
		{name: "completed TLC", exhaustive: verdict.Pass, end: "pass", awaiting: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := fixture()
			r.Models[0].Properties = r.Models[0].Properties[:1]
			sim := result("mutex", "simulate", verdict.Pass, nil)
			sim.AwaitingTLC = tc.awaiting
			r.Rows = []Row{sim}
			if tc.exhaustive != "" {
				r.Rows = append(r.Rows, result("mutex", "exhaustive", tc.exhaustive, nil))
			} else if tc.awaiting {
				stop := result("", "selection", verdict.NoResult, nil)
				stop.Verdict.Detail = "interrupted"
				r.Rows = append(r.Rows, stop)
				r.Interrupted = true
			}
			var end string
			for _, e := range propertyEvents(eventsFor(r), "mutex") {
				if e.Elapsed != nil {
					end = e.Action
				}
			}
			undecided := strings.Contains(r.Summary(), "`mutex`: not decided by this run.")
			if end != tc.end || undecided != (tc.end == "") {
				t.Errorf("end=%q (want %q), summary:\n%s", end, tc.end, r.Summary())
			}
		})
	}
}

func TestBuildFailureFailsTheoremWithoutAxioms(t *testing.T) {
	r := proofRun()
	r.Rows = []Row{result("proof", "build", verdict.Fail, nil)}
	if !slices.Contains(actions(propertyEvents(eventsFor(r), "proof")), "fail") || !strings.Contains(r.Summary(), "`proof` (build): **FAIL**") || strings.Contains(r.Summary(), "not decided") {
		t.Fatal(r.Summary())
	}
}

func TestOnlyAdjacentRowsOfTheSameModelSharePrintedTraces(t *testing.T) {
	r := fixture()
	r.Models = append(r.Models, selection.Model{Model: manifest.Model{ID: "other"}})
	var stdout bytes.Buffer
	row := result("mutex", "build", verdict.NoResult, nil)
	row.Verdict.Trace = "compiler log\n"
	first := row
	r.Record(&stdout, row)
	row.Property = "bothEntered"
	second := row
	r.Record(&stdout, row)
	clean := result("", "build", verdict.Pass, nil)
	r.Record(&stdout, clean)
	row.Property = ""
	fourth := row
	r.Record(&stdout, row)
	row.Model = "other"
	r.Record(&stdout, row)
	want := strings.Join([]string{first.Line(), "compiler log", second.Line(), clean.Line(), fourth.Line(), "compiler log", row.Line(), "compiler log", ""}, "\n")
	if stdout.String() != want {
		t.Fatalf("got\n%s\nwant\n%s", stdout.String(), want)
	}
	var traced []string
	for _, e := range eventsFor(r) {
		if e.Test != "" && e.Output == "compiler log\n" {
			traced = append(traced, e.Test)
		}
	}
	if !slices.Equal(traced, []string{"mutex", "bothEntered"}) {
		t.Fatalf("traced: %v", traced)
	}
}

func TestSummaryNamesUndecidedProperties(t *testing.T) {
	r := fixture()
	r.Rows = []Row{result("", "typecheck", verdict.Pass, nil), result("good", "go-tests", verdict.Pass, nil)}
	summary := r.Summary()
	if !strings.Contains(summary, "`fixture` / `mutex`: not decided by this run.") || !strings.Contains(summary, "`fixture` / witness `bothEntered`: not decided by this run.") || strings.Contains(summary, "`good`: not decided") || strings.Contains(summary, "All selected checks passed.") {
		t.Fatal(summary)
	}
}

func TestFaultRowsDoNotDecideProperties(t *testing.T) {
	for _, status := range []string{verdict.Pass, verdict.Fail} {
		r := fixture()
		row := result("mutex", "exhaustive", status, nil)
		row.Fault = "break-mutex"
		r.Rows = []Row{row}
		if summary := r.Summary(); !strings.Contains(summary, "`fixture` / `mutex`: not decided by this run.") {
			t.Errorf("%s fault decided the property:\n%s", status, summary)
		}
	}
}

func TestSummaryLinesReachStdout(t *testing.T) {
	r := fixture()
	r.Models[0].Properties = r.Models[0].Properties[2:3]
	r.Rows = []Row{result("good", "go-tests", verdict.Pass, nil)}
	var out bytes.Buffer
	path := filepath.Join(t.TempDir(), "summary.md")
	if err := r.WriteSummary(&out, path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != out.String() || !strings.Contains(out.String(), "All selected checks passed.") {
		t.Fatalf("%v, stdout=%q summary=%q", err, out.String(), data)
	}
}
