package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func fakeJudgeMonitoring(dataCache bool) http.Handler {
	pts := func(a, b float64) []cloudsqlPoint {
		return []cloudsqlPoint{{At: winStart.Add(time.Minute), Value: a}, {At: winStart.Add(2 * time.Minute), Value: b}}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+cloudsqlTestToken {
			http.Error(w, "no credential", http.StatusUnauthorized)
			return
		}
		metric := cloudsqlMetricOf(r)
		switch metric {
		case cloudsqlCPUMetric:
			_, _ = io.WriteString(w, cloudsqlSeriesAnswer(cloudsqlCPUMetric, false, "", pts(0.5, 0.5)...))
		case cloudsqlMemoryMetric:
			_, _ = io.WriteString(w, cloudsqlSeriesAnswer(cloudsqlMemoryMetric, true, "", pts(20<<30, 24<<30)...))
		case cloudsqlMemoryQuotaMetric:
			_, _ = io.WriteString(w, cloudsqlSeriesAnswer(cloudsqlMemoryQuotaMetric, true, "", cloudsqlPoint{At: winStart.Add(time.Minute), Value: 60 << 30}))
		case cloudsqlDiskReadOpsMetric:
			_, _ = io.WriteString(w, cloudsqlSeriesAnswer(cloudsqlDiskReadOpsMetric, true, "", pts(100, 150)...))
		case cloudsqlDiskWriteOpsMetric:
			_, _ = io.WriteString(w, cloudsqlSeriesAnswer(cloudsqlDiskWriteOpsMetric, true, "", pts(50, 60)...))
		case cloudsqlDiskReadBytesMetric:
			_, _ = io.WriteString(w, cloudsqlSeriesAnswer(cloudsqlDiskReadBytesMetric, true, "", pts(6e6, 12e6)...))
		case cloudsqlDiskWriteBytesMetric:
			_, _ = io.WriteString(w, cloudsqlSeriesAnswer(cloudsqlDiskWriteBytesMetric, true, "", pts(3e6, 6e6)...))
		case cloudsqlSentBytesMetric:
			_, _ = io.WriteString(w, cloudsqlSeriesAnswer(cloudsqlSentBytesMetric, true, "", pts(60e9, 120e9)...))
		case cloudsqlMemoryComponentsMetric:
			_, _ = io.WriteString(w, cloudsqlLabeledAnswer(cloudsqlMemoryComponentsMetric, cloudsqlMemoryComponentLabel,
				map[string][]cloudsqlPoint{"Usage": pts(40, 60), "Cache": pts(30, 30)}))
		case cloudsqlDataCacheQuotaMetric, cloudsqlDataCacheUsedMetric, cloudsqlDataCacheHitsMetric, cloudsqlDataCacheMissesMetric:
			if !dataCache {
				_, _ = io.WriteString(w, `{"unit":"By"}`)
				return
			}
			values := map[string][]cloudsqlPoint{
				cloudsqlDataCacheQuotaMetric:  pts(1500<<30, 1500<<30),
				cloudsqlDataCacheUsedMetric:   pts(100<<30, 300<<30),
				cloudsqlDataCacheHitsMetric:   pts(900, 800),
				cloudsqlDataCacheMissesMetric: pts(100, 200),
			}[metric]
			_, _ = io.WriteString(w, cloudsqlSeriesAnswer(metric, true, "", values...))
		default:
			http.Error(w, "no such metric", http.StatusNotFound)
		}
	})
}

func runJudgeJob(t *testing.T, monitoring http.Handler, extra ...string) (string, error) {
	t.Helper()
	windowEnd := winStart.Add(2 * time.Minute)
	delta := map[string]float64{}
	httpObs(delta, "GET", "/api/v1/issues/{key}", "2xx", slices.Repeat([]float64{0.1}, 100)...)
	histObs(delta, liveDeliveryMetric, map[string]string{"path": "socket"}, slices.Repeat([]float64{0.1}, 10)...)
	histObs(delta, liveDeliveryMetric, map[string]string{"path": "bus"}, slices.Repeat([]float64{0.1}, 10)...)
	j := judgeInputJSON{
		Run:                reportRun{RunID: "tenfold", Window: reportWindow{From: winStart, To: windowEnd}},
		Window:             windowSeries{Delta: delta},
		CPUMinutesExpected: 2,
	}

	src := t.TempDir()
	b, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, judgeInputFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
	handedOver := filepath.Join(src, "steps", "prewarm-stop")
	if err := os.MkdirAll(handedOver, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(handedOver, "pods.json"), []byte("[]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	lines := frameToLines(t, src, "run-7", judgeInputFile)
	lines = append(lines, frameToLines(t, src, "run-7", "steps/prewarm-stop/pods.json")[0])

	logSrv := httptest.NewServer(&fakeJobLogging{lines: lines, at: winStart.Add(time.Minute)})
	defer logSrv.Close()
	monSrv := httptest.NewServer(monitoring)
	defer monSrv.Close()

	step := t.TempDir()
	args := append([]string{
		"-step", step, "-job", "tenfold", "-namespace", "dispatch-scratch",
		"-project", cloudsqlTestProject, "-view", mixTestView, "-instance", cloudsqlTestInstance, "-run", "run-7",
		"-from", winStart.Format(time.RFC3339), "-to", windowEnd.Add(time.Hour).Format(time.RFC3339),
		"-logging-api", logSrv.URL, "-monitoring-api", monSrv.URL,
	}, extra...)
	return step, judgeCommand(context.Background(), args, cloudsqlTestTokens, loggingPacing{})
}

// TestJudgeJobReadsTheWritesAndTheMemorysComponents: judge -job reads the instance's writes and its
// memory's components by minute into cloudsql-io.json and the report: 50 and 60 writes in two minutes
// are 1 a second in the busier minute, 9 MB written 75,000 bytes a second, and the usage component's
// highest minute 60%; with -write-limit-iops 0.9 the busier minute passes the regional limit, so
// void.disk.write_limit fails, and report.json's readings carry each minute of the writes.
func TestJudgeJobReadsTheWritesAndTheMemorysComponents(t *testing.T) {
	step, err := runJudgeJob(t, fakeJudgeMonitoring(false), "-write-limit-iops", "0.9", "-write-limit-mibps", "600")
	if err != nil {
		t.Fatalf("judge -job: %v", err)
	}
	rep := readJudgeReport(t, step)
	ungatedValue(t, rep.Measures, "db.disk.write_iops.max_1m", 1)
	ungatedValue(t, rep.Measures, "db.disk.write_bytes_per_s.mean", 75000)
	ungatedValue(t, rep.Measures, "db.memory.components.usage.max_1m", 60)
	ungatedValue(t, rep.Measures, "db.memory.components.cache.mean", 30)
	if m := measureByID(t, rep.Measures, "void.disk.write_limit"); m.Gated || m.State != measureFail || m.Value == nil || *m.Value != 1 {
		t.Errorf("void.disk.write_limit is %+v, want an ungated fail at 1 minute", m)
	}
	if rep.Readings == nil || !slices.ContainsFunc(rep.Readings.Series, func(s readingSeries) bool { return s.ID == "db.disk.write_iops" && len(s.Points) == 2 }) {
		t.Errorf("report.json's readings are %+v, want the two minutes of the writes", rep.Readings)
	}
}

func readJudgeReport(t *testing.T, step string) report {
	t.Helper()
	var rep report
	if rpb, err := os.ReadFile(filepath.Join(step, reportFile)); err != nil {
		t.Fatal(err)
	} else if err := json.Unmarshal(rpb, &rep); err != nil {
		t.Fatal(err)
	}
	return rep
}

// TestJudgeJobFetchesReadsCPUAndDiskAndJudges: judge -job fetches the Job's judge-input.json from
// its log (fake Cloud Logging), whatever a file that the run handed over beside it lacks there, reads the
// clone's CPU and disk operations over the window (fake Cloud Monitoring) into cloudsql-cpu.json and the
// two disk diagnostics, and judges. The fixture passes, so the command exits 0 (returns nil).
//
//nolint:paralleltest // it sends on http.DefaultTransport (fetchJobFiles' client, shortClient), whose idle connections another test's httptest.Server.Close closes.
func TestJudgeJobFetchesReadsCPUAndDiskAndJudges(t *testing.T) {
	step, err := runJudgeJob(t, fakeJudgeMonitoring(true))
	if err != nil {
		t.Fatalf("judge -job: %v (a non-nil error, or an os.Exit, means a measure did not pass)", err)
	}

	if _, err := os.Stat(filepath.Join(step, "cloudsql-cpu.json")); err != nil {
		t.Errorf("judge -job wrote no cloudsql-cpu.json: %v", err)
	}

	var got judgeInputJSON
	if rb, err := os.ReadFile(filepath.Join(step, judgeInputFile)); err != nil {
		t.Fatal(err)
	} else if err := json.Unmarshal(rb, &got); err != nil {
		t.Fatal(err)
	}
	if got.DiskReadOps == nil || *got.DiskReadOps != 250 {
		t.Errorf("disk_read_ops = %v, want the window sum 250", got.DiskReadOps)
	}
	if got.DiskWriteOps == nil || *got.DiskWriteOps != 110 {
		t.Errorf("disk_write_ops = %v, want the window sum 110", got.DiskWriteOps)
	}

	rep := readJudgeReport(t, step)
	if v := measureValueOf(t, rep.Measures, "db.disk.read_ops"); v != 250 {
		t.Errorf("db.disk.read_ops = %g, want 250", v)
	}
	if v := measureValueOf(t, rep.Measures, "db.disk.write_ops"); v != 110 {
		t.Errorf("db.disk.write_ops = %g, want 110", v)
	}
	if v := measureValueOf(t, rep.Measures, measureDBCPUP95); v != 0.5 {
		t.Errorf("db.cpu.p95_1m = %g, want the 0.5 the fake CPU gave", v)
	}
}

// TestJudgeJobWritesTheInstancesReadsAndReportsThem: judge -job reads the instance's disk reads,
// bytes read and data cache over the window into cloudsql-io.json, with the memory of its CPU
// read, and reports each as an ungated line: 100 and 150 reads in two minutes are 2.08 a second
// and 2.5 in the busier minute, 18 MB are 150,000 bytes a second, and 1,700 hits of 2,000 reads
// are 0.85.
func TestJudgeJobWritesTheInstancesReadsAndReportsThem(t *testing.T) {
	step, err := runJudgeJob(t, fakeJudgeMonitoring(true))
	if err != nil {
		t.Fatalf("judge -job: %v", err)
	}
	f, found, err := readStepFile[cloudsqlIOFile](filepath.Join(step, cloudsqlIOFileName), "Cloud SQL reads", "a Cloud SQL reads file", false)
	if err != nil || !found {
		t.Fatalf("judge -job wrote no %s: %v", cloudsqlIOFileName, err)
	}
	if f.DatabaseID != cloudsqlDatabaseID(cloudsqlTestProject, cloudsqlTestInstance) || f.ReadOps.Total != 250 || f.DataCache.Absent != "" {
		t.Errorf("%s is %+v, want the instance's 250 reads and its data cache", cloudsqlIOFileName, f)
	}
	rep := readJudgeReport(t, step)
	for _, c := range []struct {
		id    string
		value float64
	}{
		{"db.disk.read_iops.mean", 125.0 / 60},
		{"db.disk.read_iops.max_1m", 2.5},
		{"db.disk.read_bytes_per_s.mean", 150000},
		{"db.memory.total_usage_max", 24 << 30},
		{"db.memory.quota", 60 << 30},
		{"db.data_cache.bytes_used_max", 300 << 30},
		{"db.data_cache.quota", 1500 << 30},
		{"db.data_cache.hit_ratio", 0.85},
	} {
		m := measureByID(t, rep.Measures, c.id)
		if m.Gated || m.Value == nil || math.Abs(*m.Value-c.value) > 1e-9 {
			t.Errorf("%s is %+v (value %v), want an ungated %g", c.id, m, shown(m.Value), c.value)
		}
	}
}

// TestJudgeJobGivesTheDataCacheOfAnInstanceWithoutOneUnmeasured: an instance with no data cache
// writes no point of it, so its three data cache lines are unmeasured, each naming why, never 0,
// and the run's verdict is the one its gated lines give.
func TestJudgeJobGivesTheDataCacheOfAnInstanceWithoutOneUnmeasured(t *testing.T) {
	step, err := runJudgeJob(t, fakeJudgeMonitoring(false))
	if err != nil {
		t.Fatalf("judge -job of an instance with no data cache: %v", err)
	}
	rep := readJudgeReport(t, step)
	for _, id := range []string{"db.data_cache.bytes_used_max", "db.data_cache.quota", "db.data_cache.hit_ratio"} {
		m := measureByID(t, rep.Measures, id)
		if m.State != measureUnmeasured || m.Value != nil || m.Gated || !strings.Contains(m.Reason, "no data cache") {
			t.Errorf("%s is %+v, want ungated unmeasured with no value, naming the missing data cache", id, m)
		}
	}
	if m := measureByID(t, rep.Measures, "db.disk.read_iops.max_1m"); m.Value == nil || *m.Value != 2.5 {
		t.Errorf("db.disk.read_iops.max_1m is %+v, want 2.5 with no data cache", m)
	}
}

// Each note given to judge-input reaches report.json's notes and a line under REPORT.md's header,
// in the order given; a run with no note writes "notes": [].
func TestReportNotesReachTheReportInOrder(t *testing.T) {
	t.Parallel()
	const first, second = "File and download durations are the time to the first byte.", "GET /api/v1/issues streams its answer (bounded at 130 s)."
	for _, c := range []struct {
		name  string
		notes []string
	}{{"two notes", []string{first, second}}, {"no note", nil}} {
		dir := judgeInputFixture(t)
		args := []string{"-step", dir}
		for _, n := range c.notes {
			args = append(args, "-report-note", n)
		}
		if err := runJudgeInput(args); err != nil {
			t.Fatalf("%s: judge-input: %v", c.name, err)
		}
		var exit exitStatusError
		if err := judgeCommand(context.Background(), []string{"-step", dir}, nil, loggingPacing{}); err != nil && (!errors.As(err, &exit) || exit.status > exitUnmeasured) {
			t.Fatalf("%s: judge: %v", c.name, err)
		}
		raw, err := os.ReadFile(filepath.Join(dir, reportFile))
		if err != nil {
			t.Fatal(err)
		}
		var rep struct {
			Notes *[]string `json:"notes"`
		}
		if err := json.Unmarshal(raw, &rep); err != nil {
			t.Fatal(err)
		}
		want := c.notes
		if want == nil {
			want = []string{}
		}
		if rep.Notes == nil || !slices.Equal(*rep.Notes, want) {
			t.Errorf("%s: report.json's notes are %v, want %q", c.name, rep.Notes, want)
		}
		md, err := os.ReadFile(filepath.Join(dir, reportMarkdownFile))
		if err != nil {
			t.Fatal(err)
		}
		header, _, _ := strings.Cut(string(md), "| measure |")
		if c.notes == nil {
			if strings.Contains(header, "Note:") {
				t.Errorf("%s: REPORT.md's header holds a note: %q", c.name, header)
			}
			continue
		}
		i, j := strings.Index(header, "Note: "+first+"\n"), strings.Index(header, "Note: "+second+"\n")
		if i < 0 || j < i {
			t.Errorf("%s: REPORT.md's header does not hold the two notes as lines in order: %q", c.name, header)
		}
	}
}
