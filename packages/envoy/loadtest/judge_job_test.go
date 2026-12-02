package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// fakeJudgeMonitoring answers the five series judge -job reads over its window: the CPU (0.5), the
// memory and its quota, and the disk read and write operations, whose two points sum to 250 and
// 110 over the window.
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

// measureValueByID is a measure's value in the report, failing when it is absent or null.
func measureValueByID(t *testing.T, rep report, id string) float64 {
	t.Helper()
	for _, m := range rep.Measures {
		if m.ID == id {
			if m.Value == nil {
				t.Fatalf("measure %s has no value", id)
			}
			return *m.Value
		}
	}
	t.Fatalf("the report holds no measure %s", id)
	return 0
}

// TestJudgeJobFetchesReadsCPUAndDiskAndJudges: judge -job fetches the Job's judge-input.json from
// its log (fake Cloud Logging), reads the clone's CPU and disk operations over the window (fake
// Cloud Monitoring) into cloudsql-cpu.json and the two disk diagnostics, and judges. The fixture
// passes, so the command exits 0 (returns nil).
func TestJudgeJobFetchesReadsCPUAndDiskAndJudges(t *testing.T) {
	windowEnd := winStart.Add(2 * time.Minute)

	// An all-pass window: issue-read 2xx requests, socket and bus live deliveries under their
	// limits, no family or route judged alone, no restart.
	delta := map[string]float64{}
	httpObs(delta, "GET", "/api/v1/issues/{key}", "2xx", repeat(0.1, 100)...)
	histObs(delta, liveDeliveryMetric, map[string]string{"path": "socket"}, repeat(0.1, 10)...)
	histObs(delta, liveDeliveryMetric, map[string]string{"path": "bus"}, repeat(0.1, 10)...)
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
	if v := measureValueByID(t, rep, "db.disk.read_ops"); v != 250 {
		t.Errorf("db.disk.read_ops = %g, want 250", v)
	}
	if v := measureValueByID(t, rep, "db.disk.write_ops"); v != 110 {
		t.Errorf("db.disk.write_ops = %g, want 110", v)
	}
	if v := measureValueByID(t, rep, measureDBCPUP95); v != 0.5 {
		t.Errorf("db.cpu.p95_1m = %g, want the 0.5 the fake CPU gave", v)
	}
}
