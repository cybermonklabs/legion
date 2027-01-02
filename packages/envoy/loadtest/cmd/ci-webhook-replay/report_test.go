package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var reportT0 = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

type reportWorld struct {
	samples []map[string]any
	marks   [][3]string
	backlog map[string]any
	limit   int64
	heads   map[string]int
	views   []string
}

var reportRuns = []string{"1x", "10x", "1x-after", "offline", "live"}

func viewLine(number int, s float64) string { return fmt.Sprintf("%d\t%s", number, at(s)) }

func at(s float64) string {
	return reportT0.Add(time.Duration(s * float64(time.Second))).Format("2006-01-02T15:04:05.000000000Z")
}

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

func waitsText(under, total float64) string {
	return fmt.Sprintf("\nenvoy_dispatch_ci_intake_view_wait_seconds_bucket{le=\"10\"} %g\nenvoy_dispatch_ci_intake_view_wait_seconds_bucket{le=\"+Inf\"} %g", under, total)
}

func notedText(heads int, oldest float64) string {
	return fmt.Sprintf("\nenvoy_dispatch_ci_intake_noted_heads %d\nenvoy_dispatch_ci_intake_oldest_noted_head_seconds %g", heads, oldest)
}

func newReportWorld() *reportWorld {
	w := &reportWorld{heads: map[string]int{"1x": 100, "10x": 100, "1x-after": 100, "offline": 60, "live": 40}, limit: 1 << 30, backlog: map[string]any{"messages": 50, "by_kind": map[string]int{"check_run": 50}, "last_sequence": 500}}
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
				"metrics":  metricsText(10*n, n/10, 9*n, 10*n, lag, lag) + waitsText(6*s/10, 7*s/10) + notedText(0, 0),
				"consumer": map[string]any{"num_pending": 0, "num_ack_pending": 0, "ack_floor": map[string]any{"stream_seq": int(400 + s/3)}},
				"stream":   map[string]any{"bytes": 1000, "last_seq": int(400 + s/3)},
				"live":     nil,
			}
			if phase == "live" {
				sample["live"] = map[string]any{"count": 120, "pending": 3, "oldest_seconds": 30}
			}
			w.samples = append(w.samples, sample)
		}
	}
	w.marks = append(w.marks, [3]string{"rebind", "start", at(300)})
	first := 0
	for i, run := range reportRuns {
		for head := range w.heads[run] {
			w.views = append(w.views, viewLine(first+head+1, float64(min(i, 3)*100+50)))
		}
		first += w.heads[run]
	}
	return w
}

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
	var heads strings.Builder
	first := 0
	for _, run := range reportRuns {
		if sent, ok := w.heads[run]; ok {
			fmt.Fprintf(&heads, "%s\t%d\t%d\t%d\n", run, first, sent, sent)
			first += sent
		}
	}
	out := filepath.Join(dir, "report.json")
	var printed strings.Builder
	code := report([]string{"-samples", write("samples.jsonl", samples.String()), "-phases", write("phases.tsv", marks.String()),
		"-backlog", write("backlog.json", string(backlog)), "-stream-max-bytes", fmt.Sprint(w.limit), "-heads", write("heads.tsv", heads.String()),
		"-views", write("views.tsv", strings.Join(w.views, "\n")+"\n"), "-ordinary-per-second", "2",
		"-round-trips", write("round-trips.jsonl", `{"when":"start","added_ms":0.8}`+"\n"+`{"when":"end","added_ms":0.7}`+"\n"), "-out", out}, &printed)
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
	for _, name := range []string{caughtUpVerdict, "rebind_drained_within_1h", "rebind_live_lag_under_10m", "window_views_in_each_phase"} {
		if verdicts[name] != "PASS" {
			t.Errorf("%s reads %v, want PASS", name, verdicts[name])
		}
	}
	curve := written["lag_curve"].([]any)
	if got := len(curve); got != 44 {
		t.Errorf("the lag curve holds %d points, want every sample's 44", got)
	}
	live, _ := curve[len(curve)-1].(map[string]any)["live"].(map[string]any)
	if live["count"] != float64(120) || live["pending"] != float64(3) || live["oldest_seconds"] != float64(30) {
		t.Errorf("the last point's live snapshot is %v, want count 120, pending 3 and oldest_seconds 30", live)
	}
}

// The report shows how far the views of the heads fell behind, how many were written for the heads that
// each phase sent, how many waited more than 10 s, and the round trips that the run had.
func TestTheReportShowsTheNotedHeadsAndTheRoundTrips(t *testing.T) {
	t.Parallel()
	w := newReportWorld()
	for i, s := range w.samples {
		heads := 0
		if s["phase"] == "10x" {
			heads = 78 + 2*i
		}
		s["metrics"] = strings.Replace(s["metrics"].(string), notedText(0, 0), notedText(heads, float64(heads)/100), 1)
	}
	last := w.samples[len(w.samples)-1]
	last["metrics"] = strings.Replace(last["metrics"].(string), "noted_heads 0", "noted_heads 2", 1)
	code, printed, written := w.run(t)
	if code != 0 {
		t.Fatalf("a healthy run with noted heads exits %d:\n%s", code, printed)
	}
	want := `{"end":{"heads":2,"oldest_seconds":0},"peak":{"heads":120,"oldest_seconds":1.2}}`
	if got, err := json.Marshal(written["noted_heads"]); err != nil || string(got) != want {
		t.Errorf("the noted heads read %s, %v; want %s", got, err, want)
	}
	phase := written["phases"].(map[string]any)["10x"].(map[string]any)
	if got, err := json.Marshal(phase["view_waits"]); err != nil || string(got) != `{"counted":70,"noted":90,"over_10s":10}` {
		t.Errorf("the 10x phase's waits read %s, %v; want 90 noted, 70 counted and 10 over 10 s", got, err)
	}
	if phase["heads_sent"] != 100.0 || phase["least_views"] != 70.0 || phase["views_written"] != 100.0 {
		t.Errorf("the 10x phase reads %v heads sent, at least %v views and %v written, want 100, 70 and 100", phase["heads_sent"], phase["least_views"], phase["views_written"])
	}
	var added []any
	for _, one := range written["round_trips"].([]any) {
		added = append(added, one.(map[string]any)["when"], one.(map[string]any)["added_ms"])
	}
	if want := []any{"start", 0.8, "end", 0.7}; !slices.Equal(added, want) {
		t.Errorf("the round trips read %v, want %v", added, want)
	}
}

// A run in which a phase wrote far fewer merge window views than it sent heads fails, and so does one
// whose intake has no such metric, for it did not measure what the views cost.
func TestAPhaseWithTooFewViewsOfTheMergeWindowFails(t *testing.T) {
	t.Parallel()
	const waits, noted = "\nenvoy_dispatch_ci_intake_view_wait_seconds_bucket", "\nenvoy_dispatch_ci_intake_noted_heads"
	replaced := func(text, metric, with string) string {
		before, after, _ := strings.Cut(text, metric)
		if metric == noted {
			return before + with
		}
		_, after, _ = strings.Cut(after, noted)
		return before + with + noted + after
	}
	for name, row := range map[string]struct {
		phases []string
		metric string
		with   func(n int) string
	}{
		"the waits are absent":       {[]string{"10x"}, waits, func(int) string { return "" }},
		"no head was noted":          {[]string{"1x-after"}, waits, func(int) string { return waitsText(5, 5) }},
		"69 views for 100 heads":     {[]string{"live"}, waits, func(n int) string { return waitsText(6.9*float64(n), 6.9*float64(n)) }},
		"the noted heads are absent": {[]string{"1x", "10x", "1x-after", "live"}, noted, func(int) string { return "" }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, n := newReportWorld(), 0
			for _, s := range w.samples {
				if slices.Contains(row.phases, s["phase"].(string)) {
					s["metrics"] = replaced(s["metrics"].(string), row.metric, row.with(n))
					n++
				}
			}
			code, printed, written := w.run(t)
			if code != 1 {
				t.Fatalf("the run exits %d, want 1:\n%s", code, printed)
			}
			for verdict, got := range written["verdicts"].(map[string]any) {
				want := "PASS"
				if verdict == "window_views_in_each_phase" {
					want = "FAIL"
				}
				if got != want {
					t.Errorf("%s reads %v, want %s", verdict, got, want)
				}
			}
		})
	}
}

// The ended waits say how many views a phase wrote only while each of them ended with a view, so a
// phase also needs the views themselves, each last written before the phase ended.
func TestAPhaseNeedsItsViewsWrittenBeforeItEnds(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		from, to int
		written  float64
		want     string
	}{
		"30 views are older than the phase":                  {101, 130, 0, "PASS"},
		"31 views are older than the phase":                  {101, 131, 0, "FAIL"},
		"31 views were written after the phase":              {101, 131, 201, "FAIL"},
		"31 views of the offline hour are from its own time": {301, 331, 299, "FAIL"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newReportWorld()
			for number := row.from; number <= row.to; number++ {
				w.views[number-1] = viewLine(number, row.written)
			}
			_, printed, written := w.run(t)
			if written == nil || written["verdicts"].(map[string]any)["window_views_in_each_phase"] != row.want {
				t.Fatalf("the verdict on the views is not %s:\n%s", row.want, printed)
			}
		})
	}
}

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
		{"no count of the offline hour's heads", func(t *testing.T, w *reportWorld) { delete(w.heads, "offline") }, "how many heads the run offline sends"},
		{"a view without the time of its write", func(t *testing.T, w *reportWorld) { w.views[0] = "1" }, "is no pull request's number with the time of its view"},
		{"no last sequence of the stream after the 10x phase", func(t *testing.T, w *reportWorld) {
			delete(w.sample(t, "10x", 200)["stream"].(map[string]any), "last_seq")
		}, "does not hold the stream's last sequence"},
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

func TestTheCatchUpBoundaryIsTenMinutesAfterTheTenXEnd(t *testing.T) {
	for _, row := range []struct {
		name     string
		caughtAt float64
		want     string
		seconds  any
	}{
		{"the third sample at the boundary", 580, "PASS", 580.0},
		{"the third sample after the boundary", 590, "FAIL", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := newReportWorld()
			end := 200.0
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
			for _, extra := range []float64{end + 580, end + 590, end + 600, end + 610} {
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
			verdict := written["verdicts"].(map[string]any)[caughtUpVerdict]
			if verdict != row.want || fmt.Sprint(written["peak_catchup_seconds"]) != fmt.Sprint(row.seconds) {
				t.Fatalf("exit %d, verdict %v, catch-up %v; want %s and %v:\n%s", code, verdict, written["peak_catchup_seconds"], row.want, row.seconds, printed)
			}
		})
	}
}

func TestTheCatchUpCountsOnlyBoundSamplesInARowWithTheTenXEventsWritten(t *testing.T) {
	const end = 200.0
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
	threeInARow := func(t *testing.T, w *reportWorld) {
		t.Helper()
		for _, s := range []float64{260, 270, 280} {
			caught(t, w, s)
		}
	}
	for _, row := range []struct {
		name    string
		edit    func(t *testing.T, w *reportWorld)
		code    int
		verdict any
		seconds any
		most    any
	}{
		{"three bound samples in a row with nothing pending", func(t *testing.T, w *reportWorld) {
			lagUntil(t, w, 600)
			threeInARow(t, w)
		}, 0, "PASS", 60.0, 0.0},
		{"one second of ordinary events waits", func(t *testing.T, w *reportWorld) {
			lagUntil(t, w, 600)
			threeInARow(t, w)
			waiting := w.sample(t, "1x-after", 270)
			waiting["metrics"] = strings.Replace(waiting["metrics"].(string), "envoy_dispatch_ci_intake_lag_messages 0", "envoy_dispatch_ci_intake_lag_messages 2", 1)
			waiting["consumer"].(map[string]any)["num_pending"] = 1
			waiting["consumer"].(map[string]any)["num_ack_pending"] = 1
		}, 0, "PASS", 60.0, 2.0},
		{"only two samples in a row", func(t *testing.T, w *reportWorld) {
			lagUntil(t, w, 600)
			for _, s := range []float64{210, 220, 240, 250} {
				caught(t, w, s)
			}
		}, 1, "FAIL", nil, nil},
		{"nothing pending and an event of the 10x phase not acknowledged", func(t *testing.T, w *reportWorld) {
			lagUntil(t, w, 600)
			threeInARow(t, w)
			for _, s := range w.samples {
				if s["phase"] == "1x-after" {
					s["consumer"].(map[string]any)["ack_floor"] = map[string]any{"stream_seq": 465}
				}
			}
		}, 1, "FAIL", nil, nil},
		{"the hold lost, then a bound catch-up", func(t *testing.T, w *reportWorld) {
			lagUntil(t, w, 600)
			for _, s := range []float64{210, 220, 230} {
				lost := caught(t, w, s)
				lost["metrics"] = strings.Replace(lost["metrics"].(string), "envoy_dispatch_ci_intake_bound 1", "envoy_dispatch_ci_intake_bound 0", 1)
			}
			threeInARow(t, w)
		}, 0, "PASS", 60.0, 0.0},
		{"nothing pending but acknowledgements awaited, then a bound catch-up", func(t *testing.T, w *reportWorld) {
			lagUntil(t, w, 600)
			for _, s := range []float64{210, 220, 230} {
				caught(t, w, s)["consumer"].(map[string]any)["num_ack_pending"] = 3
			}
			threeInARow(t, w)
		}, 0, "PASS", 60.0, 0.0},
		{"the only samples without a lag are the lost hold", func(t *testing.T, w *reportWorld) {
			lagUntil(t, w, 600)
			for _, s := range []float64{210, 220, 230} {
				lost := caught(t, w, s)
				lost["metrics"] = strings.Replace(lost["metrics"].(string), "envoy_dispatch_ci_intake_bound 1", "envoy_dispatch_ci_intake_bound 0", 1)
				lost["consumer"].(map[string]any)["num_pending"] = 5
			}
		}, 1, "FAIL", nil, nil},
		{"a sample in the window with no bound gauge", func(t *testing.T, w *reportWorld) {
			lagUntil(t, w, 600)
			missing := w.sample(t, "1x-after", 210)
			missing["metrics"] = strings.Replace(missing["metrics"].(string), "\nenvoy_dispatch_ci_intake_bound 1", "", 1)
			threeInARow(t, w)
		}, 2, nil, nil, nil},
		{"a sample in the window with no pending count", func(t *testing.T, w *reportWorld) {
			lagUntil(t, w, 600)
			delete(w.sample(t, "1x-after", 210)["consumer"].(map[string]any), "num_pending")
			threeInARow(t, w)
		}, 2, nil, nil, nil},
		{"a sample in the window with no acknowledgement-pending count", func(t *testing.T, w *reportWorld) {
			lagUntil(t, w, 600)
			delete(w.sample(t, "1x-after", 210)["consumer"].(map[string]any), "num_ack_pending")
			threeInARow(t, w)
		}, 2, nil, nil, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := newReportWorld()
			row.edit(t, w)
			code, printed, written := w.run(t)
			var verdict, seconds, most any
			if written != nil {
				verdict = written["verdicts"].(map[string]any)[caughtUpVerdict]
				seconds, most = written["peak_catchup_seconds"], written["most_waiting_after_catchup"]
			}
			if code != row.code || (row.code != 2 && (verdict != row.verdict || fmt.Sprint(seconds) != fmt.Sprint(row.seconds) || most != row.most)) {
				t.Fatalf("exit %d, verdict %v, catch-up %v, most waiting %v; want exit %d, %v, %v and %v:\n%s", code, verdict, seconds, most, row.code, row.verdict, row.seconds, row.most, printed)
			}
		})
	}
}
