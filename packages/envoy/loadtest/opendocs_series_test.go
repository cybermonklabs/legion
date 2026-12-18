package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// openDocsSeriesTestStart is the drive's first dial in the tests that build their own run.
var openDocsSeriesTestStart = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

// The documents open at each reading of a run over logging-prod-ws-doc.json's lines, each 15 s
// from 2026-11-30T23:13:00Z to 23:14:45Z, counted by hand from the fixture's 68 lines by R1's rule
// (a document is open at t when one of its sockets has open <= t < close, open = time - elapsed_ms):
// every document, and person-1's. person-1's eight lines are four that close at 23:13:00.125-.126
// (rooms 252a131a, 490fe638, 1d12d2d0 and 8ee6ce6d, opened at 23:12:01-03) and four that close at
// 23:13:34.214-.216 (15fc8e5d, opened at 23:12:02.328; 8ee6ce6d, 1d12d2d0 and 490fe638, opened at
// 23:13:01.8-03.0): 5 documents at 23:13:00, 4 at 23:13:15 and 23:13:30, none after.
var (
	openDocsSeriesTestProdAll     = []int{30, 29, 29, 27, 26, 25, 24, 0}
	openDocsSeriesTestProdPerson1 = []int{5, 4, 4, 0, 0, 0, 0, 0}
)

// openDocsSeriesTestAt is the time d after openDocsSeriesTestStart in series.json's form.
func openDocsSeriesTestAt(d time.Duration) string {
	return openDocsSeriesTestStart.Add(d).Format(time.RFC3339Nano)
}

// openDocsSeriesTestSample is one good dispatch sample line of cgroup.jsonl in the cluster
// sampler's shape (cgLine) whose working set is ws, with memory_max memMax[0], or without the key
// when memMax is empty.
func openDocsSeriesTestSample(at time.Time, pod string, ws int64, memMax ...string) string {
	usage := 5e9 + at.Sub(openDocsSeriesTestStart).Microseconds()
	line := cgLine(at, "dispatch", pod, usage, 1000, "1600000 100000", ws+1<<30, 1<<30)
	if len(memMax) > 0 {
		line = strings.TrimSuffix(line, "}") + fmt.Sprintf(`,"memory_max":%q}`, memMax[0])
	}
	return line
}

// openDocsSeriesTestSamples is pod's good samples every 5 s from `from` to `to`, each of working
// set ws(at) and memory_max memMax[0] (none when memMax is empty).
func openDocsSeriesTestSamples(pod string, from, to time.Time, ws func(time.Time) int64, memMax ...string) []string {
	var out []string
	for at := from; !at.After(to); at = at.Add(5 * time.Second) {
		out = append(out, openDocsSeriesTestSample(at, pod, ws(at), memMax...))
	}
	return out
}

// openDocsSeriesTestGiB is a constant working set of 1 GiB.
func openDocsSeriesTestGiB(time.Time) int64 { return 1 << 30 }

// openDocsSeriesTestLine is a 101 access line of room by caller on dispatch-pod-a, open from open
// to close, in the extract form.
func openDocsSeriesTestLine(room, caller string, open, close time.Time) openDocsExtractLine {
	at := close.Format(time.RFC3339Nano)
	return openDocsExtractLine{Timestamp: at, Time: at, Pod: "dispatch-pod-a", Room: room, Status: 101,
		ElapsedMS: close.Sub(open).Milliseconds(), Caller: &caller}
}

// openDocsSeriesTestReport is a drive report of `documents` documents under person_prefix prefix:
// seeding from 2 minutes and seeded 1 minute before started, the first dial at started, every socket
// closed at ended, after a 30 s warm-up and a 60 s measured time, with the socket records given.
func openDocsSeriesTestReport(prefix string, started, ended time.Time, documents int, sockets ...openDocsReportSocket) openDocsReport {
	r := openDocsReport{
		PersonPrefix: prefix, WarmupS: 30, DurationS: 60,
		SeedingStarted: openDocsStamp(started.Add(-2 * time.Minute)), SeededAt: openDocsStamp(started.Add(-time.Minute)),
		Started: openDocsStamp(started), HoldingAt: openDocsStamp(started.Add(time.Second)), Ended: openDocsStamp(ended),
		Documents: []openDocsReportDocument{}, Sockets: append([]openDocsReportSocket{}, sockets...),
	}
	for d := range documents {
		r.Documents = append(r.Documents, openDocsReportDocument{ID: fmt.Sprintf("doc-%d", d), TargetBytes: 1000, Sockets: 1})
	}
	return r
}

// openDocsSeriesTestFile writes lines, one a line, to name in dir and returns its path.
func openDocsSeriesTestFile(t *testing.T, dir, name string, lines []string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// openDocsSeriesTestRunFiles writes a run's files into a directory of their own: the drive's report
// r and cgroup.jsonl of samples, and returns the flags that name them.
func openDocsSeriesTestRunFiles(t *testing.T, r openDocsReport, samples []string) []string {
	t.Helper()
	dir := t.TempDir()
	drive := filepath.Join(dir, "open-docs.json")
	if err := openDocsWriteJSON(drive, r); err != nil {
		t.Fatal(err)
	}
	return []string{"-cgroup", openDocsSeriesTestFile(t, dir, "cgroup.jsonl", samples), "-drive", drive}
}

// openDocsSeriesTestExtract writes lines as an extract file (-lines) and returns its path.
func openDocsSeriesTestExtract(t *testing.T, lines ...openDocsExtractLine) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "lines.jsonl")
	openDocsTestWriteExtract(t, path, lines, false)
	return path
}

// openDocsSeriesTestResult is one run of open-docs-series: what it returned and printed, and the
// series.json it wrote (raw is nil when it wrote none).
type openDocsSeriesTestResult struct {
	err            error
	stdout, stderr string
	raw            []byte
	series         openDocsSeries
}

// openDocsSeriesTestRun runs open-docs-series with args and an -out directory of its own.
func openDocsSeriesTestRun(t *testing.T, args ...string) openDocsSeriesTestResult {
	t.Helper()
	out := filepath.Join(t.TempDir(), "out")
	var stdout, stderr bytes.Buffer
	res := openDocsSeriesTestResult{}
	res.err = openDocsSeriesRunWith(context.Background(), append(args, "-out", out), openDocsSeriesDeps{stdout: &stdout, stderr: &stderr})
	res.stdout, res.stderr = stdout.String(), stderr.String()
	raw, err := os.ReadFile(filepath.Join(out, "series.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return res
	}
	if err != nil {
		t.Fatal(err)
	}
	res.raw = raw
	if err := json.Unmarshal(raw, &res.series); err != nil {
		t.Fatalf("decode series.json: %v\n%s", err, raw)
	}
	return res
}

// mustSeries fails the test unless the run succeeded and wrote series.json.
func (res openDocsSeriesTestResult) mustSeries(t *testing.T) openDocsSeries {
	t.Helper()
	if res.err != nil {
		t.Fatalf("open-docs-series: %v\nstderr:\n%s", res.err, res.stderr)
	}
	if res.raw == nil {
		t.Fatalf("open-docs-series wrote no series.json\nstdout:\n%s", res.stdout)
	}
	return res.series
}

// openDocsSeriesTestReadings is each of p's readings as "<at> <working_set> <limit> [limit_text]",
// null for a missing number.
func openDocsSeriesTestReadings(p openDocsProcessSeries) []string {
	num := func(v *int64) string {
		if v == nil {
			return "null"
		}
		return fmt.Sprint(*v)
	}
	var out []string
	for _, r := range p.Readings {
		s := r.At + " " + num(r.WorkingSet) + " " + num(r.Limit)
		if r.LimitText != "" {
			s += " " + r.LimitText
		}
		out = append(out, s)
	}
	return out
}

// openDocsSeriesTestCounts is the at, all and drive of each document reading.
func openDocsSeriesTestCounts(t *testing.T, s openDocsSeries) (at []string, all, drive []int) {
	t.Helper()
	for _, d := range s.Documents {
		if d.Drive == nil {
			t.Fatalf("documents reading at %s has no drive count", d.At)
		}
		at, all, drive = append(at, d.At), append(all, d.All), append(drive, *d.Drive)
	}
	return at, all, drive
}

// openDocsSeriesTestEvery15s is the instants each 15 s from `from`, n of them, in series.json's form.
func openDocsSeriesTestEvery15s(from time.Time, n int) []string {
	var out []string
	for k := range n {
		out = append(out, from.Add(time.Duration(k)*15*time.Second).Format(time.RFC3339Nano))
	}
	return out
}

// openDocsSeriesTestKeys is the sorted keys of the JSON object raw.
func openDocsSeriesTestKeys(t *testing.T, raw json.RawMessage) []string {
	t.Helper()
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return slices.Sorted(maps.Keys(obj))
}

// openDocsSeriesTestRawReadings is each process's readings in series.json as raw JSON objects.
func openDocsSeriesTestRawReadings(t *testing.T, raw []byte) [][]map[string]json.RawMessage {
	t.Helper()
	var doc struct {
		Processes []struct {
			Readings []map[string]json.RawMessage `json:"readings"`
		} `json:"processes"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode series.json: %v", err)
	}
	var out [][]map[string]json.RawMessage
	for _, p := range doc.Processes {
		out = append(out, p.Readings)
	}
	return out
}

// TestOpenDocsSeriesTakesTheHighestSampleOfEachInterval: from 5 s samples of 1 GiB, the reading at
// each t = started + 15 s·k is the highest good sample in (t − 15 s, t]: a 3 GiB spike at +22 s,
// between the readings at +15 s and +30 s, is kept in the one at +30 s, and a 2 GiB sample exactly
// at +45 s is that reading's and not the next one's.
func TestOpenDocsSeriesTakesTheHighestSampleOfEachInterval(t *testing.T) {
	s := openDocsSeriesTestStart
	ws := func(at time.Time) int64 {
		if at.Equal(s.Add(22 * time.Second)) {
			return 3 << 30
		}
		return 1 << 30
	}
	const limit = "34359738368"
	samples := openDocsSeriesTestSamples("dispatch-pod-a", s.Add(-13*time.Second), s.Add(57*time.Second), ws, limit)
	samples = append(samples, openDocsSeriesTestSample(s.Add(45*time.Second), "dispatch-pod-a", 2<<30, limit))
	args := openDocsSeriesTestRunFiles(t, openDocsSeriesTestReport("opendocs", s, s.Add(time.Minute), 1), samples)
	args = append(args, "-lines", openDocsSeriesTestExtract(t,
		openDocsSeriesTestLine("doc-0", "opendocs-0-0", s.Add(-time.Second), s.Add(61*time.Second))))

	series := openDocsSeriesTestRun(t, args...).mustSeries(t)
	if len(series.Processes) != 1 {
		t.Fatalf("processes %+v, want dispatch-pod-a alone", series.Processes)
	}
	p := series.Processes[0]
	want := []string{
		openDocsSeriesTestAt(0) + " 1073741824 " + limit,
		openDocsSeriesTestAt(15*time.Second) + " 1073741824 " + limit,
		openDocsSeriesTestAt(30*time.Second) + " 3221225472 " + limit,
		openDocsSeriesTestAt(45*time.Second) + " 2147483648 " + limit,
		openDocsSeriesTestAt(60*time.Second) + " 1073741824 " + limit,
	}
	if got := openDocsSeriesTestReadings(p); !slices.Equal(got, want) {
		t.Errorf("readings:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if p.Name != "dispatch-pod-a" || p.First != openDocsSeriesTestAt(-13*time.Second) || p.Last != openDocsSeriesTestAt(57*time.Second) || p.Ended != "running" {
		t.Errorf("process %s first %s last %s ended %s; want dispatch-pod-a, %s, %s, running",
			p.Name, p.First, p.Last, p.Ended, openDocsSeriesTestAt(-13*time.Second), openDocsSeriesTestAt(57*time.Second))
	}
}

// TestOpenDocsSeriesReadsMemoryMaxAsTheLimit: a reading's limit is the memory_max of the sample it
// takes, as an integer: the highest sample of (0, 15 s] carries 21 GiB while the others carry 32 GiB;
// the samples of (15 s, 30 s] have no memory_max (a sampler from before the field), so that reading
// has limit null and no limit_text; a failed read in (30 s, 45 s], whose memory_max is "", is no sample.
func TestOpenDocsSeriesReadsMemoryMaxAsTheLimit(t *testing.T) {
	s := openDocsSeriesTestStart
	const limit32, limit21 = "34359738368", "22548578304"
	var samples []string
	for at := s.Add(-13 * time.Second); !at.After(s.Add(42 * time.Second)); at = at.Add(5 * time.Second) {
		switch off := at.Sub(s); {
		case off == 7*time.Second:
			samples = append(samples, openDocsSeriesTestSample(at, "dispatch-pod-a", 2<<30, limit21))
		case off > 15*time.Second && off <= 30*time.Second:
			samples = append(samples, openDocsSeriesTestSample(at, "dispatch-pod-a", 1<<30))
		default:
			samples = append(samples, openDocsSeriesTestSample(at, "dispatch-pod-a", 1<<30, limit32))
		}
	}
	samples = append(samples, fmt.Sprintf(`{"at":"%s","role":"dispatch","pod":"dispatch-pod-a","container":"dispatch","error":"exec: container not found","memory_max":""}`,
		s.Add(40*time.Second).Format(time.RFC3339Nano)))
	args := openDocsSeriesTestRunFiles(t, openDocsSeriesTestReport("opendocs", s, s.Add(45*time.Second), 1), samples)
	args = append(args, "-lines", openDocsSeriesTestExtract(t,
		openDocsSeriesTestLine("doc-0", "opendocs-0-0", s.Add(-time.Second), s.Add(46*time.Second))))

	res := openDocsSeriesTestRun(t, args...)
	series := res.mustSeries(t)
	if len(series.Processes) != 1 {
		t.Fatalf("processes %+v, want dispatch-pod-a alone", series.Processes)
	}
	want := []string{
		openDocsSeriesTestAt(0) + " 1073741824 " + limit32,
		openDocsSeriesTestAt(15*time.Second) + " 2147483648 " + limit21,
		openDocsSeriesTestAt(30*time.Second) + " 1073741824 null",
		openDocsSeriesTestAt(45*time.Second) + " 1073741824 " + limit32,
	}
	if got := openDocsSeriesTestReadings(series.Processes[0]); !slices.Equal(got, want) {
		t.Errorf("readings:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	raw := openDocsSeriesTestRawReadings(t, res.raw)
	for i, r := range raw[0] {
		if _, ok := r["limit_text"]; ok {
			t.Errorf("reading %d has limit_text %s; a number or an absent memory_max has none", i, r["limit_text"])
		}
	}
	if string(raw[0][2]["limit"]) != "null" {
		t.Errorf("the reading of samples with no memory_max has limit %s, want null", raw[0][2]["limit"])
	}
}

// TestOpenDocsSeriesTakesMaxAsAMissingLimit: cgroup v2's memory.max reads "max" when the container
// has no memory limit (the kernel's cgroup v2 documentation, memory.max: "The default is 'max'").
// Samples of that hand line give readings with their working set, limit null and limit_text "max".
func TestOpenDocsSeriesTakesMaxAsAMissingLimit(t *testing.T) {
	s := openDocsSeriesTestStart
	samples := openDocsSeriesTestSamples("dispatch-pod-a", s.Add(-13*time.Second), s.Add(27*time.Second), openDocsSeriesTestGiB, "max")
	args := openDocsSeriesTestRunFiles(t, openDocsSeriesTestReport("opendocs", s, s.Add(30*time.Second), 1), samples)
	args = append(args, "-lines", openDocsSeriesTestExtract(t,
		openDocsSeriesTestLine("doc-0", "opendocs-0-0", s.Add(-time.Second), s.Add(31*time.Second))))

	res := openDocsSeriesTestRun(t, args...)
	series := res.mustSeries(t)
	if len(series.Processes) != 1 {
		t.Fatalf("processes %+v, want dispatch-pod-a alone", series.Processes)
	}
	want := []string{
		openDocsSeriesTestAt(0) + " 1073741824 null max",
		openDocsSeriesTestAt(15*time.Second) + " 1073741824 null max",
		openDocsSeriesTestAt(30*time.Second) + " 1073741824 null max",
	}
	if got := openDocsSeriesTestReadings(series.Processes[0]); !slices.Equal(got, want) {
		t.Errorf("readings:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for i, r := range openDocsSeriesTestRawReadings(t, res.raw)[0] {
		if string(r["limit"]) != "null" || string(r["limit_text"]) != `"max"` {
			t.Errorf("reading %d: limit %s, limit_text %s; want null and \"max\"", i, r["limit"], r["limit_text"])
		}
	}
}

// TestOpenDocsSeriesCountsBothCounts: the run's access lines from Cloud Logging (the captured page
// logging-prod-ws-doc.json through a fake server), read with the filter of the copy's namespace, the
// run's pod label and Dispatch's container over seeding_started to ended + -log-settle (2m), give at
// each reading every document open (all) and the drive's (drive): with the drive's person_prefix
// person-1, the documents of the lines whose caller is person-1, a strict subset of all, as counted
// by hand (openDocsSeriesTestProdPerson1).
func TestOpenDocsSeriesCountsBothCounts(t *testing.T) {
	page, err := os.ReadFile(filepath.Join("testdata", "opendocs", "logging-prod-ws-doc.json"))
	if err != nil {
		t.Fatal(err)
	}
	var asked []openDocsLogListRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req openDocsLogListRequest
		if r.Method != http.MethodPost || r.URL.Path != "/v2/entries:list" || json.NewDecoder(r.Body).Decode(&req) != nil {
			http.Error(w, "not entries:list", http.StatusBadRequest)
			return
		}
		asked = append(asked, req)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(page)
	}))
	defer srv.Close()

	started := openDocsTestMustTime(t, "2026-11-30T23:13:00Z")
	ended := started.Add(105 * time.Second)
	report := openDocsSeriesTestReport("person-1", started, ended, 5,
		openDocsReportSocket{Doc: "15fc8e5d-7df2-4cdc-b997-9ed9fbf3a78c", Caller: "person-1", Process: "dispatch-pod-b",
			Opened: "2026-11-30T23:12:02.400000Z", Closed: "2026-11-30T23:13:34.300000Z"},
		openDocsReportSocket{Doc: "8ee6ce6d-189f-4792-8f6b-9e3d4f983e51", Caller: "person-1", Process: "dispatch-pod-a",
			Opened: "2026-11-30T23:13:01.900000Z", Closed: "2026-11-30T23:13:34.250000Z"})
	samples := append(
		openDocsSeriesTestSamples("dispatch-pod-a", started.Add(-13*time.Second), ended.Add(-3*time.Second), openDocsSeriesTestGiB, "22548578304"),
		openDocsSeriesTestSamples("dispatch-pod-b", started.Add(-12*time.Second), ended.Add(-2*time.Second), openDocsSeriesTestGiB, "22548578304")...)
	args := openDocsSeriesTestRunFiles(t, report, samples)
	res := openDocsSeriesTestRun(t, append(args, "-project", "example-project", "-namespace", "loadtest", "-run", "run-1", "-api", srv.URL)...)
	series := res.mustSeries(t)

	if len(asked) != 1 {
		t.Fatalf("entries:list requests %d, want 1", len(asked))
	}
	if !slices.Equal(asked[0].ResourceNames, []string{"projects/example-project"}) {
		t.Errorf("resourceNames %v, want [projects/example-project]", asked[0].ResourceNames)
	}
	for _, part := range []string{
		`resource.labels.namespace_name="loadtest"`,
		`resource.labels.container_name="envoy-dispatch"`,
		`labels."k8s-pod/dispatch-loadtest/run"="run-1"`,
		`(textPayload:"route=/ws/doc/{room}" OR jsonPayload.route="/ws/doc/{room}")`,
		`timestamp>="2026-11-30T23:11:00Z"`,
		`timestamp<"2026-11-30T23:16:45Z"`,
	} {
		if !strings.Contains(asked[0].Filter, part) {
			t.Errorf("filter %s has no %s", asked[0].Filter, part)
		}
	}

	at, all, drive := openDocsSeriesTestCounts(t, series)
	if want := openDocsSeriesTestEvery15s(started, 8); !slices.Equal(at, want) {
		t.Errorf("readings at %v, want %v", at, want)
	}
	if !slices.Equal(all, openDocsSeriesTestProdAll) || !slices.Equal(drive, openDocsSeriesTestProdPerson1) {
		t.Errorf("all %v, drive %v; want %v and %v", all, drive, openDocsSeriesTestProdAll, openDocsSeriesTestProdPerson1)
	}
	if d := series.Drive; d == nil || d.CallerPrefix != "person-1" || d.Sockets != 2 || d.LinesMissing != 0 {
		t.Errorf("drive %+v, want caller_prefix person-1 and both sockets' lines", series.Drive)
	}
	if strings.Contains(res.stdout, "lines missing") {
		t.Errorf("stdout names missing lines when every socket has its line:\n%s", res.stdout)
	}
	if len(series.Processes) != 2 || series.Processes[0].Name != "dispatch-pod-a" || series.Processes[1].Name != "dispatch-pod-b" {
		t.Errorf("processes %+v, want dispatch-pod-a and dispatch-pod-b", series.Processes)
	}
}

// TestOpenDocsSeriesCountsTheCopysDriveLines: the cluster copy's own access lines from Cloud
// Logging (the captured page logging-copy-ws-doc.json through a fake server: the 49 socket lines of
// a run of the drive alone at multiple 1, each caller opendocs-<d>-<k>), read with the filter of
// the copy's namespace and the run's pod label, give the drive's count equal to every document's at
// each reading. Counted by hand with jq from the fixture (open = time − elapsed_ms, close = time):
// the 49 sockets, to 35 rooms, open from 22:31:47.483 to 22:31:47.562 and close from 22:36:47.475
// to 22:36:47.527, so of the 21 readings from the drive's started (22:31:47.474527, its first dial)
// to its ended (22:36:47.478047) the first counts none and each of the other 20 counts 35. The
// drive's report holds a socket record of each line's room and caller, closed at ended, so no
// record misses its line.
func TestOpenDocsSeriesCountsTheCopysDriveLines(t *testing.T) {
	const namespace, run, runLabel = "loadtest", "lt-20261202t220658-0d02", "k8s-pod/dispatch-loadtest/run"
	page, err := os.ReadFile(filepath.Join("testdata", "opendocs", "logging-copy-ws-doc.json"))
	if err != nil {
		t.Fatal(err)
	}
	var asked []openDocsLogListRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req openDocsLogListRequest
		if r.Method != http.MethodPost || r.URL.Path != "/v2/entries:list" || json.NewDecoder(r.Body).Decode(&req) != nil {
			http.Error(w, "not entries:list", http.StatusBadRequest)
			return
		}
		asked = append(asked, req)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(page)
	}))
	defer srv.Close()

	// The drive's socket records: one of each captured line's room and caller, read from the fields
	// of its text.
	var captured struct {
		Entries []struct {
			TextPayload string `json:"textPayload"`
			Resource    struct {
				Labels struct {
					NamespaceName string `json:"namespace_name"`
				} `json:"labels"`
			} `json:"resource"`
			Labels map[string]string `json:"labels"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(page, &captured); err != nil {
		t.Fatal(err)
	}
	started := openDocsTestMustTime(t, "2026-12-02T22:31:47.474527Z")
	ended := openDocsTestMustTime(t, "2026-12-02T22:36:47.478047Z")
	var sockets []openDocsReportSocket
	for i, e := range captured.Entries {
		if e.Resource.Labels.NamespaceName != namespace || e.Labels[runLabel] != run {
			t.Fatalf("entry %d is of namespace %q and run %q, want %s and %s", i, e.Resource.Labels.NamespaceName, e.Labels[runLabel], namespace, run)
		}
		s := openDocsReportSocket{Process: "dispatch-pod-a", Opened: *openDocsStamp(started), Closed: *openDocsStamp(ended)}
		for _, field := range strings.Fields(e.TextPayload) {
			if room, ok := strings.CutPrefix(field, "path=/ws/doc/"); ok {
				s.Doc = room
			} else if caller, ok := strings.CutPrefix(field, "caller="); ok {
				s.Caller = caller
			}
		}
		if s.Doc == "" || !strings.HasPrefix(s.Caller, "opendocs-") {
			t.Fatalf("entry %d has no room or no caller of the drive: %s", i, e.TextPayload)
		}
		sockets = append(sockets, s)
	}
	if len(sockets) != 49 {
		t.Fatalf("the captured page holds %d socket lines, want 49", len(sockets))
	}
	report := openDocsSeriesTestReport("opendocs", started, ended, 35, sockets...)
	samples := openDocsSeriesTestSamples("dispatch-pod-a", started.Add(-13*time.Second), ended.Add(-3*time.Second), openDocsSeriesTestGiB, "34359738368")
	args := openDocsSeriesTestRunFiles(t, report, samples)
	res := openDocsSeriesTestRun(t, append(args, "-project", "example-project", "-namespace", namespace, "-run", run, "-api", srv.URL)...)
	series := res.mustSeries(t)

	if len(asked) != 1 {
		t.Fatalf("entries:list requests %d, want 1", len(asked))
	}
	for _, part := range []string{
		fmt.Sprintf(`resource.labels.namespace_name=%q`, namespace),
		fmt.Sprintf(`labels.%q=%q`, runLabel, run),
	} {
		if !strings.Contains(asked[0].Filter, part) {
			t.Errorf("filter %s has no %s", asked[0].Filter, part)
		}
	}

	at, all, drive := openDocsSeriesTestCounts(t, series)
	want := append([]int{0}, slices.Repeat([]int{35}, 20)...)
	if wantAt := openDocsSeriesTestEvery15s(started, 21); !slices.Equal(at, wantAt) {
		t.Errorf("readings at %v, want %v", at, wantAt)
	}
	if !slices.Equal(all, want) || !slices.Equal(drive, all) {
		t.Errorf("all %v, drive %v; want both %v", all, drive, want)
	}
	if d := series.Drive; d == nil || d.CallerPrefix != "opendocs" || d.Sockets != 49 || d.LinesMissing != 0 {
		t.Errorf("drive %+v, want caller_prefix opendocs and each of the 49 sockets' lines", series.Drive)
	}
	if strings.Contains(res.stdout, "lines missing") {
		t.Errorf("stdout names missing lines when every socket has its line:\n%s", res.stdout)
	}
}

// TestOpenDocsSeriesCountsBothCountsFromLinesWithCallers: an extract with callers (-lines) counts
// by hand. Lines, from started (s), with the drive's person_prefix opendocs: doc-1 by opendocs-0-0
// over [s−5, s+40) and by person-2 over [s+10, s+50); doc-2 by opendocs-1-0 over [s+10, s+20) and
// opendocs-1-1 over [s+12, s+35); doc-3 by opendocsx-0-0 (another prefix) over [s−5, s+50); doc-4 by
// opendocs itself over [s+25, s+60); doc-5 refused (503) over [s+14, s+16); doc-6 by person-3 over
// [s+30, s+31); doc-7 by opendocs-2-0 over [s, s+15).
func TestOpenDocsSeriesCountsBothCountsFromLinesWithCallers(t *testing.T) {
	s := openDocsSeriesTestStart
	sec := func(n int) time.Time { return s.Add(time.Duration(n) * time.Second) }
	refused := openDocsSeriesTestLine("doc-5", "person-2", sec(14), sec(16))
	refused.Status = 503
	lines := openDocsSeriesTestExtract(t,
		openDocsSeriesTestLine("doc-1", "opendocs-0-0", sec(-5), sec(40)),
		openDocsSeriesTestLine("doc-1", "person-2", sec(10), sec(50)),
		openDocsSeriesTestLine("doc-2", "opendocs-1-0", sec(10), sec(20)),
		openDocsSeriesTestLine("doc-2", "opendocs-1-1", sec(12), sec(35)),
		openDocsSeriesTestLine("doc-3", "opendocsx-0-0", sec(-5), sec(50)),
		openDocsSeriesTestLine("doc-4", "opendocs", sec(25), sec(60)),
		refused,
		openDocsSeriesTestLine("doc-6", "person-3", sec(30), sec(31)),
		openDocsSeriesTestLine("doc-7", "opendocs-2-0", sec(0), sec(15)),
	)
	samples := openDocsSeriesTestSamples("dispatch-pod-a", sec(-13), sec(42), openDocsSeriesTestGiB, "34359738368")
	args := openDocsSeriesTestRunFiles(t, openDocsSeriesTestReport("opendocs", s, sec(45), 4), samples)
	series := openDocsSeriesTestRun(t, append(args, "-lines", lines)...).mustSeries(t)

	at, all, drive := openDocsSeriesTestCounts(t, series)
	// s: doc-1, doc-3, doc-7 (drive: 1, 7). s+15: doc-1, doc-2, doc-3; doc-7 closed at s+15 and doc-5
	// was refused (drive: 1, 2). s+30: doc-1, 2, 3, 4, 6 (drive: 1, 2, 4). s+45: doc-1 by person-2,
	// doc-3, doc-4 (drive: 4).
	wantAll, wantDrive := []int{3, 3, 5, 3}, []int{2, 2, 3, 1}
	if want := openDocsSeriesTestEvery15s(s, 4); !slices.Equal(at, want) {
		t.Errorf("readings at %v, want %v", at, want)
	}
	if !slices.Equal(all, wantAll) || !slices.Equal(drive, wantDrive) {
		t.Errorf("all %v, drive %v; want %v and %v", all, drive, wantAll, wantDrive)
	}
}

// TestOpenDocsSeriesReadsDispatchsOwnStderr: Dispatch's own stderr text, as kubectl logs prints it
// (fixture access-log-raw.txt), read through -access-log dispatch-pod-a=<file>, counts by hand with
// the drive's person_prefix person-4: person-4's eleven lines close at 17:52:31.628-.632, opened at
// 17:51:32.7-34.5; person-1 holds room 07b4d282 to 17:51:42.235 and again from 17:51:43.340 to
// 17:52:42.233; person-6 and person-8 hold one room each from 17:51:25 to 17:52:24.
func TestOpenDocsSeriesReadsDispatchsOwnStderr(t *testing.T) {
	log := filepath.Join("testdata", "opendocs", "access-log-raw.txt")
	started := openDocsTestMustTime(t, "2026-12-02T17:51:00Z")
	ended := started.Add(105 * time.Second)
	samples := openDocsSeriesTestSamples("dispatch-pod-a", started.Add(-13*time.Second), ended.Add(-3*time.Second), openDocsSeriesTestGiB, "34359738368")
	args := openDocsSeriesTestRunFiles(t, openDocsSeriesTestReport("person-4", started, ended, 11), samples)
	series := openDocsSeriesTestRun(t, append(args, "-access-log", "dispatch-pod-a="+log)...).mustSeries(t)

	at, all, drive := openDocsSeriesTestCounts(t, series)
	wantAll, wantDrive := []int{1, 1, 3, 14, 14, 14, 12, 0}, []int{0, 0, 0, 11, 11, 11, 11, 0}
	if want := openDocsSeriesTestEvery15s(started, 8); !slices.Equal(at, want) {
		t.Errorf("readings at %v, want %v", at, want)
	}
	if !slices.Equal(all, wantAll) || !slices.Equal(drive, wantDrive) {
		t.Errorf("all %v, drive %v; want %v and %v", all, drive, wantAll, wantDrive)
	}
	if !strings.Contains(series.Source, log) {
		t.Errorf("source %q does not name %s", series.Source, log)
	}
}

// TestOpenDocsSeriesRefusesLinesWithNoCallerForADrive: the drive's count needs each line's caller,
// so a line source whose socket lines carry none (the extract of the copy kept on this issue, or
// stderr text without caller=) is refused, naming the file, and no series.json is written.
func TestOpenDocsSeriesRefusesLinesWithNoCallerForADrive(t *testing.T) {
	s := openDocsSeriesTestStart
	dir := t.TempDir()
	noCaller := openDocsSeriesTestLine("doc-0", "", s.Add(-time.Second), s.Add(20*time.Second))
	noCaller.Caller = nil
	extract := filepath.Join(dir, "kept.jsonl")
	openDocsTestWriteExtract(t, extract, []openDocsExtractLine{noCaller}, false)
	stderrText := openDocsSeriesTestFile(t, dir, "dispatch-pod-b.log", []string{
		`time=2026-12-01T10:00:20Z level=INFO msg="dispatch: request" method=GET route=/ws/doc/{room} path=/ws/doc/doc-0 caller_kind=user status=101 elapsed_ms=21000`,
	})
	withCallers := filepath.Join("testdata", "opendocs", "access-log-raw.txt")
	samples := openDocsSeriesTestSamples("dispatch-pod-a", s.Add(-13*time.Second), s.Add(27*time.Second), openDocsSeriesTestGiB, "34359738368")
	files := openDocsSeriesTestRunFiles(t, openDocsSeriesTestReport("opendocs", s, s.Add(30*time.Second), 1), samples)

	for _, c := range []struct {
		name, refused string
		args          []string
	}{
		{"an extract without callers", extract, []string{"-lines", extract}},
		{"stderr text without callers", stderrText, []string{"-access-log", "dispatch-pod-a=" + withCallers, "-access-log", "dispatch-pod-b=" + stderrText}},
	} {
		t.Run(c.name, func(t *testing.T) {
			res := openDocsSeriesTestRun(t, append(slices.Clone(files), c.args...)...)
			if res.err == nil || !strings.Contains(res.err.Error(), c.refused) || !strings.Contains(res.err.Error(), "caller") {
				t.Fatalf("error %v, want a refusal naming %s and the missing caller", res.err, c.refused)
			}
			if strings.Contains(res.err.Error(), withCallers) {
				t.Errorf("the refusal %q names %s, whose lines carry callers", res.err, withCallers)
			}
			if res.raw != nil {
				t.Errorf("a refused run wrote series.json:\n%s", res.raw)
			}
		})
	}
}

// TestOpenDocsSeriesMarksAnEndFromTheSnapshots: each process's end, over a run from s to s+60 s,
// from the container snapshots of cluster.sh (role, pod, container, restartCount,
// lastState.terminated.reason) and from its samples.
func TestOpenDocsSeriesMarksAnEndFromTheSnapshots(t *testing.T) {
	s := openDocsSeriesTestStart
	sec := func(n int) time.Time { return s.Add(time.Duration(n) * time.Second) }
	podA := func(from, to int) []string {
		return openDocsSeriesTestSamples("dispatch-pod-a", sec(from), sec(to), openDocsSeriesTestGiB, "34359738368")
	}
	line := func(role, pod, container string, restarts int, reason string) string {
		return fmt.Sprintf("%s\t%s\t%s\t%d\t%s", role, pod, container, restarts, reason)
	}
	a := func(restarts int, reason string) string {
		return line("dispatch", "dispatch-pod-a", "envoy-dispatch", restarts, reason)
	}
	pprof := func(restarts int, reason string) string {
		return line("pprof", "dispatch-pod-a", "pprof", restarts, reason)
	}
	for _, c := range []struct {
		name          string
		before, after []string
		samples       []string
		want          map[string]string
	}{
		{"restartCount rose", []string{a(0, "-"), pprof(0, "-")}, []string{a(1, "Error"), pprof(0, "-")},
			podA(-13, 57), map[string]string{"dispatch-pod-a": "restart"}},
		{"restartCount rose, lastState.terminated.reason OOMKilled", []string{a(0, "-"), pprof(0, "-")}, []string{a(1, "OOMKilled"), pprof(0, "-")},
			podA(-13, 57), map[string]string{"dispatch-pod-a": "oom_killed"}},
		{"OOMKilled before the run, restartCount unchanged", []string{a(2, "OOMKilled")}, []string{a(2, "OOMKilled")},
			podA(-13, 57), map[string]string{"dispatch-pod-a": "running"}},
		{"the pod's pprof container restarted", []string{a(0, "-"), pprof(0, "-")}, []string{a(0, "-"), pprof(3, "OOMKilled")},
			podA(-13, 57), map[string]string{"dispatch-pod-a": "running"}},
		{"the pod replaced", []string{a(0, "-")}, []string{line("dispatch", "dispatch-pod-b", "envoy-dispatch", 0, "-")},
			append(podA(-13, 57), openDocsSeriesTestSamples("dispatch-pod-b", sec(52), sec(57), openDocsSeriesTestGiB, "34359738368")...),
			map[string]string{"dispatch-pod-a": "gone", "dispatch-pod-b": "running"}},
		{"samples stop 33 s before the end, no snapshots", nil, nil,
			podA(-13, 27), map[string]string{"dispatch-pod-a": "gone"}},
		{"samples stop 30 s before the end, no snapshots", nil, nil,
			podA(-10, 30), map[string]string{"dispatch-pod-a": "running"}},
		{"samples stop 33 s before the end, snapshots unchanged", []string{a(0, "-")}, []string{a(0, "-")},
			podA(-13, 27), map[string]string{"dispatch-pod-a": "gone"}},
		{"nothing changed", []string{a(0, "-"), pprof(0, "-")}, []string{a(0, "-"), pprof(0, "-")},
			podA(-13, 57), map[string]string{"dispatch-pod-a": "running"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			args := openDocsSeriesTestRunFiles(t, openDocsSeriesTestReport("opendocs", s, sec(60), 1), c.samples)
			args = append(args, "-lines", openDocsSeriesTestExtract(t, openDocsSeriesTestLine("doc-0", "opendocs-0-0", sec(-1), sec(61))))
			if c.before != nil {
				dir := t.TempDir()
				args = append(args,
					"-snapshot-before", openDocsSeriesTestFile(t, dir, "containers-before.tsv", c.before),
					"-snapshot-after", openDocsSeriesTestFile(t, dir, "containers-after.tsv", c.after))
			}
			series := openDocsSeriesTestRun(t, args...).mustSeries(t)
			got := map[string]string{}
			for _, p := range series.Processes {
				got[p.Name] = p.Ended
			}
			if fmt.Sprint(got) != fmt.Sprint(c.want) {
				t.Errorf("ends %v, want %v", got, c.want)
			}
		})
	}
}

// TestOpenDocsSeriesSpansAProcessTheSnapshotsName: over a run from s to s+60 s, a process's life
// runs from the first reading when the snapshot before the drive names its pod, else from its
// first good sample, and to the last reading when the snapshot after the drive names it, else to
// its last good sample; each reading whose interval (t − 15 s, t] overlaps the life is in the
// series, null where the interval holds no good sample. A pod a snapshot names and of which
// cgroup.jsonl holds no good sample is a process with every reading null, first and last "" and
// its end from the snapshots alone. Without the snapshots, a process the sampler names lives over
// the whole run, null where the sampler read nothing of it.
func TestOpenDocsSeriesSpansAProcessTheSnapshotsName(t *testing.T) {
	s := openDocsSeriesTestStart
	sec := func(n int) time.Time { return s.Add(time.Duration(n) * time.Second) }
	at := func(n int) string { return openDocsSeriesTestAt(time.Duration(n) * time.Second) }
	sampled := func(pod string, from, to int) []string {
		return openDocsSeriesTestSamples(pod, sec(from), sec(to), openDocsSeriesTestGiB, "34359738368")
	}
	snapshot := func(pod string, restarts int, reason string) string {
		return fmt.Sprintf("dispatch\t%s\tenvoy-dispatch\t%d\t%s", pod, restarts, reason)
	}
	a, b := snapshot("dispatch-pod-a", 0, "-"), snapshot("dispatch-pod-b", 0, "-")
	// read is a reading of 1 GiB of 32 GiB at each of secs, and null a missing one.
	read := func(secs ...int) []string {
		var out []string
		for _, n := range secs {
			out = append(out, at(n)+" 1073741824 34359738368")
		}
		return out
	}
	null := func(secs ...int) []string {
		var out []string
		for _, n := range secs {
			out = append(out, at(n)+" null null")
		}
		return out
	}
	process := func(name, first, last, ended string, readings ...[]string) string {
		return fmt.Sprintf("%s first %q last %q ended %s: %s", name, first, last, ended, strings.Join(slices.Concat(readings...), ", "))
	}
	every := []int{0, 15, 30, 45, 60}
	// wholeA is dispatch-pod-a sampled each 5 s from s−13 s to s+57 s, running.
	wholeA := process("dispatch-pod-a", at(-13), at(57), "running", read(every...))
	for _, c := range []struct {
		name          string
		before, after []string
		samples       []string
		want          []string
	}{
		{"both snapshots name it, its reads fail until s+20 s", []string{a}, []string{a}, sampled("dispatch-pod-a", 20, 57),
			[]string{process("dispatch-pod-a", at(20), at(55), "running", null(0, 15), read(30, 45, 60))}},
		{"only the snapshot after names it, sampled from s+20 s", nil, []string{a}, sampled("dispatch-pod-a", 20, 57),
			[]string{process("dispatch-pod-a", at(20), at(55), "running", read(30, 45, 60))}},
		{"only the snapshot before names it, sampled until s+27 s", []string{a}, nil, sampled("dispatch-pod-a", -13, 27),
			[]string{process("dispatch-pod-a", at(-13), at(27), "gone", read(0, 15, 30))}},
		{"both name a second pod the sampler never read", []string{a, b}, []string{a, b}, sampled("dispatch-pod-a", -13, 57),
			[]string{wholeA, process("dispatch-pod-b", "", "", "running", null(every...))}},
		{"only the snapshot before names a pod never read", []string{a, b}, []string{a}, sampled("dispatch-pod-a", -13, 57),
			[]string{wholeA, process("dispatch-pod-b", "", "", "gone", null(0))}},
		{"only the snapshot after names a pod never read", []string{a}, []string{a, b}, sampled("dispatch-pod-a", -13, 57),
			[]string{wholeA, process("dispatch-pod-b", "", "", "running", null(60))}},
		{"a pod never read whose restartCount rose, OOMKilled", []string{a, b}, []string{a, snapshot("dispatch-pod-b", 1, "OOMKilled")},
			sampled("dispatch-pod-a", -13, 57), []string{wholeA, process("dispatch-pod-b", "", "", "oom_killed", null(every...))}},
		{"no snapshots, sampled from s+20 s", nil, nil, sampled("dispatch-pod-a", 20, 57),
			[]string{process("dispatch-pod-a", at(20), at(55), "running", null(0, 15), read(30, 45, 60))}},
	} {
		t.Run(c.name, func(t *testing.T) {
			args := openDocsSeriesTestRunFiles(t, openDocsSeriesTestReport("opendocs", s, sec(60), 1), c.samples)
			args = append(args, "-lines", openDocsSeriesTestExtract(t, openDocsSeriesTestLine("doc-0", "opendocs-0-0", sec(-1), sec(61))))
			if c.before != nil || c.after != nil {
				dir := t.TempDir()
				args = append(args,
					"-snapshot-before", openDocsSeriesTestFile(t, dir, "containers-before.tsv", c.before),
					"-snapshot-after", openDocsSeriesTestFile(t, dir, "containers-after.tsv", c.after))
			}
			series := openDocsSeriesTestRun(t, args...).mustSeries(t)
			var got []string
			for _, p := range series.Processes {
				got = append(got, process(p.Name, p.First, p.Last, p.Ended, openDocsSeriesTestReadings(p)))
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("processes\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(c.want, "\n  "))
			}
		})
	}
}

// TestOpenDocsSeriesNamesADriveSocketWithNoLine: each socket record of the drive's report needs an
// access line of its room and caller that closes within 30 s of its closed, each line matched once.
// With every record closed at s+40 s: doc-a's line closes 0.2 s later and doc-b's 20 s earlier
// (matched); doc-c's 31 s earlier, doc-d's line is another caller's, and doc-e has one line for two
// records (closed at s+40 s and s+50 s), so three are missing, and doc-f's record never closed: 4 of
// 7. The counts come from the lines alone: at s+30 s the drive's documents are doc-a and doc-e,
// though the records of doc-d and doc-f say they were open.
func TestOpenDocsSeriesNamesADriveSocketWithNoLine(t *testing.T) {
	s := openDocsSeriesTestStart
	sec := func(n float64) time.Time { return s.Add(time.Duration(n * float64(time.Second))) }
	stamp := func(n float64) string { return *openDocsStamp(sec(n)) }
	record := func(doc, caller string, closed float64) openDocsReportSocket {
		return openDocsReportSocket{Doc: doc, Caller: caller, Process: "dispatch-pod-a", Opened: stamp(-10), Closed: stamp(closed)}
	}
	never := record("doc-f", "opendocs-5-0", 0)
	never.Closed = ""
	report := openDocsSeriesTestReport("opendocs", s, sec(60), 6,
		record("doc-a", "opendocs-0-0", 40),
		record("doc-b", "opendocs-1-0", 40),
		record("doc-c", "opendocs-2-0", 40),
		record("doc-d", "opendocs-3-0", 40),
		record("doc-e", "opendocs-4-0", 40),
		record("doc-e", "opendocs-4-0", 50),
		never)
	lines := openDocsSeriesTestExtract(t,
		openDocsSeriesTestLine("doc-a", "opendocs-0-0", sec(-9.8), sec(40.2)),
		openDocsSeriesTestLine("doc-b", "opendocs-1-0", sec(-10), sec(20)),
		openDocsSeriesTestLine("doc-c", "opendocs-2-0", sec(-10), sec(9)),
		openDocsSeriesTestLine("doc-d", "person-2", sec(-10), sec(40)),
		openDocsSeriesTestLine("doc-e", "opendocs-4-0", sec(-10), sec(45)),
	)
	samples := openDocsSeriesTestSamples("dispatch-pod-a", sec(-13), sec(57), openDocsSeriesTestGiB, "34359738368")
	args := openDocsSeriesTestRunFiles(t, report, samples)
	res := openDocsSeriesTestRun(t, append(args, "-lines", lines)...)
	series := res.mustSeries(t)

	if d := series.Drive; d == nil || d.Sockets != 7 || d.LinesMissing != 4 {
		t.Errorf("drive %+v, want sockets 7 and lines_missing 4", series.Drive)
	}
	if !strings.Contains(res.stdout, "lines missing: 4 of the drive's 7 sockets") {
		t.Errorf("stdout does not name the missing lines:\n%s", res.stdout)
	}
	_, all, drive := openDocsSeriesTestCounts(t, series)
	wantAll, wantDrive := []int{5, 4, 3, 0, 0}, []int{4, 3, 2, 0, 0}
	if !slices.Equal(all, wantAll) || !slices.Equal(drive, wantDrive) {
		t.Errorf("all %v, drive %v; want %v and %v", all, drive, wantAll, wantDrive)
	}
}

// TestOpenDocsSeriesWritesTheRunForm: series.json of a run holds the run form, schema 1: kind run,
// the 15 s cadence of memory and documents, the drive's documents as the target, the measured window
// from the report (started + warmup_s for duration_s) or from -from and -to, the drive's object, each
// reading's documents and each process. Lines, from started (s): doc-0 by opendocs-0-0 over [s+5,
// s+95), doc-1 by opendocs-1-0 over [s+20, s+55), doc-2 by opendocs-2-0 over [s+65, s+95), doc-9 by
// person-2 over [s−30, s+100).
func TestOpenDocsSeriesWritesTheRunForm(t *testing.T) {
	s := openDocsSeriesTestStart
	sec := func(n int) time.Time { return s.Add(time.Duration(n) * time.Second) }
	report := openDocsSeriesTestReport("opendocs", s, sec(95), 3, openDocsReportSocket{
		Doc: "doc-0", Caller: "opendocs-0-0", Process: "dispatch-pod-a", Opened: *openDocsStamp(sec(5)), Closed: *openDocsStamp(sec(95)),
	})
	samples := openDocsSeriesTestSamples("dispatch-pod-a", sec(-13), sec(92), openDocsSeriesTestGiB, "34359738368")
	dir := t.TempDir()
	lines := filepath.Join(dir, "lines.jsonl")
	openDocsTestWriteExtract(t, lines, []openDocsExtractLine{
		openDocsSeriesTestLine("doc-0", "opendocs-0-0", sec(5), sec(95)),
		openDocsSeriesTestLine("doc-1", "opendocs-1-0", sec(20), sec(55)),
		openDocsSeriesTestLine("doc-2", "opendocs-2-0", sec(65), sec(95)),
		openDocsSeriesTestLine("doc-9", "person-2", sec(-30), sec(100)),
	}, false)
	files := append(openDocsSeriesTestRunFiles(t, report, samples), "-lines", lines)
	cgroup := files[1]

	res := openDocsSeriesTestRun(t, files...)
	series := res.mustSeries(t)
	var top map[string]json.RawMessage
	if err := json.Unmarshal(res.raw, &top); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string][]string{
		"":          {"cadence_s", "documents", "drive", "kind", "measured", "processes", "schema", "source", "target"},
		"cadence_s": {"documents", "memory"},
		"measured":  {"from", "to"},
		"drive":     {"caller_prefix", "duration_s", "lines_missing", "seeded_at", "sockets", "started", "warmup_s"},
	} {
		raw := json.RawMessage(res.raw)
		if key != "" {
			raw = top[key]
		}
		if got := openDocsSeriesTestKeys(t, raw); !slices.Equal(got, want) {
			t.Errorf("keys of %q: %v, want %v", key, got, want)
		}
	}
	var shape struct {
		Documents []json.RawMessage `json:"documents"`
		Processes []struct {
			Readings []json.RawMessage `json:"readings"`
		} `json:"processes"`
	}
	if err := json.Unmarshal(res.raw, &shape); err != nil {
		t.Fatal(err)
	}
	var processes []json.RawMessage
	if err := json.Unmarshal(top["processes"], &processes); err != nil || len(processes) != 1 || len(shape.Documents) == 0 || len(shape.Processes[0].Readings) == 0 {
		t.Fatalf("processes %s, documents %d: want one process with readings, and documents (%v)", top["processes"], len(shape.Documents), err)
	}
	for _, c := range []struct {
		what string
		raw  json.RawMessage
		want []string
	}{
		{"a documents reading", shape.Documents[0], []string{"all", "at", "drive"}},
		{"a process", processes[0], []string{"ended", "first", "last", "name", "readings"}},
		{"a memory reading", shape.Processes[0].Readings[0], []string{"at", "limit", "working_set"}},
	} {
		if got := openDocsSeriesTestKeys(t, c.raw); !slices.Equal(got, c.want) {
			t.Errorf("keys of %s: %v, want %v", c.what, got, c.want)
		}
	}

	if series.Schema != 1 || series.Kind != "run" || series.CadenceS != (openDocsSeriesCadence{Memory: 15, Documents: 15}) || series.Target != 3 {
		t.Errorf("schema %d, kind %q, cadence_s %+v, target %d; want 1, run, 15 and 15, 3", series.Schema, series.Kind, series.CadenceS, series.Target)
	}
	if want := (openDocsSeriesWindow{From: openDocsSeriesTestAt(30 * time.Second), To: openDocsSeriesTestAt(90 * time.Second)}); series.Measured != want {
		t.Errorf("measured %+v, want %+v (started + warmup_s for duration_s)", series.Measured, want)
	}
	wantDrive := openDocsSeriesDrive{CallerPrefix: "opendocs", SeededAt: openDocsSeriesTestAt(-time.Minute), Started: openDocsSeriesTestAt(0),
		WarmupS: 30, DurationS: 60, Sockets: 1, LinesMissing: 0}
	if series.Drive == nil || *series.Drive != wantDrive {
		t.Errorf("drive %+v, want %+v", series.Drive, wantDrive)
	}
	if !strings.Contains(series.Source, lines) || !strings.Contains(series.Source, cgroup) {
		t.Errorf("source %q does not name %s and %s", series.Source, lines, cgroup)
	}
	at, all, drive := openDocsSeriesTestCounts(t, series)
	wantAll, wantDriveCounts := []int{1, 2, 3, 3, 2, 3, 3}, []int{0, 1, 2, 2, 1, 2, 2}
	if want := openDocsSeriesTestEvery15s(s, 7); !slices.Equal(at, want) {
		t.Errorf("documents at %v, want %v (each 15 s from started to ended)", at, want)
	}
	if !slices.Equal(all, wantAll) || !slices.Equal(drive, wantDriveCounts) {
		t.Errorf("all %v, drive %v; want %v and %v", all, drive, wantAll, wantDriveCounts)
	}
	p := series.Processes[0]
	if p.Name != "dispatch-pod-a" || p.First != openDocsSeriesTestAt(-13*time.Second) || p.Last != openDocsSeriesTestAt(92*time.Second) ||
		p.Ended != "running" || len(p.Readings) != 7 {
		t.Errorf("process %s first %s last %s ended %s with %d readings; want dispatch-pod-a, %s, %s, running, 7",
			p.Name, p.First, p.Last, p.Ended, len(p.Readings), openDocsSeriesTestAt(-13*time.Second), openDocsSeriesTestAt(92*time.Second))
	}
	if want := "lowest drive count in the measured window: 1 of the target 3, at " + openDocsSeriesTestAt(60*time.Second); !strings.Contains(res.stdout, want) {
		t.Errorf("stdout does not say %q:\n%s", want, res.stdout)
	}

	// A load beside the drive sets its own window, given in any offset and written in UTC.
	res = openDocsSeriesTestRun(t, append(slices.Clone(files), "-from", "2026-12-01T11:00:15+01:00", "-to", "2026-12-01T11:00:45+01:00")...)
	series = res.mustSeries(t)
	if want := (openDocsSeriesWindow{From: openDocsSeriesTestAt(15 * time.Second), To: openDocsSeriesTestAt(45 * time.Second)}); series.Measured != want {
		t.Errorf("measured with -from and -to %+v, want %+v", series.Measured, want)
	}
	if len(series.Documents) != 7 {
		t.Errorf("documents readings with -from and -to: %d, want 7 (from started to ended all the same)", len(series.Documents))
	}
	if want := "lowest drive count in the measured window: 1 of the target 3, at " + openDocsSeriesTestAt(15*time.Second); !strings.Contains(res.stdout, want) {
		t.Errorf("stdout does not say %q:\n%s", want, res.stdout)
	}
}

// TestOpenDocsDayWritesALineExtractThatTheSeriesReads: open-docs-day -lines-out, from Cloud Logging's
// lines with callers (logging-prod-ws-doc.json through a fake server), writes an extract that
// open-docs-series -lines -drive reads back: the drive's count of person-1 is the hand count.
func TestOpenDocsDayWritesALineExtractThatTheSeriesReads(t *testing.T) {
	page, err := os.ReadFile(filepath.Join("testdata", "opendocs", "logging-prod-ws-doc.json"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(page)
	}))
	defer srv.Close()

	dir := t.TempDir()
	memory := filepath.Join(dir, "memory.json")
	openDocsTestWriteMemory(t, memory, openDocsMemoryExtract{WorkingSet: []openDocsPodMemorySeries{{
		Pod:    "dispatch-pod-a",
		Points: []openDocsMemoryPoint{{Time: openDocsTestMustTime(t, "2026-11-30T23:14:00Z"), Value: 1 << 30}},
	}}})
	extract := filepath.Join(dir, "lines.jsonl")
	var stdout bytes.Buffer
	if err := openDocsDayRunWith(context.Background(), []string{
		"-project", "example-project", "-api", srv.URL,
		"-from", "2026-11-30T23:13:00Z", "-to", "2026-11-30T23:15:00Z", "-close-margin", "0s",
		"-memory", memory, "-lines-out", extract, "-out", filepath.Join(dir, "day"),
	}, openDocsDayDeps{stdout: &stdout}); err != nil {
		t.Fatalf("open-docs-day: %v", err)
	}

	started := openDocsTestMustTime(t, "2026-11-30T23:13:00Z")
	ended := started.Add(105 * time.Second)
	samples := openDocsSeriesTestSamples("dispatch-pod-a", started.Add(-13*time.Second), ended.Add(-3*time.Second), openDocsSeriesTestGiB, "22548578304")
	args := openDocsSeriesTestRunFiles(t, openDocsSeriesTestReport("person-1", started, ended, 5), samples)
	series := openDocsSeriesTestRun(t, append(args, "-lines", extract)...).mustSeries(t)

	_, all, drive := openDocsSeriesTestCounts(t, series)
	if !slices.Equal(all, openDocsSeriesTestProdAll) || !slices.Equal(drive, openDocsSeriesTestProdPerson1) {
		t.Errorf("all %v, drive %v; want %v and %v", all, drive, openDocsSeriesTestProdAll, openDocsSeriesTestProdPerson1)
	}
}
