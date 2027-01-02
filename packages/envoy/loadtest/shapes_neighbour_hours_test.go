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

// The hour taken again has 0.7 times the calibrated hour's work, so the run carried the heavier load.
func TestShapesReportLeavesAMissUnderTheHeavierLoadToTheArchitect(t *testing.T) {
	t.Parallel()
	every := func(v float64) (m neighbourMinutes) {
		for i := range m {
			m[i] = v
		}
		return m
	}
	oneHigh := every(2)
	oneHigh[30] = 20
	const decides = "undecided: INFRA-7170's architect decides"
	for name, c := range map[string]struct {
		lines  []measure
		again  *neighbourMinutes
		noCPU  bool
		says   []string
		silent string
	}{
		"a pass counts": {lines: passingLines(), again: new(every(2))},
		"a pass that the hour's p95 minute would miss":    {lines: passingLines(), again: new(every(16)), says: []string{"it passed, but", "0.875 in its p95 minute"}},
		"a pass that its highest minute alone would miss": {lines: passingLines(), again: &oneHigh, says: []string{"it passed, but", "0.438 in its p95 minute and 1.000 in its highest"}},
		"a pass with no reading of that hour's CPU":       {lines: passingLines(), says: []string{"it passed, but", "an example fault", "neighbour-hours -at"}},
		"a pass with no reading of its own CPU":           {lines: passingLines(), again: new(every(2)), noCPU: true, says: []string{"it passed, but", neighbourCPUFileName, "6 weeks"}},
		"a CPU miss": {lines: withLine(passingLines(), gatedLine(measureDBCPUP95, measureFail)), again: new(every(2)),
			says: []string{"it missed a limit (" + measureDBCPUP95, "0.438 in its p95 minute"}, silent: "no arithmetic decides"},
		"a miss on a time": {lines: withLine(passingLines(), gatedLine("family.search.read.p95", measureFail)), again: new(every(2)),
			says: []string{"it missed a limit (family.search.read.p95", "no arithmetic decides a miss on a time"}, silent: "p95 minute and"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := shared("prod-32", 4000, c.lines)
			if !c.noCPU {
				r.files = map[string]any{neighbourCPUFileName: neighbourCPUFile{VCPUs: 32, Minutes: 60, CPUSecondsPerSecond: every(16), Load: neighbourCPUGroup{Name: neighbourLoadName, CPU: every(4)}}}
			}
			r.hours = func(_, record *neighbourHoursFile) {
				record.Hours[0].WorkS, record.Hours[1].WorkS = 600, 700
				record.Ratio, record.Heavier, record.AgainCPUWhy = 0.7, true, "an example fault"
				if c.again != nil {
					record.AgainCPU, record.AgainCPUWhy = &neighbourHoursCPU{Hour: *record.Busiest, Multiple: 10, Target: *c.again}, ""
				}
			}
			root := t.TempDir()
			sum, _ := runShapesReportIn(t, root, nil, r)
			shape := shapeNamed(t, sum, "prod-32")
			run := shape.Runs[0]
			if len(c.says) == 0 {
				if run.Undecided != "" || !run.Counted || !run.Passes || shape.CountedPasses != 1 || shape.Held {
					t.Fatalf("the run is undecided %q, counts %t, passes %t and its shape is held %t, want a pass that counts", run.Undecided, run.Counted, run.Passes, shape.Held)
				}
				return
			}
			for _, want := range append(c.says, decides, "(700.0 s)", "(1000.0 s)") {
				if !strings.Contains(run.Undecided, want) {
					t.Errorf("the run is undecided for %q, want %q in it", run.Undecided, want)
				}
			}
			if c.silent != "" && strings.Contains(run.Undecided, c.silent) {
				t.Errorf("the run is undecided for %q, want nothing of %q", run.Undecided, c.silent)
			}
			if run.Void || run.Counted || shape.CountedPasses+shape.CountedFails != 0 || shape.State != shapeStateHeld || !strings.Contains(shape.Stopped, decides) || shape.StopResolution != "" ||
				len(sum.NextDump) != 0 || sum.Named != nil || caseOf(t, sum, shapeShared).Blocked == nil {
				t.Errorf("void %t, counted %t, %d passes and %d fails, state %s for %q (resolved %q), next dump %+v, named %v; want a held shape whose case waits, with no verdict and no run owed",
					run.Void, run.Counted, shape.CountedPasses, shape.CountedFails, shape.State, shape.Stopped, shape.StopResolution, sum.NextDump, sum.Named)
			}
			b, err := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
			if err != nil || !strings.Contains(string(b), "| "+run.Undecided) || !strings.Contains(string(b), "yes, as the heavier load") {
				t.Errorf("SHAPES.md (%v) does not say that the run is undecided and carried the heavier load:\n%s", err, b)
			}
			if got := (campaignResultRun{Passes: run.Passes, Undecided: run.Undecided, Reasons: run.Reasons}).verdict(); got != run.Undecided {
				t.Errorf("the campaign's result gives the verdict %q, want %q", got, run.Undecided)
			}
			sum, _ = runShapesReportIn(t, t.TempDir(), []string{"-held-ruling", "prod-32=stop:ruling-stop"}, r)
			if s := shapeNamed(t, sum, "prod-32"); !strings.Contains(s.StopResolution, "ruling-stop") || caseOf(t, sum, shapeShared).Blocked != nil {
				t.Errorf("after the ruling the shape is resolved by %q, want the ruling, and its case free", s.StopResolution)
			}
		})
	}
}
