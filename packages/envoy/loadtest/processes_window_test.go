package main

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const prioritiesHistogram = "envoy_dispatch_priorities_request_duration_seconds"

const prioritiesOverTheHour = `
{unmeasured: [.[] | select(.unmeasured) | .pod],
 hour: ([.[] | select(.unmeasured | not) | (.readings.before_window.series // {}) as $from
    | (.readings.newest.series + .readings.final.series) | to_entries[]
    | {value: (.value - ($from[.key] // 0))} + (.key | capture("^envoy_dispatch_priorities_request_duration_seconds_(?<part>bucket|sum|count)\\{api=\"(?<api>[^\"]*)\",code=\"(?<code>[^\"]*)\",form=\"(?<form>[^\"]*)\"(,le=\"(?<le>[^\"]*)\")?\\}$"))]
  | group_by([.api, .form, .code])
  | map({api: .[0].api, form: .[0].form, code: .[0].code,
      count: (map(select(.part == "count").value) | add),
      sum: (map(select(.part == "sum").value) | add),
      buckets: (map(select(.part == "bucket")) | group_by(.le) | map({key: .[0].le, value: (map(.value) | add)}) | from_entries)}))}`

type windowPod struct {
	podEntry
	scrapes []processScrape
	log     string
}

type prioritiesServer map[string]float64

func (s prioritiesServer) serve(api, form, code string, latencies ...float64) {
	histObs(s, prioritiesHistogram, map[string]string{"api": api, "form": form, "code": code}, latencies...)
}

func windowTick(i int) time.Time {
	return winStart.Add(time.Duration(i)*judgeScrapeInterval - time.Second)
}

func (s prioritiesServer) scrapes(from, to int) []processScrape {
	var out []processScrape
	for i := from; i <= to; i++ {
		s.serve("v1", "full", "2xx", 0.25)
		s.serve("v2", "summary", "2xx", 0.125, 2)
		if i%7 == 0 {
			s.serve("v2", "full", "5xx", 8)
		}
		out = append(out, processScrape{At: windowTick(i), CompletedAt: windowTick(i).Add(time.Second / 4), Series: maps.Clone(s)})
	}
	return out
}

func (s prioritiesServer) finalLog(at time.Time) string {
	stamp := at.Format(time.RFC3339Nano)
	var b strings.Builder
	for _, key := range sortedKeys(s) {
		fmt.Fprintf(&b, "time=%s level=INFO msg=%q\n", stamp, finalMetricsLinePrefix+key+" "+strconv.FormatFloat(s[key], 'g', -1, 64))
	}
	fmt.Fprintf(&b, "time=%s level=INFO msg=%q lines=%d complete=true\n", stamp, finalMetricsEndMessage, len(s))
	return b.String()
}

func processesWindowStep(t *testing.T, pods []windowPod) string {
	t.Helper()
	step := judgeInputFixture(t)
	s := newProcessScraper(nil, nil, metaWindow(filepath.Join(step, "meta.json")))
	for _, pod := range pods {
		if len(pod.scrapes) > 0 && !s.seen[pod.Address] {
			s.seen[pod.Address], s.order = true, append(s.order, pod.Address)
		}
		for _, scrape := range pod.scrapes {
			s.record(pod.Address, scrape)
		}
	}
	writeWindowPods(t, step, s, pods)
	if err := runJudgeInput([]string{"-step", step}); err != nil {
		t.Fatalf("judge-input: %v", err)
	}
	return step
}

func writeWindowPods(t *testing.T, step string, s *processScraper, pods []windowPod) {
	t.Helper()
	var entries []podEntry
	for _, pod := range pods {
		entries = append(entries, pod.podEntry)
		if pod.FinalLog == "" {
			continue
		}
		if err := os.WriteFile(filepath.Join(step, pod.FinalLog), []byte(pod.log), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.writeRecords(filepath.Join(step, judgeProcessesFile), entries); err != nil {
		t.Fatal(err)
	}
}

func openProcessesWindow(t *testing.T, step string) io.Reader {
	t.Helper()
	f, err := os.Open(filepath.Join(step, processesWindowFile))
	if err != nil {
		t.Fatalf("judge-input wrote no %s: %v", processesWindowFile, err)
	}
	t.Cleanup(func() { _ = f.Close() })
	text, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func processesWindowRecords(t *testing.T, step string) []processWindowRecord {
	t.Helper()
	var records []processWindowRecord
	for dec := json.NewDecoder(openProcessesWindow(t, step)); ; {
		var rec processWindowRecord
		if err := dec.Decode(&rec); errors.Is(err, io.EOF) {
			return records
		} else if err != nil {
			t.Fatal(err)
		}
		records = append(records, rec)
	}
}

const (
	lastWindowTick  = 360
	newestTick      = 375
	restartTick     = 120
	replacementTick = 240
)

func windowPods() []windowPod {
	stopped := winStart.Add(32 * time.Minute)
	hourBefore := winStart.Add(-time.Hour)

	steady := prioritiesServer{}
	steadyScrapes := steady.scrapes(-4, newestTick)
	steady.serve("v1", "full", "2xx", 0.5, 0.5, 4)

	restarted := append(prioritiesServer{}.scrapes(-4, restartTick-1), prioritiesServer{}.scrapes(restartTick, newestTick)...)

	killed := prioritiesServer{}
	killedScrapes := killed.scrapes(-4, replacementTick-1)
	killed.serve("v2", "summary", "2xx", 0.125, 0.125)

	replacement := prioritiesServer{}
	replacementScrapes := replacement.scrapes(replacementTick+1, newestTick)
	replacement.serve("v2", "full", "5xx", 16)

	late := prioritiesServer{}.scrapes(-4, newestTick)
	for i := range late {
		if late[i].At.Before(winStart.Add(time.Minute)) {
			late[i].Series = nil
		}
	}

	return []windowPod{
		{podEntry{Pod: "steady", Address: "10.0.0.1:8766", StartTime: hourBefore, FinalLog: "final-metrics-steady.log"}, steadyScrapes, steady.finalLog(stopped)},
		{podEntry{Pod: "restarted", Address: "10.0.0.2:8766", StartTime: windowTick(restartTick).Add(-time.Second), FinalLog: "final-metrics-restarted.log"},
			restarted, "time=2026-12-01T11:59:00Z level=INFO msg=\"dispatch: serving\"\n"},
		{podEntry{Pod: "killed", Address: "10.0.0.3:8766", Ended: true, FinalLog: "final-metrics-killed.log"}, killedScrapes, killed.finalLog(windowTick(replacementTick))},
		{podEntry{Pod: "replacement", Address: "10.0.0.4:8766", StartTime: windowTick(replacementTick + 1).Add(-time.Second), FinalLog: "final-metrics-replacement.log"},
			replacementScrapes, replacement.finalLog(stopped)},
		{podEntry{Pod: "late", Address: "10.0.0.5:8766", StartTime: hourBefore}, late, ""},
		{podEntry{Pod: "never", Address: "10.0.0.6:8766", Ended: true}, nil, ""},
	}
}

func TestJQTakesTheWholeScrapesDifferenceFromTheProcessesWindow(t *testing.T) {
	t.Parallel()
	pods := windowPods()
	cmd := exec.Command("jq", "-s", prioritiesOverTheHour)
	cmd.Stdin = openProcessesWindow(t, processesWindowStep(t, pods))
	text, err := cmd.Output()
	if err != nil {
		t.Fatalf("jq: %v", err)
	}
	var got struct {
		Unmeasured []string `json:"unmeasured"`
		Hour       []struct {
			API     string             `json:"api"`
			Form    string             `json:"form"`
			Code    string             `json:"code"`
			Count   float64            `json:"count"`
			Sum     float64            `json:"sum"`
			Buckets map[string]float64 `json:"buckets"`
		} `json:"hour"`
	}
	if err := json.Unmarshal(text, &got); err != nil {
		t.Fatalf("jq answered %s: %v", text, err)
	}
	if !slices.Equal(got.Unmeasured, []string{"late", "never"}) {
		t.Errorf("jq names the processes %v as unmeasured, want late and never", got.Unmeasured)
	}

	whole := newProcessScraper(nil, nil, nil)
	for _, pod := range pods {
		if len(pod.scrapes) > 0 {
			whole.seen[pod.Address], whole.order, whole.scrapes[pod.Address] = true, append(whole.order, pod.Address), pod.scrapes
		}
	}
	wholeStep := t.TempDir()
	writeWindowPods(t, wholeStep, whole, pods)
	procs, err := readEnvoyProcesses(wholeStep)
	if err != nil {
		t.Fatal(err)
	}
	delta := sampleWindow(winStart, winStart.Add(30*time.Minute), procs, judgeScrapeInterval).Delta
	if len(got.Hour) != 3 {
		t.Fatalf("jq answered %d histograms, want the 3 served: %s", len(got.Hour), text)
	}
	for _, h := range got.Hour {
		want := aggregateHistogram(delta, prioritiesHistogram, func(l map[string]string) bool {
			return l["api"] == h.API && l["form"] == h.Form && l["code"] == h.Code
		})
		buckets := map[string]float64{}
		for _, b := range want.Buckets {
			buckets[leStr(b.le)] = b.count
		}
		if want.Count == 0 || h.Count != want.Count || h.Sum != want.Sum || !maps.Equal(h.Buckets, buckets) {
			t.Errorf("jq gives %s %s %s count %g, sum %g and buckets %v; the whole scrapes give %g, %g and %v",
				h.API, h.Form, h.Code, h.Count, h.Sum, h.Buckets, want.Count, want.Sum, buckets)
		}
	}
}

func TestTheProcessesWindowNamesEachReadingAndEachOneItLacks(t *testing.T) {
	t.Parallel()
	pods := windowPods()
	records := processesWindowRecords(t, processesWindowStep(t, pods))
	stopped := winStart.Add(32 * time.Minute)
	wants := []struct {
		pod        string
		process    int
		scrapes    map[string]int
		final      time.Time
		missing    []string
		unmeasured bool
	}{
		{pod: "steady", process: 1, scrapes: map[string]int{readingBeforeWindow: 0, readingWindowEnd: lastWindowTick, readingNewest: newestTick}, final: stopped},
		{pod: "restarted", process: 1, scrapes: map[string]int{readingBeforeWindow: 0, readingWindowEnd: restartTick - 1, readingNewest: restartTick - 1},
			missing: []string{readingFinal}},
		{pod: "restarted", process: 2, scrapes: map[string]int{readingAfterReset: restartTick, readingWindowEnd: lastWindowTick, readingNewest: newestTick},
			missing: []string{readingBeforeWindow, readingFinal}},
		{pod: "killed", process: 1, scrapes: map[string]int{readingBeforeWindow: 0, readingWindowEnd: replacementTick - 1, readingNewest: replacementTick - 1},
			final: windowTick(replacementTick)},
		{pod: "replacement", process: 1, scrapes: map[string]int{readingWindowEnd: lastWindowTick, readingNewest: newestTick}, final: stopped,
			missing: []string{readingBeforeWindow}},
		{pod: "late", process: 1, scrapes: map[string]int{readingWindowEnd: lastWindowTick, readingNewest: newestTick},
			missing: []string{readingBeforeWindow, readingFinal}, unmeasured: true},
		{pod: "never", process: 1, missing: []string{readingBeforeWindow, readingWindowEnd, readingNewest, readingFinal}, unmeasured: true},
	}
	if len(records) != len(wants) {
		t.Fatalf("the file holds %d processes, want %d", len(records), len(wants))
	}
	for i, want := range wants {
		rec := records[i]
		if rec.Pod != want.pod || rec.Process != want.process || (rec.Unmeasured != "") != want.unmeasured {
			t.Errorf("record %d is %s's process %d, unmeasured %q; want %s's %d, unmeasured %t", i, rec.Pod, rec.Process, rec.Unmeasured, want.pod, want.process, want.unmeasured)
			continue
		}
		served := pods[slices.IndexFunc(pods, func(p windowPod) bool { return p.Pod == want.pod })].scrapes
		held := map[string]time.Time{}
		for name, reading := range rec.Readings {
			held[name] = reading.At
			if name == readingFinal {
				continue
			}
			at := slices.IndexFunc(served, func(s processScrape) bool { return s.At.Equal(reading.At) })
			if at < 0 || !maps.Equal(reading.Series, served[at].Series) || !reading.CompletedAt.Equal(served[at].CompletedAt) {
				t.Errorf("%s's process %d: %s at %s is not the pod's whole scrape at that time", want.pod, want.process, name, reading.At)
			}
		}
		times := map[string]time.Time{}
		for name, tick := range want.scrapes {
			times[name] = windowTick(tick)
		}
		if !want.final.IsZero() {
			times[readingFinal] = want.final
		}
		if !maps.EqualFunc(held, times, time.Time.Equal) {
			t.Errorf("%s's process %d holds the readings %v, want %v", want.pod, want.process, held, times)
		}
		slices.Sort(want.missing)
		if lacks := sortedKeys(rec.Missing); !slices.Equal(lacks, want.missing) {
			t.Errorf("%s's process %d names %v as missing, want %v", want.pod, want.process, lacks, want.missing)
		}
	}
}

func TestAFinalLogWrittenBeforeTheResetIsTheEndedProcesssReading(t *testing.T) {
	t.Parallel()
	first := prioritiesServer{}
	scrapes := first.scrapes(-4, restartTick-1)
	first.serve("v1", "full", "2xx", 0.5)
	stopped := windowTick(restartTick).Add(-3 * time.Second)
	records := processesWindowRecords(t, processesWindowStep(t, []windowPod{{
		podEntry{Pod: "rolled", Address: "10.0.0.1:8766", StartTime: stopped.Add(time.Second), FinalLog: "final-metrics-rolled.log"},
		append(scrapes, prioritiesServer{}.scrapes(restartTick, newestTick)...), first.finalLog(stopped),
	}}))
	if len(records) != 2 {
		t.Fatalf("the file holds %d processes, want 2", len(records))
	}
	if final := records[0].Readings[readingFinal]; !final.At.Equal(stopped) || !maps.Equal(final.Series, first) {
		t.Errorf("the ended process's final reading is at %s with %d series, want its log's at %s with %d", final.At, len(final.Series), stopped, len(first))
	}
	if _, held := records[1].Readings[readingFinal]; held || records[1].Missing[readingFinal] == "" {
		t.Errorf("the process after the reset holds the earlier one's final metrics: %t, and says %q", held, records[1].Missing[readingFinal])
	}
}

func TestAScrapeCutToItsCountsIsNamedAsMissing(t *testing.T) {
	t.Parallel()
	const addr = "10.0.0.1:8766"
	busier := prioritiesServer{}
	busier.serve("v1", "full", "2xx", slices.Repeat([]float64{0.25}, 100)...)
	records := processesWindowRecords(t, processesWindowStep(t, []windowPod{
		{podEntry{Pod: "gone", Address: addr, StartTime: winStart.Add(-time.Hour), Ended: true}, prioritiesServer{}.scrapes(-4, 3), ""},
		{podEntry{Pod: "busier", Address: addr, StartTime: windowTick(4).Add(-time.Second)}, busier.scrapes(4, 6), ""},
	}))
	if len(records) != 2 || records[0].Pod != "gone" {
		t.Fatalf("the file holds %d processes, want gone's and busier's", len(records))
	}
	if newest, held := records[0].Readings[readingNewest]; held || records[0].Missing[readingNewest] == "" || records[0].Unmeasured == "" {
		t.Errorf("gone's newest scrape, cut to its counts, is given with %d series; missing %q, unmeasured %q",
			len(newest.Series), records[0].Missing[readingNewest], records[0].Unmeasured)
	}
}
