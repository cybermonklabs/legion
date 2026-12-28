package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func fakeJudgeMonitoring() http.Handler {
	pts := func(a, b float64) []cloudsqlPoint {
		return []cloudsqlPoint{{At: winStart.Add(time.Minute), Value: a}, {At: winStart.Add(2 * time.Minute), Value: b}}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+cloudsqlTestToken {
			http.Error(w, "no credential", http.StatusUnauthorized)
			return
		}
		switch cloudsqlMetricOf(r) {
		case cloudsqlCPUMetric:
			_, _ = io.WriteString(w, cloudsqlSeriesAnswer(cloudsqlCPUMetric, false, "", pts(0.5, 0.5)...))
		case cloudsqlMemoryMetric:
			_, _ = io.WriteString(w, cloudsqlSeriesAnswer(cloudsqlMemoryMetric, true, "", pts(20<<30, 24<<30)...))
		case cloudsqlMemoryQuotaMetric:
			_, _ = io.WriteString(w, cloudsqlSeriesAnswer(cloudsqlMemoryQuotaMetric, true, "", cloudsqlPoint{At: winStart.Add(time.Minute), Value: 60 << 30}))
		case cloudsqlDiskReadOpsMetric:
			_, _ = io.WriteString(w, cloudsqlSeriesAnswer(cloudsqlDiskReadOpsMetric, false, "", pts(100, 150)...))
		case cloudsqlDiskWriteOpsMetric:
			_, _ = io.WriteString(w, cloudsqlSeriesAnswer(cloudsqlDiskWriteOpsMetric, false, "", pts(50, 60)...))
		default:
			http.Error(w, "no such metric", http.StatusNotFound)
		}
	})
}

// TestJudgeJobFetchesReadsCPUAndDiskAndJudges: judge -job fetches the Job's judge-input.json from
// its log (fake Cloud Logging), reads the clone's CPU and disk operations over the window (fake
// Cloud Monitoring) into cloudsql-cpu.json and the two disk diagnostics, and judges. The fixture
// passes, so the command exits 0 (returns nil).
//
//nolint:paralleltest // it sends on http.DefaultTransport (fetchJobFiles' client, shortClient), whose idle connections another test's httptest.Server.Close closes.
func TestJudgeJobFetchesReadsCPUAndDiskAndJudges(t *testing.T) {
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
	lines := frameToLines(t, src, "run-7", judgeInputFile)

	logSrv := httptest.NewServer(&fakeJobLogging{lines: lines, at: winStart.Add(time.Minute)})
	defer logSrv.Close()
	monSrv := httptest.NewServer(fakeJudgeMonitoring())
	defer monSrv.Close()

	step := t.TempDir()
	args := []string{
		"-step", step, "-job", "tenfold", "-namespace", "dispatch-scratch",
		"-project", cloudsqlTestProject, "-instance", cloudsqlTestInstance, "-run", "run-7",
		"-from", winStart.Format(time.RFC3339), "-to", windowEnd.Add(time.Hour).Format(time.RFC3339),
		"-logging-api", logSrv.URL, "-monitoring-api", monSrv.URL,
	}
	if err := judgeCommand(context.Background(), args, cloudsqlTestTokens, loggingPacing{}); err != nil {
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

	var rep report
	if rpb, err := os.ReadFile(filepath.Join(step, reportFile)); err != nil {
		t.Fatal(err)
	} else if err := json.Unmarshal(rpb, &rep); err != nil {
		t.Fatal(err)
	}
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
