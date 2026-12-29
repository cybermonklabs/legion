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

var openDocsSeriesTestStart = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

var (
	openDocsSeriesTestProdAll     = []int{30, 29, 29, 27, 26, 25, 24, 0}
	openDocsSeriesTestProdPerson1 = []int{5, 4, 4, 0, 0, 0, 0, 0}
)

func openDocsSeriesTestSingleLogPage(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "opendocs", "logging-prod-ws-doc-paged.json"))
	if err != nil {
		t.Fatal(err)
	}
	var pages []struct {
		Entries []json.RawMessage `json:"entries"`
	}
	if err := json.Unmarshal(data, &pages); err != nil {
		t.Fatal(err)
	}
	var entries []json.RawMessage
	seen := map[string]bool{}
	for _, page := range pages {
		for _, raw := range page.Entries {
			var entry struct {
				InsertID string `json:"insertId"`
			}
			if err := json.Unmarshal(raw, &entry); err != nil || entry.InsertID == "" {
				t.Fatalf("invalid fixture entry ID: %v", err)
			}
			if !seen[entry.InsertID] {
				entries = append(entries, raw)
				seen[entry.InsertID] = true
			}
		}
	}
	if len(entries) != 68 {
		t.Fatalf("fixture holds %d unique entries, want 68", len(entries))
	}
	data, err = json.Marshal(map[string][]json.RawMessage{"entries": entries})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func openDocsSeriesTestAt(d time.Duration) string {
	return openDocsSeriesTestStart.Add(d).Format(time.RFC3339Nano)
}

func openDocsSeriesTestSample(at time.Time, pod string, ws int64, memMax ...string) string {
	usage := 5e9 + at.Sub(openDocsSeriesTestStart).Microseconds()
	line := fmt.Sprintf(`{"at":%q,"role":"dispatch","pod":%q,"container":"dispatch","usage_usec":%d,"throttled_usec":1000,"cpu_max":"1600000 100000","memory_current":%d,"inactive_file":1073741824}`,
		at.Format(time.RFC3339Nano), pod, usage, ws+1<<30)
	if len(memMax) > 0 {
		line = strings.TrimSuffix(line, "}") + fmt.Sprintf(`,"memory_max":%q}`, memMax[0])
	}
	return line
}

func openDocsSeriesTestSamples(pod string, from, to time.Time, ws func(time.Time) int64, memMax ...string) []string {
	var out []string
	for at := from; !at.After(to); at = at.Add(5 * time.Second) {
		out = append(out, openDocsSeriesTestSample(at, pod, ws(at), memMax...))
	}
	return out
}

func openDocsSeriesTestGiB(time.Time) int64 { return 1 << 30 }

func openDocsSeriesTestLine(room, caller string, open, close time.Time) openDocsExtractLine {
	at := close.Format(time.RFC3339Nano)
	return openDocsExtractLine{Timestamp: at, Time: at, Pod: "dispatch-pod-a", Room: room, Status: 101,
		ElapsedMS: close.Sub(open).Milliseconds(), Caller: &caller}
}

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

func openDocsSeriesTestFile(t *testing.T, dir, name string, lines []string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func openDocsSeriesTestRunFiles(t *testing.T, r openDocsReport, samples []string) []string {
	t.Helper()
	dir := t.TempDir()
	drive := filepath.Join(dir, "open-docs.json")
	if err := openDocsWriteJSON(drive, r); err != nil {
		t.Fatal(err)
	}
	return []string{"-cgroup", openDocsSeriesTestFile(t, dir, "cgroup.jsonl", samples), "-drive", drive}
}

func openDocsSeriesTestExtract(t *testing.T, lines ...openDocsExtractLine) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "lines.jsonl")
	openDocsTestWriteExtract(t, path, lines)
	return path
}

type openDocsSeriesTestResult struct {
	err            error
	stdout, stderr string
	raw            []byte
	series         openDocsSeries
}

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

func openDocsSeriesTestEvery15s(from time.Time, n int) []string {
	var out []string
	for k := range n {
		out = append(out, from.Add(time.Duration(k)*15*time.Second).Format(time.RFC3339Nano))
	}
	return out
}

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

func TestOpenDocsSeriesCountsBothCounts(t *testing.T) {
	page := openDocsSeriesTestSingleLogPage(t)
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

func TestOpenDocsSeriesCountsTheCopysDriveLines(t *testing.T) {
	started := openDocsSeriesTestStart.Add(474527 * time.Microsecond)
	ended := started.Add(90 * time.Second)
	opened := started.Add(time.Second)
	closed := ended.Add(time.Second)
	var entries []map[string]any
	var sockets []openDocsReportSocket
	for i, room := range []string{"doc-0", "doc-1", "doc-2", "doc-2"} {
		caller := fmt.Sprintf("opendocs-%d-0", i)
		line := fmt.Sprintf(`time=%s level=INFO msg="dispatch: request" method=GET route=/ws/doc/{room} path=/ws/doc/%s caller_kind=user caller=%s status=101 elapsed_ms=%d`,
			closed.Format(time.RFC3339Nano), room, caller, closed.Sub(opened).Milliseconds())
		entries = append(entries, map[string]any{
			"textPayload": line,
			"timestamp":   closed.Format(time.RFC3339Nano),
			"resource":    map[string]any{"labels": map[string]string{"pod_name": "dispatch-pod-a"}},
		})
		sockets = append(sockets, openDocsReportSocket{Doc: room, Caller: caller, Process: "dispatch-pod-a",
			Opened: opened.Format(time.RFC3339Nano), Closed: closed.Format(time.RFC3339Nano)})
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
		_ = json.NewEncoder(w).Encode(map[string]any{"entries": entries})
	}))
	defer srv.Close()

	report := openDocsSeriesTestReport("opendocs", started, ended, 3, sockets...)
	samples := openDocsSeriesTestSamples("dispatch-pod-a", started.Add(-13*time.Second), ended.Add(-3*time.Second), openDocsSeriesTestGiB, "34359738368")
	args := openDocsSeriesTestRunFiles(t, report, samples)
	series := openDocsSeriesTestRun(t, append(args, "-project", "example-project", "-namespace", "loadtest", "-run", "copy-1", "-api", srv.URL)...).mustSeries(t)
	if len(asked) != 1 {
		t.Fatalf("entries:list requests %d, want 1", len(asked))
	}
	for _, filter := range []string{`resource.labels.namespace_name="loadtest"`, `labels."k8s-pod/dispatch-loadtest/run"="copy-1"`} {
		if !strings.Contains(asked[0].Filter, filter) {
			t.Errorf("filter %q has no %q", asked[0].Filter, filter)
		}
	}
	at, all, drive := openDocsSeriesTestCounts(t, series)
	want := []int{0, 3, 3, 3, 3, 3, 3}
	if wantAt := openDocsSeriesTestEvery15s(started, len(want)); !slices.Equal(at, wantAt) {
		t.Errorf("copy readings at %v, want %v", at, wantAt)
	}
	if !slices.Equal(all, want) || !slices.Equal(drive, want) {
		t.Errorf("all %v, drive %v; want both %v", all, drive, want)
	}
	if d := series.Drive; d == nil || d.CallerPrefix != "opendocs" || d.Sockets != 4 || d.LinesMissing != 0 {
		t.Errorf("drive %+v, want both copies of the shared document plus the two single sockets", d)
	}
}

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
	wantAll, wantDrive := []int{3, 3, 5, 3}, []int{2, 2, 3, 1}
	if want := openDocsSeriesTestEvery15s(s, 4); !slices.Equal(at, want) {
		t.Errorf("readings at %v, want %v", at, want)
	}
	if !slices.Equal(all, wantAll) || !slices.Equal(drive, wantDrive) {
		t.Errorf("all %v, drive %v; want %v and %v", all, drive, wantAll, wantDrive)
	}
}

func TestOpenDocsSeriesReadsDispatchsOwnStderr(t *testing.T) {
	log := openDocsSeriesTestFile(t, t.TempDir(), "dispatch.log", []string{
		`time=2026-12-01T10:00:20Z level=INFO msg="dispatch: request" method=GET route=/ws/doc/{room} path=/ws/doc/first caller_kind=user caller=opendocs-0-0 status=101 elapsed_ms=25000`,
		`time=2026-12-01T10:00:35Z level=INFO msg="dispatch: request" method=GET route=/ws/doc/{room} path=/ws/doc/observer caller_kind=user caller=observer status=101 elapsed_ms=25000`,
		`time=2026-12-01T10:00:45Z level=INFO msg="dispatch: request" method=GET route=/ws/doc/{room} path=/ws/doc/second caller_kind=user caller=opendocs-1-0 status=101 elapsed_ms=20000`,
		`time=2026-12-01T10:00:45Z level=INFO msg="dispatch: request" method=GET route=/ws/doc/{room} path=/ws/doc/refused caller_kind=user caller=opendocs-2-0 status=403 elapsed_ms=45000`,
	})
	started := openDocsSeriesTestStart
	ended := started.Add(60 * time.Second)
	samples := openDocsSeriesTestSamples("dispatch-pod-a", started.Add(-13*time.Second), ended.Add(-3*time.Second), openDocsSeriesTestGiB, "34359738368")
	args := openDocsSeriesTestRunFiles(t, openDocsSeriesTestReport("opendocs", started, ended, 2), samples)
	series := openDocsSeriesTestRun(t, append(args, "-access-log", "dispatch-pod-a="+log)...).mustSeries(t)

	at, all, drive := openDocsSeriesTestCounts(t, series)
	wantAll, wantDrive := []int{1, 2, 2, 0, 0}, []int{1, 1, 1, 0, 0}
	if want := openDocsSeriesTestEvery15s(started, 5); !slices.Equal(at, want) {
		t.Errorf("readings at %v, want %v", at, want)
	}
	if !slices.Equal(all, wantAll) || !slices.Equal(drive, wantDrive) {
		t.Errorf("all %v, drive %v; want %v and %v", all, drive, wantAll, wantDrive)
	}
	if !strings.Contains(series.Source, log) {
		t.Errorf("source %q does not name %s", series.Source, log)
	}
}

func TestOpenDocsSeriesRefusesLinesWithNoCallerForADrive(t *testing.T) {
	s := openDocsSeriesTestStart
	dir := t.TempDir()
	noCaller := openDocsSeriesTestLine("doc-0", "", s.Add(-time.Second), s.Add(20*time.Second))
	noCaller.Caller = nil
	extract := filepath.Join(dir, "kept.jsonl")
	openDocsTestWriteExtract(t, extract, []openDocsExtractLine{noCaller})
	stderrText := openDocsSeriesTestFile(t, dir, "dispatch-pod-b.log", []string{
		`time=2026-12-01T10:00:20Z level=INFO msg="dispatch: request" method=GET route=/ws/doc/{room} path=/ws/doc/doc-0 caller_kind=user status=101 elapsed_ms=21000`,
	})
	withCallers := openDocsSeriesTestFile(t, dir, "dispatch-pod-a.log", []string{
		`time=2026-12-01T10:00:20Z level=INFO msg="dispatch: request" method=GET route=/ws/doc/{room} path=/ws/doc/doc-1 caller_kind=user caller=opendocs-1-0 status=101 elapsed_ms=21000`,
	})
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
	b := func(restarts int, reason string) string {
		return line("dispatch", "dispatch-pod-b", "envoy-dispatch", restarts, reason)
	}
	replaced := func() []string {
		return append(podA(-13, 22), openDocsSeriesTestSamples("dispatch-pod-b", sec(32), sec(57), openDocsSeriesTestGiB, "34359738368")...)
	}
	for _, c := range []struct {
		name          string
		before, after []string
		samples       []string
		want          map[string]string
		rolled        []string
	}{
		{name: "restartCount rose", before: []string{a(0, "-"), pprof(0, "-")}, after: []string{a(1, "Error"), pprof(0, "-")},
			samples: podA(-13, 57), want: map[string]string{"dispatch-pod-a": "restart"}},
		{name: "restartCount rose, lastState.terminated.reason OOMKilled", before: []string{a(0, "-"), pprof(0, "-")}, after: []string{a(1, "OOMKilled"), pprof(0, "-")},
			samples: podA(-13, 57), want: map[string]string{"dispatch-pod-a": "oom_killed"}},
		{name: "OOMKilled before the run, restartCount unchanged", before: []string{a(2, "OOMKilled")}, after: []string{a(2, "OOMKilled")},
			samples: podA(-13, 57), want: map[string]string{"dispatch-pod-a": "running"}},
		{name: "the pod's pprof container restarted", before: []string{a(0, "-"), pprof(0, "-")}, after: []string{a(0, "-"), pprof(3, "OOMKilled")},
			samples: podA(-13, 57), want: map[string]string{"dispatch-pod-a": "running"}},
		{name: "the pod replaced", before: []string{a(0, "-")}, after: []string{b(0, "-")},
			samples: append(podA(-13, 57), openDocsSeriesTestSamples("dispatch-pod-b", sec(52), sec(57), openDocsSeriesTestGiB, "34359738368")...),
			want:    map[string]string{"dispatch-pod-a": "gone", "dispatch-pod-b": "running"}},
		{name: "a roll replaced the pod", before: []string{a(1, "Error"), pprof(0, "-")}, after: []string{b(0, "-")},
			samples: replaced(), rolled: []string{a(1, "Error"), pprof(0, "-")},
			want: map[string]string{"dispatch-pod-a": "rollout", "dispatch-pod-b": "running"}},
		{name: "the pod restarted before the roll replaced it", before: []string{a(0, "-")}, after: []string{b(0, "-")},
			samples: replaced(), rolled: []string{a(1, "OOMKilled")},
			want: map[string]string{"dispatch-pod-a": "oom_killed", "dispatch-pod-b": "running"}},
		{name: "a roll replaced another pod", before: []string{a(0, "-")}, after: []string{b(0, "-")},
			samples: replaced(), rolled: []string{line("dispatch", "dispatch-pod-c", "envoy-dispatch", 0, "-")},
			want: map[string]string{"dispatch-pod-a": "gone", "dispatch-pod-b": "running"}},
		{name: "a second roll replaced the pod of the first", before: []string{line("dispatch", "dispatch-pod-c", "envoy-dispatch", 0, "-")}, after: []string{b(0, "-")},
			samples: replaced(), rolled: []string{line("dispatch", "dispatch-pod-c", "envoy-dispatch", 0, "-"), a(0, "-")},
			want: map[string]string{"dispatch-pod-a": "rollout", "dispatch-pod-b": "running", "dispatch-pod-c": "rollout"}},
		{name: "samples stop 33 s before the end, no snapshots",
			samples: podA(-13, 27), want: map[string]string{"dispatch-pod-a": "gone"}},
		{name: "samples stop 30 s before the end, no snapshots",
			samples: podA(-10, 30), want: map[string]string{"dispatch-pod-a": "running"}},
		{name: "samples stop 33 s before the end, snapshots unchanged", before: []string{a(0, "-")}, after: []string{a(0, "-")},
			samples: podA(-13, 27), want: map[string]string{"dispatch-pod-a": "gone"}},
		{name: "nothing changed", before: []string{a(0, "-"), pprof(0, "-")}, after: []string{a(0, "-"), pprof(0, "-")},
			samples: podA(-13, 57), want: map[string]string{"dispatch-pod-a": "running"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			args := openDocsSeriesTestRunFiles(t, openDocsSeriesTestReport("opendocs", s, sec(60), 1), c.samples)
			args = append(args, "-lines", openDocsSeriesTestExtract(t, openDocsSeriesTestLine("doc-0", "opendocs-0-0", sec(-1), sec(61))))
			if c.before != nil {
				dir := t.TempDir()
				args = append(args,
					"-snapshot-before", openDocsSeriesTestFile(t, dir, "containers-before.tsv", c.before),
					"-snapshot-after", openDocsSeriesTestFile(t, dir, "containers-after.tsv", c.after))
				if c.rolled != nil {
					args = append(args, "-snapshot-rolled", openDocsSeriesTestFile(t, dir, "containers-rolled.tsv", c.rolled))
				}
			}
			series := openDocsSeriesTestRun(t, args...).mustSeries(t)
			got := map[string]string{}
			for _, p := range series.Processes {
				got[p.Name] = p.Ended
			}
			if !maps.Equal(got, c.want) {
				t.Errorf("ends %v, want %v", got, c.want)
			}
		})
	}
}

func TestOpenDocsJudgePassesOnlyAReplacedPodThatARollNames(t *testing.T) {
	s := openDocsSeriesTestStart
	sec := func(n int) time.Time { return s.Add(time.Duration(n) * time.Second) }
	const podA, podB = "dispatch\tdispatch-pod-a\tenvoy-dispatch\t0\t-", "dispatch\tdispatch-pod-b\tenvoy-dispatch\t0\t-"
	samples := append(
		openDocsSeriesTestSamples("dispatch-pod-a", sec(-13), sec(22), openDocsSeriesTestGiB, "34359738368"),
		openDocsSeriesTestSamples("dispatch-pod-b", sec(32), sec(57), openDocsSeriesTestGiB, "34359738368")...)
	for _, c := range []struct {
		name, rolled string
		state        string
		ended        float64
	}{
		{"the roll names it", podA, "pass", 0},
		{"the roll names another pod", podB, "fail", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			args := openDocsSeriesTestRunFiles(t, openDocsSeriesTestReport("opendocs", s, sec(60), 1), samples)
			series := openDocsSeriesTestRun(t, append(args,
				"-lines", openDocsSeriesTestExtract(t, openDocsSeriesTestLine("doc-0", "opendocs-0-0", sec(-1), sec(61))),
				"-snapshot-before", openDocsSeriesTestFile(t, dir, "containers-before.tsv", []string{podA}),
				"-snapshot-after", openDocsSeriesTestFile(t, dir, "containers-after.tsv", []string{podB}),
				"-snapshot-rolled", openDocsSeriesTestFile(t, dir, "containers-rolled.tsv", []string{c.rolled}))...)
			series.mustSeries(t)
			path := filepath.Join(dir, "series.json")
			if err := os.WriteFile(path, series.raw, 0o644); err != nil {
				t.Fatal(err)
			}
			var stdout bytes.Buffer
			judged := openDocsJudgeRunWith([]string{"-series", path, "-out", dir}, &stdout)
			var report openDocsJudgeReport
			if err := readJSONFile(filepath.Join(dir, "open-docs-judge.json"), &report); err != nil {
				t.Fatalf("read the judge's measures: %v (the judge: %v)", err, judged)
			}
			i := slices.IndexFunc(report.Clauses, func(m openDocsJudgeMeasure) bool { return m.ID == "open_docs.processes.ended" })
			if i < 0 {
				t.Fatalf("the judge measured no process ends:\n%s", stdout.String())
			}
			if m := report.Clauses[i]; m.State != c.state || m.Value == nil || *m.Value != c.ended {
				t.Errorf("process ends: %+v, want state %s with %v ended\n%s", m, c.state, c.ended, stdout.String())
			}
		})
	}
}

func TestOpenDocsMarkerJudgeReportsRollDipsAndKeepsOtherFailures(t *testing.T) {
	at := func(n int) string { return openDocsSeriesTestAt(time.Duration(n) * time.Second) }
	for _, tc := range []struct {
		name    string
		markers bool
		missing bool
		memory  int64
		want    string
	}{
		{name: "a marker roll's document dip", markers: true, memory: 100},
		{name: "an ordinary run's document dip", memory: 100, want: "documents"},
		{name: "a marker run with a missing reading", markers: true, missing: true, memory: 100, want: "documents"},
		{name: "a marker run above the memory limit", markers: true, memory: 800, want: "memory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			series := openDocsSeries{
				Schema: 1, Kind: "run", Target: 100,
				CadenceS:  openDocsSeriesCadence{Memory: 15, Documents: 15},
				Measured:  openDocsSeriesWindow{From: at(15), To: at(45)},
				Drive:     &openDocsSeriesDrive{Started: at(0), WarmupS: 15},
				Documents: []openDocsDocumentReading{
					{At: at(0), All: 100}, {At: at(15), All: 100}, {At: at(30), All: 70}, {At: at(45), All: 100},
				},
				Processes: []openDocsProcessSeries{{Name: "pod", Ended: "running", Readings: []openDocsMemoryReading{
					{At: at(15), WorkingSet: new(tc.memory), Limit: new(int64(1000))},
					{At: at(30), WorkingSet: new(tc.memory), Limit: new(int64(1000))},
					{At: at(45), WorkingSet: new(tc.memory), Limit: new(int64(1000))},
				}}},
			}
			if tc.missing {
				series.Documents = slices.Delete(series.Documents, 2, 3)
			}
			path := filepath.Join(dir, "series.json")
			writeFixtureJSON(t, path, series)
			args := []string{"-series", path, "-count", "all", "-out", dir}
			if tc.markers {
				args = append(args, "-markers")
			}
			err := openDocsJudgeRunWith(args, &bytes.Buffer{})
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("judge %v, want failure %q", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var report openDocsJudgeReport
			if err := readJSONFile(filepath.Join(dir, "open-docs-judge.json"), &report); err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(report.Clauses, func(m openDocsJudgeMeasure) bool { return m.ID == "open_docs.documents.min_share" })
			if i < 0 || report.Clauses[i].Value == nil || *report.Clauses[i].Value != 0.7 || report.Clauses[i].State != "not_judged" {
				t.Fatalf("the marker run's document share was not retained as a reading: %+v", report.Clauses)
			}
		})
	}
}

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
	_, all, drive := openDocsSeriesTestCounts(t, series)
	wantAll, wantDrive := []int{5, 4, 3, 0, 0}, []int{4, 3, 2, 0, 0}
	if !slices.Equal(all, wantAll) || !slices.Equal(drive, wantDrive) {
		t.Errorf("all %v, drive %v; want %v and %v", all, drive, wantAll, wantDrive)
	}
}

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
	})
	files := append(openDocsSeriesTestRunFiles(t, report, samples), "-lines", lines)
	cgroup := files[1]

	res := openDocsSeriesTestRun(t, files...)
	series := res.mustSeries(t)
	if len(series.Processes) != 1 || len(series.Documents) == 0 || len(series.Processes[0].Readings) == 0 {
		t.Fatalf("series has %d processes and %d document readings, want one process with memory and document readings", len(series.Processes), len(series.Documents))
	}
	first := series.Processes[0].Readings[0]
	if first.WorkingSet == nil || *first.WorkingSet != 1<<30 || first.Limit == nil || *first.Limit != 32<<30 {
		t.Errorf("the first memory reading is %+v, want 1 GiB working set and 32 GiB limit", first)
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

func TestOpenDocsDayWritesALineExtractThatTheSeriesReads(t *testing.T) {
	page := openDocsSeriesTestSingleLogPage(t)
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
