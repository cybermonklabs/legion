package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The report reduces load.sh's samples into each phase's apply and park rates and batch p99, the lag
// curve, the 10x catch-up and the rebind, and judges three verdicts. These rows build its inputs
// from sample files of their own, so each verdict and each UNKNOWN can fail without the cluster rig.

var reportT0 = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

// reportWorld is one row's inputs: samples every 10 s through five phases, each 100 s long, with
// the counters, histogram and lag series a healthy intake reports, which a row then changes.
type reportWorld struct {
	samples []map[string]any
	marks   [][3]string
	backlog map[string]any
	limit   int64
}

// at is t0 plus s seconds as load.sh's stamps write it.
func at(s float64) string {
	return reportT0.Add(time.Duration(s * float64(time.Second))).Format("2006-01-02T15:04:05.000000000Z")
}

// metricsText is one sample's Prometheus text: applied and parked counters, a one-bucket-pair
// histogram of apply seconds, the lag gauges, and the intake's bound gauge at 1.
func metricsText(applied, parked, under, total float64, lag, age float64) string {
	return strings.Join([]string{
		"# TYPE envoy_dispatch_ci_intake_applied_total counter",
		fmt.Sprintf(`envoy_dispatch_ci_intake_applied_total{kind="check_run"} %g`, applied),
		"# TYPE envoy_dispatch_ci_intake_parked_total counter",
		fmt.Sprintf(`envoy_dispatch_ci_intake_parked_total{reason="poison"} %g`, parked),
		fmt.Sprintf(`envoy_dispatch_ci_intake_apply_seconds_bucket{le="0.1"} %g`, under),
		fmt.Sprintf(`envoy_dispatch_ci_intake_apply_seconds_bucket{le="+Inf"} %g`, total),
		fmt.Sprintf("envoy_dispatch_ci_intake_lag_messages %g", lag),
		fmt.Sprintf("envoy_dispatch_ci_intake_oldest_pending_seconds %g", age),
		"envoy_dispatch_ci_intake_bound 1",
	}, "\n")
}

func newReportWorld() *reportWorld {
	w := &reportWorld{limit: 1 << 30, backlog: map[string]any{"messages": 50, "by_kind": map[string]int{"check_run": 50}, "last_sequence": 500}}
	phases := []string{"1x", "10x", "1x-after", "live"}
	for i, phase := range phases {
		start, end := float64(i*100), float64(i*100+100)
		startMark := phase
		if phase == "live" {
			startMark = "live-sampled"
		}
		w.marks = append(w.marks, [3]string{startMark, "start", at(start)}, [3]string{phase, "end", at(end)})
		for s := start; s <= end; s += 10 {
			n := s + 1
			lag := 0.0
			if phase == "10x" {
				lag = 5
			}
			sample := map[string]any{
				"time": at(s), "phase": phase,
				"metrics":  metricsText(10*n, n/10, 9*n, 10*n, lag, lag),
				"consumer": map[string]any{"num_pending": 0, "num_ack_pending": 0, "ack_floor": map[string]any{"stream_seq": int(400 + s/3)}},
				"stream":   map[string]any{"bytes": 1000},
				"live":     nil,
			}
			if phase == "live" {
				sample["live"] = map[string]any{"count": 120, "pending": 3, "oldest_seconds": 30}
			}
			w.samples = append(w.samples, sample)
		}
	}
	w.marks = append(w.marks, [3]string{"rebind", "start", at(300)})
	return w
}

// sample is the sample of phase at s seconds.
func (w *reportWorld) sample(t *testing.T, phase string, s float64) map[string]any {
	t.Helper()
	for _, sample := range w.samples {
		if sample["phase"] == phase && sample["time"] == at(s) {
			return sample
		}
	}
	t.Fatalf("no sample of %s at %gs", phase, s)
	return nil
}

// run writes w's inputs and runs the report, answering its exit code, its printed lines and the
// report it wrote.
func (w *reportWorld) run(t *testing.T) (int, string, map[string]any) {
	t.Helper()
	dir := t.TempDir()
	write := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	var samples strings.Builder
	for _, s := range w.samples {
		line, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		samples.Write(line)
		samples.WriteByte('\n')
	}
	var marks strings.Builder
	for _, m := range w.marks {
		marks.WriteString(strings.Join(m[:], "\t") + "\n")
	}
	backlog, err := json.Marshal(w.backlog)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "report.json")
	var printed strings.Builder
	code := report([]string{"-samples", write("samples.jsonl", samples.String()), "-phases", write("phases.tsv", marks.String()),
		"-backlog", write("backlog.json", string(backlog)), "-stream-max-bytes", fmt.Sprint(w.limit), "-out", out}, &printed)
	var written map[string]any
	if body, err := os.ReadFile(out); err == nil {
		if err := json.Unmarshal(body, &written); err != nil {
			t.Fatalf("the report wrote %q: %v", body, err)
		}
	}
	return code, printed.String(), written
}

func TestAHealthyRunPassesEveryVerdictWithItsFigures(t *testing.T) {
	code, printed, written := newReportWorld().run(t)
	if code != 0 {
		t.Fatalf("a healthy run exits %d, want 0:\n%s", code, printed)
	}
	phases := written["phases"].(map[string]any)
	tenX := phases["10x"].(map[string]any)
	if got := tenX["applied_per_second"].(float64); got != 10 {
		t.Errorf("10x applies %g a second, want 10", got)
	}
	p99 := tenX["batch_p99"].(map[string]any)
	if _, above := p99["above_seconds"]; !above {
		t.Errorf("10x's p99 is %v, want above the 0.1 s bucket (a tenth of the applies fall above it)", p99)
	}
	verdicts := written["verdicts"].(map[string]any)
	for _, name := range []string{"lag_zero_within_10m_of_10x", "rebind_drained_within_1h", "rebind_live_lag_under_10m"} {
		if verdicts[name] != "PASS" {
			t.Errorf("%s reads %v, want PASS", name, verdicts[name])
		}
	}
	curve := written["lag_curve"].([]any)
	if got := len(curve); got != 44 {
		t.Errorf("the lag curve holds %d points, want every sample's 44", got)
	}
	// The live snapshot is load.sh's whole object, as the sampler wrote it.
	live, _ := curve[len(curve)-1].(map[string]any)["live"].(map[string]any)
	if live["count"] != float64(120) || live["pending"] != float64(3) || live["oldest_seconds"] != float64(30) {
		t.Errorf("the last point's live snapshot is %v, want count 120, pending 3 and oldest_seconds 30", live)
	}
}

// A missing input reads UNKNOWN (exit 2) and never passes: no sample, a phase with a gap above 30 s,
// a counter absent from a phase's first or last sample, a histogram absent, a lag gauge absent, no
// live snapshot in the rebind. Mutant: a missing counter read as 0 (absent from the first sample,
// the phase's rate is its last count over the phase, and it passes; fails).
func TestMissingDataReadsUnknownAndNeverPasses(t *testing.T) {
	rows := []struct {
		name   string
		change func(t *testing.T, w *reportWorld)
		want   string
	}{
		{"no sample", func(t *testing.T, w *reportWorld) { w.samples = nil }, "no sample"},
		{"a gap above 30 s in a phase", func(t *testing.T, w *reportWorld) {
			var kept []map[string]any
			for _, s := range w.samples {
				if s["phase"] == "1x" && (s["time"] == at(40) || s["time"] == at(50) || s["time"] == at(60)) {
					continue
				}
				kept = append(kept, s)
			}
			w.samples = kept
		}, "gap above 30 s"},
		{"a counter absent from a phase's last sample", func(t *testing.T, w *reportWorld) {
			s := w.sample(t, "10x", 200)
			s["metrics"] = strings.ReplaceAll(s["metrics"].(string), "envoy_dispatch_ci_intake_applied_total", "something_else")
		}, "envoy_dispatch_ci_intake_applied_total is missing or went back"},
		{"a counter absent from a phase's first sample", func(t *testing.T, w *reportWorld) {
			s := w.sample(t, "10x", 100)
			s["metrics"] = strings.ReplaceAll(s["metrics"].(string), "envoy_dispatch_ci_intake_applied_total", "something_else")
		}, "envoy_dispatch_ci_intake_applied_total is missing or went back"},
		{"the histogram absent", func(t *testing.T, w *reportWorld) {
			s := w.sample(t, "1x-after", 300)
			s["metrics"] = strings.ReplaceAll(s["metrics"].(string), "envoy_dispatch_ci_intake_apply_seconds_bucket", "something_else")
		}, "apply histogram is missing or empty"},
		{"a lag gauge absent", func(t *testing.T, w *reportWorld) {
			s := w.sample(t, "1x", 50)
			s["metrics"] = strings.ReplaceAll(s["metrics"].(string), "envoy_dispatch_ci_intake_lag_messages", "something_else")
		}, "holds no lag metric"},
		{"no live snapshot in the rebind", func(t *testing.T, w *reportWorld) {
			for _, s := range w.samples {
				if s["phase"] == "live" {
					s["live"] = nil
				}
			}
		}, "live"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			w := newReportWorld()
			row.change(t, w)
			code, printed, written := w.run(t)
			if code != 2 || !strings.Contains(printed, "UNKNOWN: ") || !strings.Contains(printed, row.want) {
				t.Fatalf("exit %d, printed %q; want exit 2 and an UNKNOWN naming %q", code, printed, row.want)
			}
			if written != nil {
				t.Errorf("an UNKNOWN run wrote a report: %v", written)
			}
		})
	}
}

// A counter that went back inside a phase, as a process restart leaves it, reads UNKNOWN: the
// phase's rate cannot be its last sample less its first. A counter declared and not yet sampled
// reads 0, as Prometheus text writes a counter no label has moved. Mutant: a reset read as a
// negative rate (the phase passes with it; fails).
func TestACounterResetReadsUnknownAndADeclaredUnsampledCounterReadsZero(t *testing.T) {
	w := newReportWorld()
	last := w.sample(t, "10x", 200)
	last["metrics"] = metricsText(5, 1, 4, 5, 0, 0)
	code, printed, _ := w.run(t)
	if code != 2 || !strings.Contains(printed, "envoy_dispatch_ci_intake_applied_total is missing or went back in phase 10x") {
		t.Fatalf("a counter that went back exits %d and prints %q; want exit 2 naming the counter and the phase", code, printed)
	}

	w = newReportWorld()
	for _, s := range w.samples {
		if s["phase"] == "1x" {
			text := s["metrics"].(string)
			text = strings.Replace(text, "envoy_dispatch_ci_intake_parked_total{reason=\"poison\"}", "#", 1)
			s["metrics"] = text
		}
	}
	code, printed, written := w.run(t)
	if code != 0 {
		t.Fatalf("a parked counter declared and never sampled in phase 1x exits %d: %s", code, printed)
	}
	if got := written["phases"].(map[string]any)["1x"].(map[string]any)["parked_per_second"].(float64); got != 0 {
		t.Errorf("1x parks %g a second, want 0 from a counter declared and never sampled", got)
	}
}

// The catch-up verdict passes only where a sample at most 600 s after 10x's end reads a lag of 0;
// the first such sample names the catch-up time. A lag of 0 exactly at 600 s passes; one only after
// it fails. Mutant: the window's end left open (the late catch-up passes; fails).
func TestTheCatchUpBoundaryIsTenMinutesAfterTheTenXEnd(t *testing.T) {
	for _, row := range []struct {
		name     string
		caughtAt float64
		want     string
		seconds  any
	}{
		{"caught up at the boundary", 600, "PASS", 600.0},
		{"caught up after the boundary", 610, "FAIL", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := newReportWorld()
			end := 200.0
			// Every sample after the 10x end lags until caughtAt seconds after it.
			for _, s := range w.samples {
				stamp, err := time.Parse(time.RFC3339Nano, s["time"].(string))
				if err != nil {
					t.Fatal(err)
				}
				offset := stamp.Sub(reportT0).Seconds()
				if offset >= end && offset < end+row.caughtAt {
					s["metrics"] = strings.Replace(s["metrics"].(string), "envoy_dispatch_ci_intake_lag_messages 0", "envoy_dispatch_ci_intake_lag_messages 7", 1)
					s["metrics"] = strings.Replace(s["metrics"].(string), "envoy_dispatch_ci_intake_lag_messages 5", "envoy_dispatch_ci_intake_lag_messages 7", 1)
				}
			}
			// The samples stop at 400 s; one more at each second the row needs.
			for _, extra := range []float64{end + 600, end + 610} {
				lag := 7.0
				if extra-end >= row.caughtAt {
					lag = 0
				}
				w.samples = append(w.samples, map[string]any{
					"time": at(extra), "phase": "after", "metrics": metricsText(5000, 50, 4500, 5000, lag, lag),
					"consumer": map[string]any{"num_pending": 0, "num_ack_pending": 0, "ack_floor": map[string]any{"stream_seq": 600}},
					"stream":   map[string]any{"bytes": 1000}, "live": nil,
				})
			}
			code, printed, written := w.run(t)
			verdict := written["verdicts"].(map[string]any)["lag_zero_within_10m_of_10x"]
			if verdict != row.want || fmt.Sprint(written["peak_catchup_seconds"]) != fmt.Sprint(row.seconds) {
				t.Fatalf("exit %d, verdict %v, catch-up %v; want %s and %v:\n%s", code, verdict, written["peak_catchup_seconds"], row.want, row.seconds, printed)
			}
		})
	}
}

// The catch-up verdict counts only a sample whose intake holds dispatch-ci (bound 1) and whose
// broker reads nothing pending and nothing awaiting an acknowledgement: an intake that loses its
// hold writes a lag of 0 and bound 0 with work still pending (delivery/ci_event_intake.go), and that
// sample proves no catch-up. A sample inside the window with no bound gauge or no pending count
// makes the run UNKNOWN.
func TestTheCatchUpCountsOnlyABoundSampleWithNothingPending(t *testing.T) {
	const end = 200.0
	// lagUntil makes every sample from the 10x end to end+until lag 7, so the row's own samples
	// decide the catch-up.
	lagUntil := func(t *testing.T, w *reportWorld, until float64) {
		t.Helper()
		for _, s := range w.samples {
			stamp, err := time.Parse(time.RFC3339Nano, s["time"].(string))
			if err != nil {
				t.Fatal(err)
			}
			if offset := stamp.Sub(reportT0).Seconds(); offset >= end && offset <= end+until {
				s["metrics"] = strings.Replace(s["metrics"].(string), "envoy_dispatch_ci_intake_lag_messages 0", "envoy_dispatch_ci_intake_lag_messages 7", 1)
				s["metrics"] = strings.Replace(s["metrics"].(string), "envoy_dispatch_ci_intake_lag_messages 5", "envoy_dispatch_ci_intake_lag_messages 7", 1)
			}
		}
	}
	caught := func(t *testing.T, w *reportWorld, s float64) map[string]any {
		t.Helper()
		sample := w.sample(t, "1x-after", s)
		sample["metrics"] = strings.Replace(sample["metrics"].(string), "envoy_dispatch_ci_intake_lag_messages 7", "envoy_dispatch_ci_intake_lag_messages 0", 1)
		return sample
	}
	for _, row := range []struct {
		name    string
		edit    func(t *testing.T, w *reportWorld)
		code    int
		verdict any
		seconds any
	}{
		{"a bound sample with nothing pending", func(t *testing.T, w *reportWorld) {
			lagUntil(t, w, 600)
			caught(t, w, 260)
		}, 0, "PASS", 60.0},
		{"the hold lost with work pending, then a bound catch-up", func(t *testing.T, w *reportWorld) {
			lagUntil(t, w, 600)
			lost := caught(t, w, 210)
			lost["metrics"] = strings.Replace(lost["metrics"].(string), "envoy_dispatch_ci_intake_bound 1", "envoy_dispatch_ci_intake_bound 0", 1)
			lost["consumer"].(map[string]any)["num_pending"] = 5
			caught(t, w, 260)
		}, 0, "PASS", 60.0},
		{"nothing pending but acknowledgements awaited, then a bound catch-up", func(t *testing.T, w *reportWorld) {
			lagUntil(t, w, 600)
			acking := caught(t, w, 210)
			acking["consumer"].(map[string]any)["num_ack_pending"] = 3
			caught(t, w, 260)
		}, 0, "PASS", 60.0},
		{"the only zero-lag sample is the lost hold", func(t *testing.T, w *reportWorld) {
			lagUntil(t, w, 600)
			lost := caught(t, w, 210)
			lost["metrics"] = strings.Replace(lost["metrics"].(string), "envoy_dispatch_ci_intake_bound 1", "envoy_dispatch_ci_intake_bound 0", 1)
			lost["consumer"].(map[string]any)["num_pending"] = 5
		}, 1, "FAIL", nil},
		{"a sample in the window with no bound gauge", func(t *testing.T, w *reportWorld) {
			lagUntil(t, w, 600)
			missing := w.sample(t, "1x-after", 210)
			missing["metrics"] = strings.Replace(missing["metrics"].(string), "\nenvoy_dispatch_ci_intake_bound 1", "", 1)
			caught(t, w, 260)
		}, 2, nil, nil},
		{"a sample in the window with no pending count", func(t *testing.T, w *reportWorld) {
			lagUntil(t, w, 600)
			delete(w.sample(t, "1x-after", 210)["consumer"].(map[string]any), "num_pending")
			caught(t, w, 260)
		}, 2, nil, nil},
		{"a sample in the window with no acknowledgement-pending count", func(t *testing.T, w *reportWorld) {
			lagUntil(t, w, 600)
			delete(w.sample(t, "1x-after", 210)["consumer"].(map[string]any), "num_ack_pending")
			caught(t, w, 260)
		}, 2, nil, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := newReportWorld()
			row.edit(t, w)
			code, printed, written := w.run(t)
			var verdict, seconds any
			if written != nil {
				verdict = written["verdicts"].(map[string]any)["lag_zero_within_10m_of_10x"]
				seconds = written["peak_catchup_seconds"]
			}
			if code != row.code || (row.code != 2 && (verdict != row.verdict || fmt.Sprint(seconds) != fmt.Sprint(row.seconds))) {
				t.Fatalf("exit %d, verdict %v, catch-up %v; want exit %d, %v and %v:\n%s", code, verdict, seconds, row.code, row.verdict, row.seconds, printed)
			}
		})
	}
}
