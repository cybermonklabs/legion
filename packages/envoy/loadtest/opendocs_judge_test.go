package main

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
)

// openDocsJudgeTestStart is the drive's first dial in the judge's own run series.
var openDocsJudgeTestStart = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

// openDocsJudgeTestDay is the start of the judge's own day series, a production-shaped hour.
var openDocsJudgeTestDay = time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC)

// openDocsJudgeTestLimit is each process's limit in the run series, and openDocsJudgeTestWS its
// working set at each reading (20% of it).
const (
	openDocsJudgeTestLimit = 10_000_000_000
	openDocsJudgeTestWS    = 2_000_000_000
	// openDocsJudgeTestDayLimit is production's limit of each pod, 21 GiB.
	openDocsJudgeTestDayLimit = 22548578304
)

// openDocsJudgeTestAt is the time sec seconds after openDocsJudgeTestStart in series.json's form.
func openDocsJudgeTestAt(sec int) string {
	return openDocsJudgeTestStart.Add(time.Duration(sec) * time.Second).Format(time.RFC3339Nano)
}

// openDocsJudgeTestDayAt is the time d after openDocsJudgeTestDay in series.json's form.
func openDocsJudgeTestDayAt(d time.Duration) string {
	return openDocsJudgeTestDay.Add(d).Format(time.RFC3339Nano)
}

// openDocsJudgeTestProcess is a process of the run series that runs to the run's end: its samples
// from 13 s before the first dial to 118 s after it, its readings each 15 s from the first dial to
// 120 s after it, each of openDocsJudgeTestWS bytes of openDocsJudgeTestLimit.
func openDocsJudgeTestProcess(name string) openDocsProcessSeries {
	p := openDocsProcessSeries{Name: name, First: openDocsJudgeTestAt(-13), Last: openDocsJudgeTestAt(118), Ended: openDocsEndedRunning}
	for sec := 0; sec <= 120; sec += 15 {
		p.Readings = append(p.Readings, openDocsMemoryReading{
			At: openDocsJudgeTestAt(sec), WorkingSet: new(int64(openDocsJudgeTestWS)), Limit: new(int64(openDocsJudgeTestLimit)),
		})
	}
	return p
}

// openDocsJudgeTestRunSeries is a run series that passes every clause: a target of 20 documents,
// a 30 s warm-up from the first dial (s) and a measured window from s+30 to s+120; the drive's
// count is 5 at s, 12 at s+15 and 20 at each reading from s+30, every document's 3 more; one
// process of each name (dispatch-pod-a when none is given).
func openDocsJudgeTestRunSeries(names ...string) openDocsSeries {
	s := openDocsSeries{
		Schema: openDocsSeriesSchema, Kind: openDocsKindRun, Source: "test",
		CadenceS: openDocsSeriesCadence{Memory: 15, Documents: 15}, Target: 20,
		Measured: openDocsSeriesWindow{From: openDocsJudgeTestAt(30), To: openDocsJudgeTestAt(120)},
		Drive: &openDocsSeriesDrive{
			CallerPrefix: "opendocs", SeededAt: openDocsJudgeTestAt(-60), Started: openDocsJudgeTestAt(0),
			WarmupS: 30, DurationS: 90, Sockets: 28,
		},
	}
	for sec := 0; sec <= 120; sec += 15 {
		n := 20
		switch sec {
		case 0:
			n = 5
		case 15:
			n = 12
		}
		s.Documents = append(s.Documents, openDocsDocumentReading{At: openDocsJudgeTestAt(sec), All: n + 3, Drive: new(n)})
	}
	if len(names) == 0 {
		names = []string{"dispatch-pod-a"}
	}
	for _, name := range names {
		s.Processes = append(s.Processes, openDocsJudgeTestProcess(name))
	}
	return s
}

// openDocsJudgeTestSetDrive sets the drive's count of the documents reading at s+sec.
func openDocsJudgeTestSetDrive(t *testing.T, s *openDocsSeries, sec, n int) {
	t.Helper()
	for i := range s.Documents {
		if s.Documents[i].At == openDocsJudgeTestAt(sec) {
			s.Documents[i].Drive = new(n)
			return
		}
	}
	t.Fatalf("no documents reading at %s", openDocsJudgeTestAt(sec))
}

// openDocsJudgeTestReading is the reading of process p at s+sec.
func openDocsJudgeTestReading(t *testing.T, s *openDocsSeries, p, sec int) *openDocsMemoryReading {
	t.Helper()
	for i := range s.Processes[p].Readings {
		if r := &s.Processes[p].Readings[i]; r.At == openDocsJudgeTestAt(sec) {
			return r
		}
	}
	t.Fatalf("%s has no reading at %s", s.Processes[p].Name, openDocsJudgeTestAt(sec))
	return nil
}

// openDocsJudgeTestDaySeries is a day series of one hour from 04:00 that passes every clause:
// documents each 15 s, 20 open at each reading but 35 at the day's peak, 04:45:15, which is the
// target and the measured window; memory each 60 s of two pods of production's limit:
// dispatch-pod-a from 04:00:10 to 04:30:10, which a rollout ended, 2.0 GB at each reading but 3.0 GB
// at 04:20, and dispatch-pod-b from 04:30:20 to the day's end, 2.5 GB at each reading but 2.6 GB
// at 04:46.
func openDocsJudgeTestDaySeries() openDocsSeries {
	s := openDocsSeries{
		Schema: openDocsSeriesSchema, Kind: openDocsKindDay, Source: "test",
		CadenceS: openDocsSeriesCadence{Memory: 60, Documents: 15}, Target: 35,
		Measured: openDocsSeriesWindow{From: openDocsJudgeTestDayAt(45*time.Minute + 15*time.Second), To: openDocsJudgeTestDayAt(45*time.Minute + 15*time.Second)},
	}
	for d := time.Duration(0); d < time.Hour; d += 15 * time.Second {
		n := 20
		if d == 45*time.Minute+15*time.Second {
			n = 35
		}
		s.Documents = append(s.Documents, openDocsDocumentReading{At: openDocsJudgeTestDayAt(d), All: n})
	}
	pod := func(name string, first, last time.Duration, ended string, from, to time.Duration, ws func(time.Duration) int64) openDocsProcessSeries {
		p := openDocsProcessSeries{Name: name, First: openDocsJudgeTestDayAt(first), Last: openDocsJudgeTestDayAt(last), Ended: ended}
		for d := from; d <= to; d += time.Minute {
			p.Readings = append(p.Readings, openDocsMemoryReading{
				At: openDocsJudgeTestDayAt(d), WorkingSet: new(ws(d)), Limit: new(int64(openDocsJudgeTestDayLimit)),
			})
		}
		return p
	}
	s.Processes = []openDocsProcessSeries{
		pod("dispatch-pod-a", 10*time.Second, 30*time.Minute+10*time.Second, openDocsEndedRollout, time.Minute, 31*time.Minute, func(d time.Duration) int64 {
			if d == 20*time.Minute {
				return 3_000_000_000
			}
			return 2_000_000_000
		}),
		pod("dispatch-pod-b", 30*time.Minute+20*time.Second, 59*time.Minute+50*time.Second, openDocsEndedRunning, 31*time.Minute, time.Hour, func(d time.Duration) int64 {
			if d == 46*time.Minute {
				return 2_600_000_000
			}
			return 2_500_000_000
		}),
	}
	return s
}

// openDocsJudgeTestResult is one run of open-docs-judge: what it returned and printed.
type openDocsJudgeTestResult struct {
	err   error
	out   string
	lines []string
}

// openDocsJudgeTestJudge writes s as series.json into a directory of its own and judges it with args.
func openDocsJudgeTestJudge(t *testing.T, s openDocsSeries, args ...string) openDocsJudgeTestResult {
	t.Helper()
	path := filepath.Join(t.TempDir(), "series.json")
	if err := openDocsWriteSeries(path, s); err != nil {
		t.Fatal(err)
	}
	return openDocsJudgeTestJudgeFile(path, args...)
}

// openDocsJudgeTestJudgeFile judges the series.json at path with args.
func openDocsJudgeTestJudgeFile(path string, args ...string) openDocsJudgeTestResult {
	var out bytes.Buffer
	err := openDocsJudgeRunWith(append([]string{"-series", path}, args...), &out)
	return openDocsJudgeTestResult{err: err, out: out.String(), lines: strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")}
}

// index is the number of the output's line that starts with prefix, -1 for none.
func (r openDocsJudgeTestResult) index(prefix string) int {
	return slices.IndexFunc(r.lines, func(l string) bool { return strings.HasPrefix(l, prefix) })
}

// line is the output's line that starts with prefix; the test fails when none does.
func (r openDocsJudgeTestResult) line(t *testing.T, prefix string) string {
	t.Helper()
	i := r.index(prefix)
	if i < 0 {
		t.Fatalf("no line starts with %q:\n%s", prefix, r.out)
	}
	return r.lines[i]
}

// clause checks that clause's line ends with the verdict word (ok or FAIL) and names each of names.
func (r openDocsJudgeTestResult) clause(t *testing.T, clause, word string, names ...string) string {
	t.Helper()
	line := r.line(t, clause+": ")
	if !strings.HasSuffix(line, " — "+word) {
		t.Errorf("%s is not %s:\n%s", clause, word, r.out)
	}
	for _, name := range names {
		if !strings.Contains(line, name) {
			t.Errorf("%s does not name %q: %s", clause, name, line)
		}
	}
	return line
}

// failed checks that the judge exited 1 (returned an error) and that clause's line is a FAIL
// naming each of names; it returns the line.
func (r openDocsJudgeTestResult) failed(t *testing.T, clause string, names ...string) string {
	t.Helper()
	if r.err == nil {
		t.Errorf("the judge returned no error, want exit 1 for %s:\n%s", clause, r.out)
	}
	if line := r.line(t, "verdict: "); !strings.HasPrefix(line, "verdict: FAIL (") {
		t.Errorf("verdict line %q, want a FAIL", line)
	}
	return r.clause(t, clause, "FAIL", names...)
}

// passed checks that the judge exited 0 with each of the eight clauses ok and the verdict pass.
func (r openDocsJudgeTestResult) passed(t *testing.T) {
	t.Helper()
	if r.err != nil {
		t.Errorf("the judge returned %v, want exit 0:\n%s", r.err, r.out)
	}
	for _, clause := range []string{"cadence", "processes", "limits", "readings", "memory", "drive lines", "reached", "documents"} {
		r.clause(t, clause, "ok")
	}
	if got := r.lines[len(r.lines)-1]; got != "verdict: pass" {
		t.Errorf("last line %q, want verdict: pass", got)
	}
}

// TestOpenDocsJudgeWritesEachProcesssPeak: after the clauses come the peak of documents (the
// highest reading of the judged count, the earliest of equal ones), each process's highest working
// set against its limit, and for a day each pod's working set at the peak reading, from the
// memory reading whose interval (t − 60 s, t] holds the peak: none for a pod that ended before it.
func TestOpenDocsJudgeWritesEachProcesssPeak(t *testing.T) {
	s := openDocsJudgeTestRunSeries("dispatch-pod-a", "dispatch-pod-b")
	openDocsJudgeTestReading(t, &s, 0, 45).WorkingSet = new(int64(3_000_000_000))
	openDocsJudgeTestReading(t, &s, 1, 105).WorkingSet = new(int64(7_500_000_000))
	res := openDocsJudgeTestJudge(t, s)
	res.passed(t)
	want := []string{
		"peak documents: 20 at " + openDocsJudgeTestAt(30),
		"dispatch-pod-a: peak 3000000000 of 10000000000 (30.00%) at " + openDocsJudgeTestAt(45),
		"dispatch-pod-b: peak 7500000000 of 10000000000 (75.00%) at " + openDocsJudgeTestAt(105),
		"verdict: pass",
	}
	if got := res.lines[res.index("documents: ")+1:]; !slices.Equal(got, want) {
		t.Errorf("the lines after the clauses:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	res = openDocsJudgeTestJudge(t, openDocsJudgeTestDaySeries())
	res.passed(t)
	want = []string{
		"peak documents: 35 at 2026-11-30T04:45:15Z",
		"dispatch-pod-a: peak 3000000000 of 22548578304 (13.30%) at 2026-11-30T04:20:00Z",
		"dispatch-pod-b: peak 2600000000 of 22548578304 (11.53%) at 2026-11-30T04:46:00Z",
		"dispatch-pod-b: 2600000000 at the peak reading 2026-11-30T04:45:15Z (its memory reading of 2026-11-30T04:46:00Z)",
		"verdict: pass",
	}
	if got := res.lines[res.index("documents: ")+1:]; !slices.Equal(got, want) {
		t.Errorf("the lines after the clauses of a day:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestOpenDocsJudgeNamesAProcessAtEightyPercentOfItsLimit: a working set of exactly 80% of its limit
// fails, at the first, a middle or the last reading, naming the process, the reading, the bytes,
// the limit and the share; 79.99% passes.
func TestOpenDocsJudgeNamesAProcessAtEightyPercentOfItsLimit(t *testing.T) {
	for _, sec := range []int{0, 60, 120} {
		s := openDocsJudgeTestRunSeries()
		openDocsJudgeTestReading(t, &s, 0, sec).WorkingSet = new(int64(8_000_000_000))
		res := openDocsJudgeTestJudge(t, s)
		res.failed(t, "memory", "dispatch-pod-a at "+openDocsJudgeTestAt(sec)+": 8000000000 of 10000000000 bytes (80.00%)")
		if line := res.line(t, "verdict: "); line != "verdict: FAIL (1 clause)" {
			t.Errorf("at s+%d: verdict line %q, want verdict: FAIL (1 clause)", sec, line)
		}

		s = openDocsJudgeTestRunSeries()
		openDocsJudgeTestReading(t, &s, 0, sec).WorkingSet = new(int64(7_999_000_000))
		res = openDocsJudgeTestJudge(t, s)
		res.passed(t)
		res.clause(t, "memory", "ok", "7999000000 of 10000000000 bytes (79.99%)", "dispatch-pod-a at "+openDocsJudgeTestAt(sec))
	}
}

// TestOpenDocsJudgeNamesAMissingLimit: a reading with a working set and a null limit fails, naming
// the process and its first such reading and counting its others; a limit_text of max is named as
// memory.max's max.
func TestOpenDocsJudgeNamesAMissingLimit(t *testing.T) {
	for _, c := range []struct {
		name string
		at   []int
		text string
		want string
	}{
		{"null at every reading", []int{0, 15, 30, 45, 60, 75, 90, 105, 120}, "",
			"dispatch-pod-a at " + openDocsJudgeTestAt(0) + ": limit missing, and 8 more of its readings"},
		{"null at one reading", []int{60}, "", "dispatch-pod-a at " + openDocsJudgeTestAt(60) + ": limit missing — FAIL"},
		{"memory.max is max", []int{0, 15, 30, 45, 60, 75, 90, 105, 120}, "max",
			"dispatch-pod-a at " + openDocsJudgeTestAt(0) + ": limit missing (memory.max is max), and 8 more of its readings"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := openDocsJudgeTestRunSeries()
			for _, sec := range c.at {
				r := openDocsJudgeTestReading(t, &s, 0, sec)
				r.Limit, r.LimitText = nil, c.text
			}
			openDocsJudgeTestJudge(t, s).failed(t, "limits", c.want)
		})
	}
}

// TestOpenDocsJudgeNamesAMissingReading: a reading whose working set is null inside a process's
// life fails, and so does a reading absent from the series where the cadence wants one; in a day,
// a pod with readings only inside its own life, as a rollout leaves it, passes.
func TestOpenDocsJudgeNamesAMissingReading(t *testing.T) {
	s := openDocsJudgeTestRunSeries()
	r := openDocsJudgeTestReading(t, &s, 0, 45)
	r.WorkingSet, r.Limit = nil, nil
	line := openDocsJudgeTestJudge(t, s).failed(t, "readings", "dispatch-pod-a at "+openDocsJudgeTestAt(45)+": no working set")
	if strings.Contains(line, "more") {
		t.Errorf("one missing reading counts others: %s", line)
	}

	s = openDocsJudgeTestRunSeries()
	s.Processes[0].Readings = slices.DeleteFunc(s.Processes[0].Readings, func(r openDocsMemoryReading) bool { return r.At == openDocsJudgeTestAt(75) })
	openDocsJudgeTestJudge(t, s).failed(t, "readings", "dispatch-pod-a at "+openDocsJudgeTestAt(75)+": no reading")

	res := openDocsJudgeTestJudge(t, openDocsJudgeTestDaySeries())
	res.passed(t)
	res.clause(t, "readings", "ok", "none missing")
}

// TestOpenDocsJudgeNamesReadingsMissingOfAProcessTheSnapshotsName: a Dispatch process that both
// container snapshots of the run name was there from the drive's first dial, so each reading of
// the measured window [s+30 s, s+90 s] that the sampler did not read of it is a missing reading (R3,
// "one of its readings is missing"), and the series and the judge together exit 1 naming it in the
// readings clause, as they do for a gap after its first good sample or a stop before the end:
// dispatch-pod-a's every read failing until s+50 s (the sampler's error lines), and a second
// process, dispatch-pod-b, of which cgroup.jsonl holds no line at all, as the cluster copy's
// sampler leaves every Dispatch pod but the first one running (README.md, "On the cluster copy").
func TestOpenDocsJudgeNamesReadingsMissingOfAProcessTheSnapshotsName(t *testing.T) {
	s := openDocsSeriesTestStart
	sec := func(n int) time.Time { return s.Add(time.Duration(n) * time.Second) }
	failedReads := func(pod string, from, to time.Time) []string {
		var out []string
		for at := from; at.Before(to); at = at.Add(5 * time.Second) {
			out = append(out, `{"at":`+strconv.Quote(at.Format(time.RFC3339Nano))+`,"role":"dispatch","pod":"`+pod+`",`+
				`"container":"envoy-dispatch","usage_usec":null,"throttled_usec":null,"cpu_max":"","memory_current":null,`+
				`"inactive_file":null,"memory_max":"","error":"Error from server: error dialing backend: dial timeout, backstop"}`)
		}
		return out
	}
	snapshot := func(pod string) string { return "dispatch\t" + pod + "\tenvoy-dispatch\t0\t-" }
	for _, c := range []struct {
		name     string
		samples  []string
		snapshot []string
		names    string
	}{
		{"every read fails until s+50 s",
			append(failedReads("dispatch-pod-a", sec(-13), sec(50)),
				openDocsSeriesTestSamples("dispatch-pod-a", sec(50), sec(92), openDocsSeriesTestGiB, "34359738368")...),
			[]string{snapshot("dispatch-pod-a")}, "dispatch-pod-a"},
		{"a second process the sampler never read",
			openDocsSeriesTestSamples("dispatch-pod-a", sec(-13), sec(92), openDocsSeriesTestGiB, "34359738368"),
			[]string{snapshot("dispatch-pod-a"), snapshot("dispatch-pod-b")}, "dispatch-pod-b"},
	} {
		t.Run(c.name, func(t *testing.T) {
			record := openDocsReportSocket{Doc: "doc-0", Caller: "opendocs-0-0", Process: "dispatch-pod-a",
				Opened: *openDocsStamp(sec(-1)), Closed: *openDocsStamp(sec(95))}
			dir := t.TempDir()
			args := append(openDocsSeriesTestRunFiles(t, openDocsSeriesTestReport("opendocs", s, sec(95), 1, record), c.samples),
				"-lines", openDocsSeriesTestExtract(t, openDocsSeriesTestLine("doc-0", "opendocs-0-0", sec(-1), sec(95))),
				"-snapshot-before", openDocsSeriesTestFile(t, dir, "containers-before.tsv", c.snapshot),
				"-snapshot-after", openDocsSeriesTestFile(t, dir, "containers-after.tsv", c.snapshot))
			written := openDocsSeriesTestRun(t, args...)
			written.mustSeries(t)
			path := filepath.Join(t.TempDir(), "series.json")
			if err := os.WriteFile(path, written.raw, 0o644); err != nil {
				t.Fatal(err)
			}
			openDocsJudgeTestJudgeFile(path).failed(t, "readings", c.names)
		})
	}
}

// TestOpenDocsJudgeNamesReadingsMissingOfARunWithoutSnapshots: a run with no container snapshots,
// as on a VM or through -access-log, has only the sampler to say which Dispatch processes ran, and
// each process the sampler names, by a good sample or its error line, is there for the whole run.
// So the series and the judge exit 1 naming the process when its reads fail until s+50 s, when
// cgroup.jsonl holds nothing of it before s+50 s, and when it holds only error lines of a second
// process; a run whose one process the sampler read throughout passes, also beside a sampler line
// that names no pod.
func TestOpenDocsJudgeNamesReadingsMissingOfARunWithoutSnapshots(t *testing.T) {
	s := openDocsSeriesTestStart
	sec := func(n int) time.Time { return s.Add(time.Duration(n) * time.Second) }
	failedReads := func(pod string, from, to time.Time) []string {
		var out []string
		for at := from; at.Before(to); at = at.Add(5 * time.Second) {
			out = append(out, `{"at":`+strconv.Quote(at.Format(time.RFC3339Nano))+`,"role":"dispatch","pod":"`+pod+`",`+
				`"container":"envoy-dispatch","usage_usec":null,"throttled_usec":null,"cpu_max":"","memory_current":null,`+
				`"inactive_file":null,"memory_max":"","error":"ssh: read dispatch's memory.current: no such file"}`)
		}
		return out
	}
	good := func(pod string, from, to time.Time) []string {
		return openDocsSeriesTestSamples(pod, from, to, openDocsSeriesTestGiB, "34359738368")
	}
	for _, c := range []struct {
		name    string
		samples []string
		miss    string
	}{
		{"every read fails until s+50 s", append(failedReads("vm-dispatch-a", sec(-13), sec(50)), good("vm-dispatch-a", sec(50), sec(92))...), "vm-dispatch-a"},
		{"the sampler holds nothing of it before s+50 s", good("vm-dispatch-a", sec(50), sec(92)), "vm-dispatch-a"},
		{"a second process of which it holds only error lines",
			append(good("vm-dispatch-a", sec(-13), sec(92)), failedReads("vm-dispatch-b", sec(-13), sec(92))...), "vm-dispatch-b"},
		{"the sampler read its one process throughout", good("vm-dispatch-a", sec(-13), sec(92)), ""},
		// A sampler line naming no pod (it found none to read) names no process.
		{"one line naming no pod beside a process read throughout",
			append(good("vm-dispatch-a", sec(-13), sec(92)), failedReads("", sec(40), sec(45))...), ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			record := openDocsReportSocket{Doc: "doc-0", Caller: "opendocs-0-0", Process: "vm-dispatch-a",
				Opened: *openDocsStamp(sec(-1)), Closed: *openDocsStamp(sec(95))}
			args := append(openDocsSeriesTestRunFiles(t, openDocsSeriesTestReport("opendocs", s, sec(95), 1, record), c.samples),
				"-lines", openDocsSeriesTestExtract(t, openDocsSeriesTestLine("doc-0", "opendocs-0-0", sec(-1), sec(95))))
			written := openDocsSeriesTestRun(t, args...)
			written.mustSeries(t)
			path := filepath.Join(t.TempDir(), "series.json")
			if err := os.WriteFile(path, written.raw, 0o644); err != nil {
				t.Fatal(err)
			}
			res := openDocsJudgeTestJudgeFile(path)
			if c.miss == "" {
				res.passed(t)
				return
			}
			res.failed(t, "readings", c.miss)
		})
	}
}

// TestOpenDocsDriveHoldsEveryReadingOfItsMeasuredWindow: R2's "stay at or above it at every reading
// of the measured hour" holds for a drive that keeps its sockets open from its first dial to the
// end of its hold, also when Dispatch's clock, which stamps the access lines the documents are
// counted from, runs a few milliseconds behind the drive's, as the clocks of two machines do, so the
// closes of the drive's documents can land just around the window's last reading. Here the drive
// holds one document for a 15 s warm-up and 15 s measured, and Dispatch's line of its socket closes
// 5 ms before the drive's record of the close, at Dispatch's millisecond: the series and the judge
// pass the drive.
func TestOpenDocsDriveHoldsEveryReadingOfItsMeasuredWindow(t *testing.T) {
	srv := openDocsTestServe(t, openDocsTestConfig{process: "dispatch-pod-a"})
	mix := openDocsTestMix(t, openDocsMixRow{Bytes: 1500, Sockets: 1})
	rep := openDocsTestDrive(context.Background(), t, srv, nil, "-mix", mix, "-multiple", "1",
		"-warmup", "15s", "-duration", "15s", "-updates-per-minute", "0").mustRun(t)
	var lines []openDocsExtractLine
	for _, rec := range rep.Sockets {
		closed := openDocsTestTime(t, "closed", &rec.Closed).Add(-5 * time.Millisecond).Truncate(time.Millisecond)
		lines = append(lines, openDocsSeriesTestLine(rec.Doc, rec.Caller, openDocsTestTime(t, "opened", &rec.Opened), closed))
	}
	started := openDocsTestTime(t, "started", rep.Started)
	ended := openDocsTestTime(t, "ended", rep.Ended)
	samples := openDocsSeriesTestSamples("dispatch-pod-a", started.Add(-13*time.Second), ended, openDocsSeriesTestGiB, "34359738368")
	written := openDocsSeriesTestRun(t, append(openDocsSeriesTestRunFiles(t, *rep, samples), "-lines", openDocsSeriesTestExtract(t, lines...))...)
	written.mustSeries(t)
	path := filepath.Join(t.TempDir(), "series.json")
	if err := os.WriteFile(path, written.raw, 0o644); err != nil {
		t.Fatal(err)
	}
	openDocsJudgeTestJudgeFile(path).passed(t)
}

// TestOpenDocsJudgeNamesAReadingBelowTheTarget: a documents reading of the measured window below 95%
// of the target fails, at the first, a middle or the last reading of the window, naming the first
// and counting the others; exactly 95% passes, and so does a low reading of the warm-up, before the
// window.
func TestOpenDocsJudgeNamesAReadingBelowTheTarget(t *testing.T) {
	for _, c := range []struct {
		name string
		low  []int
		want string
	}{
		{"the window's first reading", []int{30}, "18 of the target 20 (90.00%) at " + openDocsJudgeTestAt(30) + ", below 95% (19) — FAIL"},
		{"a middle reading", []int{75}, "18 of the target 20 (90.00%) at " + openDocsJudgeTestAt(75) + ", below 95% (19) — FAIL"},
		{"the window's last reading", []int{120}, "18 of the target 20 (90.00%) at " + openDocsJudgeTestAt(120) + ", below 95% (19) — FAIL"},
		{"two readings", []int{90, 60}, "18 of the target 20 (90.00%) at " + openDocsJudgeTestAt(60) + ", below 95% (19), and 1 more of the 7 readings"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := openDocsJudgeTestRunSeries()
			for _, sec := range c.low {
				openDocsJudgeTestSetDrive(t, &s, sec, 18)
			}
			openDocsJudgeTestJudge(t, s).failed(t, "documents", c.want)
		})
	}

	t.Run("exactly 95%", func(t *testing.T) {
		s := openDocsJudgeTestRunSeries()
		for sec := 30; sec <= 120; sec += 15 {
			openDocsJudgeTestSetDrive(t, &s, sec, 19)
		}
		res := openDocsJudgeTestJudge(t, s)
		res.passed(t)
		res.clause(t, "documents", "ok", "lowest 19 of the target 20 (95.00%) at "+openDocsJudgeTestAt(30), "7 readings")
	})
	t.Run("a low reading in the warm-up", func(t *testing.T) {
		s := openDocsJudgeTestRunSeries()
		openDocsJudgeTestSetDrive(t, &s, 15, 0)
		openDocsJudgeTestJudge(t, s).passed(t)
	})
}

// TestOpenDocsJudgeNamesADocumentsReadingAbsentFromTheWindow: the measured window holds each
// reading the documents cadence wants in it. A window whose readings stop before its end, as a
// drive that a signal ends inside its window leaves it, one that lacks a reading in its middle, and
// one whose first reading comes one cadence or more after its start each fail documents, naming
// the first absent time and counting the others; with a reading below 95% too, both are named, the
// absent one first. A window its readings cover passes, and so does one whose ends lie less than a
// cadence from its first and last readings; a day is judged alike.
func TestOpenDocsJudgeNamesADocumentsReadingAbsentFromTheWindow(t *testing.T) {
	at := openDocsJudgeTestAt
	window := " the 15 s cadence wants from " + at(30) + " to " + at(120)
	drop := func(s *openDocsSeries, secs ...int) {
		s.Documents = slices.DeleteFunc(s.Documents, func(d openDocsDocumentReading) bool {
			return slices.ContainsFunc(secs, func(sec int) bool { return d.At == at(sec) })
		})
	}
	// endedInside is the run series of a drive whose ended is s+75, inside its window [s+30, s+120]:
	// its documents and memory readings run to s+75, and its process's last sample is s+73.
	endedInside := func() openDocsSeries {
		s := openDocsJudgeTestRunSeries()
		drop(&s, 90, 105, 120)
		p := &s.Processes[0]
		p.Last = at(73)
		p.Readings = slices.DeleteFunc(p.Readings, func(r openDocsMemoryReading) bool { return r.At > at(75) })
		return s
	}
	for _, c := range []struct {
		name string
		edit func(t *testing.T, s *openDocsSeries)
		want string
	}{
		{"the drive ended inside its window", func(_ *testing.T, s *openDocsSeries) { *s = endedInside() },
			"drive documents at " + at(90) + ": no reading, and 2 more of the 7 readings" + window},
		{"the reading at the window's end", func(_ *testing.T, s *openDocsSeries) { drop(s, 120) },
			"drive documents at " + at(120) + ": no reading"},
		{"a reading in the window's middle", func(_ *testing.T, s *openDocsSeries) { drop(s, 75) },
			"drive documents at " + at(75) + ": no reading"},
		{"the reading at the window's start", func(t *testing.T, s *openDocsSeries) {
			openDocsJudgeTestSetDrive(t, s, 15, 20)
			drop(s, 30)
		}, "drive documents at " + at(30) + ": no reading"},
		{"the first reading two cadences after the window's start", func(t *testing.T, s *openDocsSeries) {
			openDocsJudgeTestSetDrive(t, s, 15, 20)
			drop(s, 30, 45)
		}, "drive documents at " + at(30) + ": no reading, and 1 more of the 7 readings" + window},
		{"an absent reading and a low one", func(t *testing.T, s *openDocsSeries) {
			drop(s, 75)
			openDocsJudgeTestSetDrive(t, s, 90, 18)
		}, "drive documents at " + at(75) + ": no reading; drive documents: 18 of the target 20 (90.00%) at " + at(90) + ", below 95% (19)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := openDocsJudgeTestRunSeries()
			c.edit(t, &s)
			res := openDocsJudgeTestJudge(t, s)
			if line := res.failed(t, "documents"); line != "documents: "+c.want+" — FAIL" {
				t.Errorf("documents line %q, want %q", line, "documents: "+c.want+" — FAIL")
			}
			if line := res.line(t, "verdict: "); line != "verdict: FAIL (1 clause)" {
				t.Errorf("verdict line %q, want verdict: FAIL (1 clause): only documents misses\n%s", line, res.out)
			}
		})
	}

	t.Run("its measure", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "out")
		openDocsJudgeTestJudge(t, endedInside(), "-out", out).failed(t, "documents")
		raw, err := os.ReadFile(filepath.Join(out, "open-docs-judge.json"))
		if err != nil {
			t.Fatal(err)
		}
		var doc openDocsJudgeReport
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("decode open-docs-judge.json: %v\n%s", err, raw)
		}
		measure := func(id string) openDocsJudgeMeasure {
			i := slices.IndexFunc(doc.Clauses, func(m openDocsJudgeMeasure) bool { return m.ID == id })
			if i < 0 {
				t.Fatalf("open-docs-judge.json has no %s:\n%s", id, raw)
			}
			return doc.Clauses[i]
		}
		// Each measure takes the state its own value and limit give: every reading held reaches the
		// target, and three readings are absent.
		if m := measure("open_docs.documents.min_share"); m.State != "pass" || m.Value == nil || *m.Value != 1 || m.Limit == nil || *m.Limit != 0.95 || m.Comparison != ">=" {
			t.Errorf("open_docs.documents.min_share %s, want state pass, the lowest reading held (1) and >= 0.95:\n%s", openDocsJudgeTestNum(m.Value), raw)
		}
		if m := measure("open_docs.documents.absent"); m.State != "fail" || m.Unit != "count" || m.Value == nil || *m.Value != 3 || m.Limit == nil || *m.Limit != 0 || m.Comparison != "==" {
			t.Errorf("open_docs.documents.absent %s, want state fail, 3 absent readings and == 0:\n%s", openDocsJudgeTestNum(m.Value), raw)
		}
	})
	t.Run("a window its readings cover", func(t *testing.T) {
		res := openDocsJudgeTestJudge(t, openDocsJudgeTestRunSeries())
		res.passed(t)
		res.clause(t, "documents", "ok", "lowest 20 of the target 20 (100.00%) at "+at(30)+", of the 7 readings from "+at(30)+" to "+at(120))
	})
	t.Run("a window whose ends lie less than a cadence from its readings", func(t *testing.T) {
		res := openDocsJudgeTestJudge(t, openDocsJudgeTestRunSeries(), "-measured-from", at(16), "-measured-to", at(119))
		res.passed(t)
		res.clause(t, "documents", "ok", "of the 6 readings from "+at(16)+" to "+at(119))
	})
	t.Run("a day", func(t *testing.T) {
		flags := []string{"-target", "20", "-measured-from", "2026-11-30T04:45:00Z", "-measured-to", "2026-11-30T04:46:00Z"}
		s := openDocsJudgeTestDaySeries()
		res := openDocsJudgeTestJudge(t, s, flags...)
		res.passed(t)
		res.clause(t, "documents", "ok", "of the 5 readings from 2026-11-30T04:45:00Z to 2026-11-30T04:46:00Z")

		s.Documents = slices.DeleteFunc(s.Documents, func(d openDocsDocumentReading) bool {
			return d.At == openDocsJudgeTestDayAt(45*time.Minute+30*time.Second)
		})
		if line := openDocsJudgeTestJudge(t, s, flags...).failed(t, "documents"); line != "documents: all documents at 2026-11-30T04:45:30Z: no reading — FAIL" {
			t.Errorf("documents line %q, want all documents at 2026-11-30T04:45:30Z: no reading", line)
		}
	})
	t.Run("a day judged over its own bounds", func(t *testing.T) {
		// The day's readings run from 04:00 to 04:59:45, one cadence before its end, 05:00, as
		// open-docs-day makes them: a window to the day's end holds every reading it wants.
		res := openDocsJudgeTestJudge(t, openDocsJudgeTestDaySeries(), "-target", "20",
			"-measured-from", "2026-11-30T04:00:00Z", "-measured-to", "2026-11-30T05:00:00Z")
		res.passed(t)
		res.clause(t, "documents", "ok", "of the 240 readings from 2026-11-30T04:00:00Z to 2026-11-30T05:00:00Z")
		// A window past the day's end wants readings the day does not hold.
		line := openDocsJudgeTestJudge(t, openDocsJudgeTestDaySeries(), "-target", "20",
			"-measured-from", "2026-11-30T04:00:00Z", "-measured-to", "2026-11-30T05:00:15Z").failed(t, "documents")
		if want := "documents: all documents at 2026-11-30T05:00:00Z: no reading, and 1 more of the 242 readings the 15 s cadence wants from 2026-11-30T04:00:00Z to 2026-11-30T05:00:15Z — FAIL"; line != want {
			t.Errorf("documents line %q, want %q", line, want)
		}
	})
}

// TestOpenDocsJudgeFailsADriveEndedInsideItsWindow: a drive that a signal ends inside its measured
// window writes its report and exits 0 as cleanly as one that holds to the end, and open-docs-series
// makes its readings to the drive's ended only; the judge fails it at documents, naming the
// window's first reading that the documents cadence wants and the series lacks. Here the drive
// holds one document for a 15 s warm-up and 15 s measured, and the signal comes once it holds the
// document and its window has begun, so the series holds the window's first reading, at started +
// 15 s, and lacks its last, at started + 30 s.
func TestOpenDocsJudgeFailsADriveEndedInsideItsWindow(t *testing.T) {
	srv := openDocsTestServe(t, openDocsTestConfig{process: "dispatch-pod-a"})
	mix := openDocsTestMix(t, openDocsMixRow{Bytes: 1500, Sockets: 1})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stdout := &logtest.Buffer{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if !openDocsTestWaitFor(ctx, func() bool { return strings.Contains(stdout.String(), "open-docs: holding 1 documents, 1 sockets\n") }) {
			if ctx.Err() == nil {
				t.Error("the drive printed no holding line")
			}
			return
		}
		// The holding line comes just after the first dial (started), so 16 s after it is past the
		// window's start (started + 15 s) and well before its end (started + 30 s).
		if sleepUntil(ctx, time.Now().Add(16*time.Second)) {
			cancel()
		}
	}()
	run := openDocsTestDrive(ctx, t, srv, stdout, "-mix", mix, "-multiple", "1",
		"-warmup", "15s", "-duration", "15s", "-updates-per-minute", "0")
	cancel()
	<-done
	rep := run.mustRun(t)
	started := openDocsTestTime(t, "started", rep.Started)
	ended := openDocsTestTime(t, "ended", rep.Ended)
	if held := ended.Sub(started); held < 15*time.Second || held >= 30*time.Second {
		t.Fatalf("the drive held for %s, want the signal to end it inside its window, 15 s to 30 s after its first dial", held)
	}
	var lines []openDocsExtractLine
	for _, rec := range rep.Sockets {
		lines = append(lines, openDocsSeriesTestLine(rec.Doc, rec.Caller, openDocsTestTime(t, "opened", &rec.Opened), openDocsTestTime(t, "closed", &rec.Closed)))
	}
	samples := openDocsSeriesTestSamples("dispatch-pod-a", started.Add(-13*time.Second), ended, openDocsSeriesTestGiB, "34359738368")
	written := openDocsSeriesTestRun(t, append(openDocsSeriesTestRunFiles(t, *rep, samples), "-lines", openDocsSeriesTestExtract(t, lines...))...)
	written.mustSeries(t)
	path := filepath.Join(t.TempDir(), "series.json")
	if err := os.WriteFile(path, written.raw, 0o644); err != nil {
		t.Fatal(err)
	}
	res := openDocsJudgeTestJudgeFile(path)
	want := "documents: drive documents at " + openDocsJudgeStamp(started.Add(30*time.Second)) + ": no reading — FAIL"
	if line := res.failed(t, "documents"); line != want {
		t.Errorf("documents line %q, want %q", line, want)
	}
	if line := res.line(t, "verdict: "); line != "verdict: FAIL (1 clause)" {
		t.Errorf("verdict line %q, want verdict: FAIL (1 clause): only documents misses\n%s", line, res.out)
	}
}

// TestOpenDocsJudgeNamesATargetNotReachedInTheWarmup: with a drive, some reading at or before the
// first dial plus warmup_s reaches 95% of the target: first reaching it at the warm-up's last
// reading passes, and first reaching it one reading later fails, naming the highest reading of the
// warm-up.
func TestOpenDocsJudgeNamesATargetNotReachedInTheWarmup(t *testing.T) {
	s := openDocsJudgeTestRunSeries()
	openDocsJudgeTestSetDrive(t, &s, 30, 19)
	res := openDocsJudgeTestJudge(t, s)
	res.passed(t)
	res.clause(t, "reached", "ok", "19 of the target 20 (95.00%) at "+openDocsJudgeTestAt(30), "the warm-up's end "+openDocsJudgeTestAt(30))

	s = openDocsJudgeTestRunSeries()
	openDocsJudgeTestSetDrive(t, &s, 30, 18)
	openDocsJudgeTestJudge(t, s).failed(t, "reached",
		"the highest 18 of the target 20 (90.00%) at "+openDocsJudgeTestAt(30)+", below 95% (19) by the warm-up's end "+openDocsJudgeTestAt(30))
}

// TestOpenDocsJudgeJudgesEveryProcess: of three processes, only the third misses, in each clause
// that judges a process: the judge names the third and neither of the others, and gives each
// process's peak.
func TestOpenDocsJudgeJudgesEveryProcess(t *testing.T) {
	for _, c := range []struct {
		clause string
		miss   func(p *openDocsProcessSeries, r *openDocsMemoryReading)
		want   string
	}{
		{"processes", func(p *openDocsProcessSeries, _ *openDocsMemoryReading) { p.Ended = openDocsEndedGone }, "dispatch-pod-c ended gone"},
		{"limits", func(_ *openDocsProcessSeries, r *openDocsMemoryReading) { r.Limit = nil }, "dispatch-pod-c at " + openDocsJudgeTestAt(60) + ": limit missing"},
		{"readings", func(_ *openDocsProcessSeries, r *openDocsMemoryReading) { r.WorkingSet, r.Limit = nil, nil }, "dispatch-pod-c at " + openDocsJudgeTestAt(60) + ": no working set"},
		{"memory", func(_ *openDocsProcessSeries, r *openDocsMemoryReading) { r.WorkingSet = new(int64(9_000_000_000)) },
			"dispatch-pod-c at " + openDocsJudgeTestAt(60) + ": 9000000000 of 10000000000 bytes (90.00%)"},
	} {
		t.Run(c.clause, func(t *testing.T) {
			s := openDocsJudgeTestRunSeries("dispatch-pod-a", "dispatch-pod-b", "dispatch-pod-c")
			c.miss(&s.Processes[2], openDocsJudgeTestReading(t, &s, 2, 60))
			res := openDocsJudgeTestJudge(t, s)
			line := res.failed(t, c.clause, c.want)
			for _, other := range []string{"dispatch-pod-a", "dispatch-pod-b"} {
				if strings.Contains(line, other) {
					t.Errorf("%s names %s, which does not miss: %s", c.clause, other, line)
				}
			}
			for _, p := range []string{"dispatch-pod-a: peak ", "dispatch-pod-b: peak ", "dispatch-pod-c: "} {
				res.line(t, p)
			}
		})
	}
}

// TestOpenDocsJudgeNamesAProcessThatEnded: in a run, a process that restarted, was killed for its
// memory or is gone fails, named with its end before the documents' shortfall it causes; in a day,
// a pod that a rollout ended passes, and one killed for its memory fails.
func TestOpenDocsJudgeNamesAProcessThatEnded(t *testing.T) {
	for _, end := range []string{openDocsEndedRestart, openDocsEndedOOMKilled, openDocsEndedGone} {
		t.Run("run "+end, func(t *testing.T) {
			s := openDocsJudgeTestRunSeries()
			s.Processes[0].Ended = end
			openDocsJudgeTestSetDrive(t, &s, 90, 10)
			res := openDocsJudgeTestJudge(t, s)
			res.failed(t, "processes", "dispatch-pod-a ended "+end+", its last sample at "+openDocsJudgeTestAt(118))
			res.failed(t, "documents", "10 of the target 20 (50.00%) at "+openDocsJudgeTestAt(90))
			if p, d := res.index("processes: "), res.index("documents: "); p > d {
				t.Errorf("the processes line (%d) comes after the documents line (%d):\n%s", p, d, res.out)
			}
			if res.err == nil || !strings.Contains(res.err.Error(), "processes, documents") {
				t.Errorf("error %v does not name processes before documents", res.err)
			}
		})
	}
	t.Run("day rollout", func(t *testing.T) {
		res := openDocsJudgeTestJudge(t, openDocsJudgeTestDaySeries())
		res.passed(t)
		res.clause(t, "processes", "ok", "2 Dispatch processes: 1 rollout, 1 running")
	})
	t.Run("day oom_killed", func(t *testing.T) {
		s := openDocsJudgeTestDaySeries()
		s.Processes[0].Ended = openDocsEndedOOMKilled
		openDocsJudgeTestJudge(t, s).failed(t, "processes", "dispatch-pod-a ended oom_killed, its last sample at 2026-11-30T04:30:10Z")
	})
}

// TestOpenDocsJudgeNamesAProcessWithNoGoodSample: a process whose last is "" has no good sample, as
// open-docs-series writes a pod the container snapshots name and the sampler never read; the
// processes clause names its end "with no good sample", and a last that is any other text and no
// RFC 3339 time is refused.
func TestOpenDocsJudgeNamesAProcessWithNoGoodSample(t *testing.T) {
	s := openDocsJudgeTestRunSeries("dispatch-pod-a", "dispatch-pod-b")
	p := &s.Processes[1]
	p.First, p.Last, p.Ended = "", "", openDocsEndedGone
	p.Readings = []openDocsMemoryReading{{At: openDocsJudgeTestAt(0)}}
	res := openDocsJudgeTestJudge(t, s)
	res.failed(t, "processes", "dispatch-pod-b ended gone, with no good sample (1 of 2 Dispatch processes)")
	res.failed(t, "readings", "dispatch-pod-b at "+openDocsJudgeTestAt(0)+": no working set")

	p.Last = "s+118"
	res = openDocsJudgeTestJudge(t, s)
	if res.err == nil || !strings.Contains(res.err.Error(), `processes[1].last "s+118"`) {
		t.Errorf("the judge returned %v, want a refusal of processes[1].last \"s+118\":\n%s", res.err, res.out)
	}
}

// TestOpenDocsJudgeRefusesARunWithAnotherCadence: a run series must read memory and documents each
// 15 s, and any other cadence fails naming it; a day reports its own cadence and passes.
func TestOpenDocsJudgeRefusesARunWithAnotherCadence(t *testing.T) {
	for _, c := range []openDocsSeriesCadence{{Memory: 60, Documents: 15}, {Memory: 15, Documents: 30}} {
		s := openDocsJudgeTestRunSeries()
		s.CadenceS = c
		openDocsJudgeTestJudge(t, s).failed(t, "cadence",
			"memory "+strconv.Itoa(c.Memory)+" s, documents "+strconv.Itoa(c.Documents)+" s; a run's must be 15 s for both")
	}
	res := openDocsJudgeTestJudge(t, openDocsJudgeTestRunSeries())
	res.passed(t)
	res.clause(t, "cadence", "ok", "memory 15 s, documents 15 s")
	res = openDocsJudgeTestJudge(t, openDocsJudgeTestDaySeries())
	res.passed(t)
	res.clause(t, "cadence", "ok", "memory 60 s, documents 15 s")
}

// TestOpenDocsJudgeFailsAnEmptySeries: a series with no Dispatch process, no memory reading or no
// documents reading in the measured window fails, naming what is empty.
func TestOpenDocsJudgeFailsAnEmptySeries(t *testing.T) {
	s := openDocsJudgeTestRunSeries()
	s.Processes = nil
	res := openDocsJudgeTestJudge(t, s)
	res.failed(t, "processes", "no Dispatch process in the series")
	res.failed(t, "readings", "no memory reading at all")

	s = openDocsJudgeTestRunSeries()
	s.Processes[0].Readings = nil
	openDocsJudgeTestJudge(t, s).failed(t, "readings", "no memory reading at all")

	s = openDocsJudgeTestRunSeries()
	s.Measured = openDocsSeriesWindow{From: openDocsJudgeTestAt(200), To: openDocsJudgeTestAt(300)}
	openDocsJudgeTestJudge(t, s).failed(t, "documents",
		"no documents reading in the measured window "+openDocsJudgeTestAt(200)+" to "+openDocsJudgeTestAt(300))

	s = openDocsJudgeTestDaySeries()
	s.Documents = nil
	res = openDocsJudgeTestJudge(t, s)
	res.failed(t, "documents", "no documents reading in the measured window 2026-11-30T04:45:15Z to 2026-11-30T04:45:15Z")
	res.line(t, "peak documents: none")
}

// TestOpenDocsJudgeNamesMissingDriveLines: a drive socket with no access line fails as the series'
// lines_missing of its sockets; with none missing the clause passes, and a day has no drive to judge.
func TestOpenDocsJudgeNamesMissingDriveLines(t *testing.T) {
	s := openDocsJudgeTestRunSeries()
	s.Drive.LinesMissing = 3
	openDocsJudgeTestJudge(t, s).failed(t, "drive lines", "lines missing: 3 of the drive's 28 sockets")

	openDocsJudgeTestJudge(t, openDocsJudgeTestRunSeries()).clause(t, "drive lines", "ok", "each of the drive's 28 sockets has its access line")
	res := openDocsJudgeTestJudge(t, openDocsJudgeTestDaySeries())
	res.clause(t, "drive lines", "ok", "not judged (no drive)")
	res.clause(t, "reached", "ok", "not judged (no drive)")
}

// TestOpenDocsJudgeReadsWhatBothWritersWrite: the series that open-docs-series writes of a small run
// and the one open-docs-day writes of a small day each pass the judge as written, and each fails
// once one of its values is changed: the run's drive count at one reading of its measured window,
// the day's working set at one reading.
func TestOpenDocsJudgeReadsWhatBothWritersWrite(t *testing.T) {
	// The run: two documents each held by one drive socket over [s−1, s+95), another load's socket
	// beside them, and one Dispatch process sampled each 5 s at 1 GiB of a 32 GiB memory.max.
	s := openDocsSeriesTestStart
	sec := func(n int) time.Time { return s.Add(time.Duration(n) * time.Second) }
	record := func(doc, caller string) openDocsReportSocket {
		return openDocsReportSocket{Doc: doc, Caller: caller, Process: "dispatch-pod-a", Opened: *openDocsStamp(sec(-1)), Closed: *openDocsStamp(sec(95))}
	}
	report := openDocsSeriesTestReport("opendocs", s, sec(95), 2, record("doc-0", "opendocs-0-0"), record("doc-1", "opendocs-1-0"))
	samples := openDocsSeriesTestSamples("dispatch-pod-a", sec(-13), sec(92), openDocsSeriesTestGiB, "34359738368")
	lines := openDocsSeriesTestExtract(t,
		openDocsSeriesTestLine("doc-0", "opendocs-0-0", sec(-1), sec(95)),
		openDocsSeriesTestLine("doc-1", "opendocs-1-0", sec(-1), sec(95)),
		openDocsSeriesTestLine("doc-9", "person-2", sec(-30), sec(100)))
	written := openDocsSeriesTestRun(t, append(openDocsSeriesTestRunFiles(t, report, samples), "-lines", lines)...)
	run := written.mustSeries(t)
	runPath := filepath.Join(t.TempDir(), "series.json")
	if err := os.WriteFile(runPath, written.raw, 0o644); err != nil {
		t.Fatal(err)
	}
	res := openDocsJudgeTestJudgeFile(runPath)
	res.passed(t)
	res.clause(t, "documents", "ok", "lowest 2 of the target 2 (100.00%)")
	res.line(t, "dispatch-pod-a: peak 1073741824 of 34359738368 (3.12%) at ")

	run.Documents[4].Drive = new(1)
	openDocsJudgeTestJudge(t, run).failed(t, "documents", "1 of the target 2 (50.00%) at "+run.Documents[4].At)

	// The day: one document open from 04:00:15 to 04:01:00 and one pod read each 60 s.
	dir := t.TempDir()
	linesPath := filepath.Join(dir, "lines.jsonl")
	memPath := filepath.Join(dir, "memory.json")
	openDocsTestWriteExtract(t, linesPath, []openDocsExtractLine{
		{Timestamp: "2026-11-30T04:01:00Z", Time: "2026-11-30T04:01:00Z", Pod: "dispatch-pod-a", Room: "doc-1", Status: 101, ElapsedMS: 45000},
	}, false)
	openDocsTestWriteMemory(t, memPath, openDocsMemoryExtract{
		WorkingSet: []openDocsPodMemorySeries{{Pod: "dispatch-pod-a", Points: []openDocsMemoryPoint{
			{Time: openDocsTestMustTime(t, "2026-11-30T04:01:30Z"), Value: 5000},
			{Time: openDocsTestMustTime(t, "2026-11-30T04:00:30Z"), Value: 4000},
		}}},
		Limit: []openDocsPodMemorySeries{{Pod: "dispatch-pod-a", Points: []openDocsMemoryPoint{
			{Time: openDocsTestMustTime(t, "2026-11-30T04:01:28Z"), Value: 50000},
			{Time: openDocsTestMustTime(t, "2026-11-30T04:00:28Z"), Value: 50000},
		}}},
	})
	out := filepath.Join(dir, "out")
	var stdout bytes.Buffer
	if err := openDocsDayRunWith(context.Background(), []string{
		"-from", "2026-11-30T04:00:00Z", "-to", "2026-11-30T04:02:00Z", "-lines", linesPath, "-memory", memPath, "-out", out,
	}, openDocsDayDeps{stdout: &stdout}); err != nil {
		t.Fatalf("open-docs-day: %v", err)
	}
	dayPath := filepath.Join(out, "series.json")
	res = openDocsJudgeTestJudgeFile(dayPath)
	res.passed(t)
	if got := res.line(t, "peak documents: "); got != "peak documents: 1 at 2026-11-30T04:00:15Z" {
		t.Errorf("peak line %q, want peak documents: 1 at 2026-11-30T04:00:15Z", got)
	}
	res.line(t, "dispatch-pod-a: 4000 at the peak reading 2026-11-30T04:00:15Z (its memory reading of 2026-11-30T04:01:00Z)")

	day, err := openDocsReadSeries(dayPath)
	if err != nil {
		t.Fatal(err)
	}
	day.Processes[0].Readings[1].WorkingSet = new(int64(40000))
	openDocsJudgeTestJudge(t, day).failed(t, "memory", "dispatch-pod-a at 2026-11-30T04:02:00Z: 40000 of 50000 bytes (80.00%)")
}

// TestOpenDocsJudgeFlagsOverrideTheSeries: -target replaces the series' target (a doubled target
// names the shortfall), -measured-from and -measured-to move the window over the series' readings,
// and -count all judges every document in place of the drive's own.
func TestOpenDocsJudgeFlagsOverrideTheSeries(t *testing.T) {
	res := openDocsJudgeTestJudge(t, openDocsJudgeTestRunSeries(), "-target", "40")
	res.failed(t, "documents", "20 of the target 40 (50.00%) at "+openDocsJudgeTestAt(30)+", below 95% (38), and 6 more of the 7 readings")
	res.failed(t, "reached", "the highest 20 of the target 40 (50.00%)")

	res = openDocsJudgeTestJudge(t, openDocsJudgeTestRunSeries(), "-measured-from", openDocsJudgeTestAt(0), "-measured-to", openDocsJudgeTestAt(120))
	res.failed(t, "documents", "5 of the target 20 (25.00%) at "+openDocsJudgeTestAt(0)+", below 95% (19), and 1 more of the 9 readings")

	s := openDocsJudgeTestRunSeries()
	openDocsJudgeTestSetDrive(t, &s, 120, 10)
	openDocsJudgeTestJudge(t, s).failed(t, "documents", "10 of the target 20 (50.00%) at "+openDocsJudgeTestAt(120))
	res = openDocsJudgeTestJudge(t, s, "-measured-from", "2026-12-01T11:00:30+01:00", "-measured-to", "2026-12-01T11:01:45+01:00")
	res.passed(t)
	res.clause(t, "documents", "ok", "6 readings from "+openDocsJudgeTestAt(30)+" to "+openDocsJudgeTestAt(105))

	s = openDocsJudgeTestRunSeries()
	for i := range s.Documents {
		s.Documents[i].All, s.Documents[i].Drive = 20, new(10)
	}
	openDocsJudgeTestJudge(t, s).failed(t, "documents", "drive documents: 10 of the target 20 (50.00%)")
	res = openDocsJudgeTestJudge(t, s, "-count", "all")
	res.passed(t)
	res.clause(t, "documents", "ok", "all documents: lowest 20 of the target 20 (100.00%)")

	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-count", "drive"}, "-count drive"},
		{[]string{"-count", "some"}, "-count must be drive or all"},
		{[]string{"-measured-from", openDocsJudgeTestAt(0)}, "-measured-from and -measured-to go together"},
		{[]string{"-target", "0"}, "-target must be 1 or more"},
	} {
		res := openDocsJudgeTestJudge(t, openDocsJudgeTestDaySeries(), c.args...)
		if res.err == nil || !strings.Contains(res.err.Error(), c.want) {
			t.Errorf("%v: error %v, want one saying %q", c.args, res.err, c.want)
		}
	}
}

// TestOpenDocsJudgeWritesItsMeasures: with -out, judge.txt holds the lines the judge printed and
// open-docs-judge.json its verdict and one measure for each clause, one for each process's memory,
// each {id, value, unit, limit, comparison, state}, whose state is fail exactly where the clause's
// line says FAIL (for memory, where it names the process; for documents, where it names that
// measure's miss, and both where the window holds no reading or the target is below 1), not_judged
// for a drive's clause of a day, and pass elsewhere.
func TestOpenDocsJudgeWritesItsMeasures(t *testing.T) {
	failing := openDocsJudgeTestRunSeries("dispatch-pod-a", "dispatch-pod-b")
	openDocsJudgeTestReading(t, &failing, 1, 60).WorkingSet = new(int64(8_500_000_000))
	openDocsJudgeTestSetDrive(t, &failing, 90, 10)
	runIDs := []string{"open_docs.cadence", "open_docs.processes.ended", "open_docs.limits.missing", "open_docs.readings.missing",
		"open_docs.memory.dispatch-pod-a", "open_docs.memory.dispatch-pod-b", "open_docs.drive.lines_missing", "open_docs.reached",
		"open_docs.documents.min_share", "open_docs.documents.absent"}
	type want struct {
		state, unit, comparison string
		value, limit            *float64
	}
	for _, c := range []struct {
		name    string
		series  openDocsSeries
		verdict string
		ids     []string
		want    map[string]want
	}{
		{"a run that passes", openDocsJudgeTestRunSeries("dispatch-pod-a", "dispatch-pod-b"), "pass", runIDs, map[string]want{
			"open_docs.cadence":               {"pass", "count", "==", new(0.0), new(0.0)},
			"open_docs.processes.ended":       {"pass", "count", "==", new(0.0), new(0.0)},
			"open_docs.limits.missing":        {"pass", "count", "==", new(0.0), new(0.0)},
			"open_docs.readings.missing":      {"pass", "count", "==", new(0.0), new(0.0)},
			"open_docs.memory.dispatch-pod-a": {"pass", "ratio", "<", new(0.2), new(0.8)},
			"open_docs.memory.dispatch-pod-b": {"pass", "ratio", "<", new(0.2), new(0.8)},
			"open_docs.drive.lines_missing":   {"pass", "count", "==", new(0.0), new(0.0)},
			"open_docs.reached":               {"pass", "ratio", ">=", new(1.0), new(0.95)},
			"open_docs.documents.min_share":   {"pass", "ratio", ">=", new(1.0), new(0.95)},
			"open_docs.documents.absent":      {"pass", "count", "==", new(0.0), new(0.0)},
		}},
		{"a run that fails", failing, "fail", runIDs, map[string]want{
			"open_docs.memory.dispatch-pod-a": {"pass", "ratio", "<", new(0.2), new(0.8)},
			"open_docs.memory.dispatch-pod-b": {"fail", "ratio", "<", new(0.85), new(0.8)},
			"open_docs.documents.min_share":   {"fail", "ratio", ">=", new(0.5), new(0.95)},
			"open_docs.documents.absent":      {"pass", "count", "==", new(0.0), new(0.0)},
		}},
		{"a day", openDocsJudgeTestDaySeries(), "pass", []string{"open_docs.cadence", "open_docs.processes.ended", "open_docs.limits.missing",
			"open_docs.readings.missing", "open_docs.memory.dispatch-pod-a", "open_docs.memory.dispatch-pod-b", "open_docs.drive.lines_missing",
			"open_docs.reached", "open_docs.documents.min_share", "open_docs.documents.absent"}, map[string]want{
			"open_docs.cadence":             {"pass", "count", "", new(1.0), nil},
			"open_docs.drive.lines_missing": {"not_judged", "count", "==", nil, new(0.0)},
			"open_docs.reached":             {"not_judged", "ratio", ">=", nil, new(0.95)},
			"open_docs.documents.min_share": {"pass", "ratio", ">=", new(1.0), new(0.95)},
			"open_docs.documents.absent":    {"pass", "count", "==", new(0.0), new(0.0)},
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "out")
			res := openDocsJudgeTestJudge(t, c.series, "-out", out)
			if (res.err == nil) != (c.verdict == "pass") {
				t.Errorf("error %v, want verdict %s", res.err, c.verdict)
			}
			text, err := os.ReadFile(filepath.Join(out, "judge.txt"))
			if err != nil {
				t.Fatal(err)
			}
			if string(text) != res.out {
				t.Errorf("judge.txt:\n%s\nwant the printed lines:\n%s", text, res.out)
			}
			raw, err := os.ReadFile(filepath.Join(out, "open-docs-judge.json"))
			if err != nil {
				t.Fatal(err)
			}
			var doc struct {
				Verdict string                       `json:"verdict"`
				Clauses []map[string]json.RawMessage `json:"clauses"`
			}
			if err := json.Unmarshal(raw, &doc); err != nil {
				t.Fatalf("decode open-docs-judge.json: %v\n%s", err, raw)
			}
			if doc.Verdict != c.verdict {
				t.Errorf("verdict %q, want %q", doc.Verdict, c.verdict)
			}
			var ids []string
			for _, m := range doc.Clauses {
				if keys := slices.Sorted(maps.Keys(m)); !slices.Equal(keys, []string{"comparison", "id", "limit", "state", "unit", "value"}) {
					t.Errorf("measure keys %v, want comparison, id, limit, state, unit and value", keys)
				}
				var id, state, unit, comparison string
				var value, limit *float64
				for key, dst := range map[string]any{"id": &id, "state": &state, "unit": &unit, "comparison": &comparison, "value": &value, "limit": &limit} {
					if err := json.Unmarshal(m[key], dst); err != nil {
						t.Fatalf("decode %s of %s: %v", key, m["id"], err)
					}
				}
				ids = append(ids, id)

				// The state is fail exactly where the clause's line says FAIL.
				clause := map[string]string{
					"open_docs.cadence": "cadence", "open_docs.processes.ended": "processes", "open_docs.limits.missing": "limits",
					"open_docs.readings.missing": "readings", "open_docs.drive.lines_missing": "drive lines", "open_docs.reached": "reached",
					"open_docs.documents.min_share": "documents", "open_docs.documents.absent": "documents",
				}[id]
				// A documents measure fails exactly where the line names its own miss.
				miss := map[string]string{"open_docs.documents.min_share": ", below 95% (", "open_docs.documents.absent": ": no reading"}[id]
				line := ""
				if process, ok := strings.CutPrefix(id, "open_docs.memory."); ok {
					line = res.line(t, "memory: ")
					if !strings.Contains(line, process+" at ") || !strings.HasSuffix(line, " — FAIL") {
						line = ""
					}
				} else if miss != "" {
					line = res.line(t, clause+": ")
					if !strings.Contains(line, miss) {
						line = ""
					}
				} else {
					line = res.line(t, clause+": ")
				}
				if fails := strings.HasSuffix(line, " — FAIL"); fails != (state == "fail") {
					t.Errorf("%s is %s, and its line is %q", id, state, line)
				}
				w, ok := c.want[id]
				if !ok {
					continue
				}
				eq := func(a, b *float64) bool { return (a == nil && b == nil) || (a != nil && b != nil && *a == *b) }
				if state != w.state || unit != w.unit || comparison != w.comparison || !eq(value, w.value) || !eq(limit, w.limit) {
					t.Errorf("%s: state %s, unit %s, comparison %q, value %s, limit %s; want %s, %s, %q, %s and %s", id, state, unit, comparison,
						m["value"], m["limit"], w.state, w.unit, w.comparison, openDocsJudgeTestNum(w.value), openDocsJudgeTestNum(w.limit))
				}
			}
			if !slices.Equal(ids, c.ids) {
				t.Errorf("measure ids %v, want %v", ids, c.ids)
			}
		})
	}
}

// openDocsJudgeTestNum is v as JSON: null for nil.
func openDocsJudgeTestNum(v *float64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
