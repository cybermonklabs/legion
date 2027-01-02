package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestShapesReportVoidsASharedRunWithoutTheHourOfItsReplay(t *testing.T) {
	t.Parallel()
	missed := withLine(passingLines(), gatedLine(measureDBCPUP95, measureFail))
	for name, c := range map[string]struct {
		edit  func(r *testRun)
		flags []string
		void  string
	}{
		"both readings hold": {},
		"no reading":         {edit: func(r *testRun) { r.noHours = true }, void: "no reading of the hours of the other databases' load"},
		"no reading, and a limit missed": {edit: func(r *testRun) { r.noHours, r.measures = true, missed },
			void: "no reading of the hours of the other databases' load"},
		"the first reading alone": {edit: func(r *testRun) {
			r.noHours, r.files = true, map[string]any{neighbourHoursGateFileName: testNeighbourHours(at(t, testDump1).Add(9 * time.Hour))}
		}, void: "no reading of the hours of the other databases' load"},
		"a release between the readings": {edit: func(r *testRun) {
			r.hours = func(_, record *neighbourHoursFile) {
				record.Holds, record.Why = false, "the busiest hour has 1.4 times the work"
			}
		}, void: "the busiest hour has 1.4 times the work"},
		"the first reading does not hold, the second does": {edit: func(r *testRun) {
			r.hours = func(gate, _ *neighbourHoursFile) { gate.Holds, gate.Why = false, "an hour with 0.7 times the work" }
		}},
		"a reading of another moment": {edit: func(r *testRun) {
			r.hours = func(_, record *neighbourHoursFile) { record.At = record.At.Add(-time.Hour) }
		}, void: "not of its replay's start"},
		"a reading of another profile": {edit: func(r *testRun) {
			r.hours = func(_, record *neighbourHoursFile) { record.ProfileSHA256 = "5eed" }
		}, void: "of another profile"},
		"a rehearsal with no reading": {edit: func(r *testRun) { r.noHours = true }, flags: []string{"-rehearsal", "no releases yet"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := shared("prod-32", 4000, passingLines())
			if c.edit != nil {
				c.edit(&r)
			}
			sum, _ := runShapesReportIn(t, t.TempDir(), c.flags, r)
			run := shapeNamed(t, sum, "prod-32").Runs[0]
			reasons := strings.Join(run.VoidReasons, "; ")
			if want := c.void != ""; run.Void != want || run.Passes == want || !strings.Contains(reasons, c.void) || want && run.VoidClass != voidNeighbourHour {
				t.Errorf("the run is void %t (%s: %s) and passes %t, want void %t for %q", run.Void, run.VoidClass, reasons, run.Passes, want, c.void)
			}
		})
	}
}

func TestShapesReportAsksNoHourOfAnAloneRun(t *testing.T) {
	t.Parallel()
	r := testRun{shape: "alone-32", c: shapeAlone, regional: 4000, measures: passingLines()}
	sum, _ := runShapesReportOn(t, r)
	if run := shapeNamed(t, sum, "alone-32").Runs[0]; run.Void || !run.Passes || run.NeighbourHours != nil {
		t.Errorf("the run alone is void %t (%q), passes %t and carries the readings %+v, want it to pass with none", run.Void, run.VoidReasons, run.Passes, run.NeighbourHours)
	}
}

// The run's own CPU holds; with the busiest hour of the 7 days, which its window leaves out, it would not.
func TestShapesReportPostsBothReadingsAndTheCPUWithTheBusiestHour(t *testing.T) {
	t.Parallel()
	every := func(v float64) (m neighbourMinutes) {
		for i := range m {
			m[i] = v
		}
		return m
	}
	r := shared("prod-32", 4000, passingLines())
	r.files = map[string]any{neighbourCPUFileName: neighbourCPUFile{VCPUs: 32, StartMinute: 45, Minutes: 15, CPUSecondsPerSecond: every(16), Load: neighbourCPUGroup{Name: neighbourLoadName, CPU: every(4)}}}
	r.hours = func(gate, record *neighbourHoursFile) {
		gate.Hours[1].WorkS, gate.Ratio = 1050, 1.05
		out := neighbourHour{Start: record.Hours[0].Start.Add(-time.Hour), WorkS: 2000}
		late := neighbourHour{Start: out.Start.Add(-time.Hour), WorkS: 55, Incomplete: "59 of its 60 minutes are missing"}
		record.Hours = append([]neighbourHour{late, out}, record.Hours...)
		record.Busiest = &record.Hours[3]
		record.WindowWhy = "example-service 1.2 changed the work by +25.0%"
		record.Releases = []neighbourReleaseRead{{neighbourRelease: neighbourRelease{At: record.WindowStart, Share: 0.25, What: "example-service 1.2"}, Effect: "it starts the window"}}
		record.CPU = &neighbourHoursCPU{Hour: out, Multiple: 10, Target: every(12), P95: 12, Peak: 12, FewestVCPUs: 32, TierVCPUs: 8, TierHolds: new(false)}
	}
	root := t.TempDir()
	sum, _ := runShapesReportIn(t, root, nil, r)
	run := shapeNamed(t, sum, "prod-32").Runs[0]
	h := run.NeighbourHours
	if run.Void || !run.Passes || h == nil || h.Gate == nil || h.Record == nil || h.GapS == nil || *h.GapS != 3600 {
		t.Fatalf("the run is void %t (%q), passes %t and carries %+v, want it to pass with both readings an hour apart", run.Void, run.VoidReasons, run.Passes, h)
	}
	if want := (shapeNeighbourHoursCPU{VCPUs: 32, P95: 0.5, Max: 0.5, BusiestP95: 0.75, BusiestMax: 0.75, Differs: true}); h.CPU == nil || *h.CPU != want {
		t.Errorf("the run's CPU beside the busiest hour's is %+v, want %+v", h.CPU, want)
	}
	b, err := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(string(b), "## The hour of the other databases' load")
	section, _, _ = strings.Cut(section, "\n## ")
	for _, want := range []string{"| 1050.0 |", "| 1.050 |", "| 1100.0 |", "| 1000.0 |", "| 1.100 |", "started 1h0m0s after the first reading", "(2000)", "55?", "59 of its 60 minutes",
		"example-service 1.2", "+25.0%", "0.750", "would hold the busiest hour: false", "the architect decides"} {
		if !strings.Contains(section, want) {
			t.Errorf("SHAPES.md does not post %q of the readings:\n%s", want, section)
		}
	}
}
