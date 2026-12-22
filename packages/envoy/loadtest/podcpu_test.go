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

// writePodCPUStep writes a step directory whose window is minutes long, and the run's cgroup.jsonl
// holding a Postgres container sampled every 5 s from a minute before the window to its end, at
// cores(minute) cores in each minute of the window (and 1 core before it), under a 32-core limit,
// beside a dispatch container the reading leaves out. skip names minutes whose samples from 10 s to
// 50 s into the minute are missing: a gap of 50 s, over the sampler's 30 s.
func writePodCPUStep(t *testing.T, minutes int, cores func(minute int) float64, skip map[int]bool) (dir, samples string, ws time.Time) {
	t.Helper()
	dir = t.TempDir()
	ws = time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)
	we := ws.Add(time.Duration(minutes) * time.Minute)
	meta := fmt.Sprintf(`{"step": "tenfold", "window_start": %q, "window_end": %q}`, ws.Format(time.RFC3339), we.Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte(meta), 0o644); err != nil {
		t.Fatal(err)
	}
	var lines []string
	usage := float64(0)
	for at := ws.Add(-time.Minute); !at.After(we); at = at.Add(5 * time.Second) {
		minute := int(at.Sub(ws) / time.Minute)
		if at.Before(ws) {
			minute = -1
		}
		rate := 1.0
		if minute >= 0 {
			rate = cores(minute)
		}
		if into := at.Sub(ws) % time.Minute; !skip[minute] || into < 10*time.Second || into >= 50*time.Second {
			line := fmt.Sprintf(`{"at": %q, "role": "postgres", "pod": "postgres-0", "container": "postgres", "usage_usec": %d, "throttled_usec": 0, "cpu_max": "3200000 100000", "memory_current": %d, "inactive_file": %d, "memory_max": "223338299392", "error": ""}`,
				at.Format(time.RFC3339Nano), int64(usage), int64(100<<30), int64(20<<30))
			lines = append(lines, line,
				fmt.Sprintf(`{"at": %q, "role": "dispatch", "pod": "dispatch-1", "container": "envoy-dispatch", "usage_usec": %d, "throttled_usec": 0, "cpu_max": "1600000 100000", "memory_current": 1, "inactive_file": 0, "error": ""}`,
					at.Format(time.RFC3339Nano), int64(usage*3)))
		}
		usage += rate * 5e6
	}
	samples = filepath.Join(dir, "cgroup.jsonl")
	if err := os.WriteFile(samples, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, samples, ws
}

func readPodCPUFile(t *testing.T, dir string) cloudsqlCPUFile {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, podCPUFileName))
	if err != nil {
		t.Fatal(err)
	}
	var f cloudsqlCPUFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

// TestThePodsCPUIsItsContainersMinuteMeansOverItsLimit reads ten minutes of a Postgres container
// at 16 cores, but for one minute at 32: db-cpu.json holds one point a minute, each the minute's
// mean cores over the 32-core limit, the p95 and the highest of them, the limit, the container's
// working set, the pod's name and the source pod.
func TestThePodsCPUIsItsContainersMinuteMeansOverItsLimit(t *testing.T) {
	t.Parallel()
	dir, samples, ws := writePodCPUStep(t, 10, func(m int) float64 {
		if m == 4 {
			return 32
		}
		return 16
	}, nil)
	if err := runPodCPU([]string{"-step", dir, "-samples", samples}); err != nil {
		t.Fatalf("pod-cpu: %v", err)
	}
	f := readPodCPUFile(t, dir)
	if f.Source != podCPUSource || f.Instance != "postgres-0" || f.Project != "" || f.DatabaseID != "" ||
		f.Metric != "pod/postgres-0/postgres cpu usage over cpu limit" || f.AlignmentPeriodS != 60 || f.LimitCores != 32 {
		t.Errorf("db-cpu.json names %+v", f)
	}
	if f.Samples != 10 || len(f.Points) != 10 {
		t.Fatalf("db-cpu.json holds %d samples and %d points, want 10 of each", f.Samples, len(f.Points))
	}
	for i, p := range f.Points {
		want := 0.5
		if i == 4 {
			want = 1
		}
		if !p.At.Equal(ws.Add(time.Duration(i+1)*time.Minute)) || !within(p.Utilization, want, 1e-6) || !within(p.Cores, 32*want, 1e-6) {
			t.Errorf("point %d is %+v, want %.1f of the limit at the minute's end", i, p, want)
		}
	}
	if !within(f.UtilizationP95, 1, 1e-6) || !within(f.UtilizationMax, 1, 1e-6) || !within(f.UtilizationMean, 0.55, 1e-6) {
		t.Errorf("p95 %g, max %g, mean %g; want 1, 1 and 0.55", f.UtilizationP95, f.UtilizationMax, f.UtilizationMean)
	}
	if f.MemoryBytesMean != float64(80<<30) || f.MemoryBytesMax != float64(80<<30) || f.MemoryLimitBytes == nil || *f.MemoryLimitBytes != 223338299392 {
		t.Errorf("memory mean %g, max %g, limit %v; want the 80 GiB working set under the 208 GiB limit", f.MemoryBytesMean, f.MemoryBytesMax, f.MemoryLimitBytes)
	}
}

// TestAPodMinuteWithAGapIsNoPoint leaves a 50 s gap in one minute's samples: that minute is no
// point, and the file counts nine.
func TestAPodMinuteWithAGapIsNoPoint(t *testing.T) {
	t.Parallel()
	dir, samples, _ := writePodCPUStep(t, 10, func(int) float64 { return 8 }, map[int]bool{6: true})
	if err := runPodCPU([]string{"-step", dir, "-samples", samples}); err != nil {
		t.Fatalf("pod-cpu: %v", err)
	}
	if f := readPodCPUFile(t, dir); f.Samples != 9 || len(f.Points) != 9 {
		t.Errorf("a window with one minute's gap holds %d samples and %d points, want 9", f.Samples, len(f.Points))
	}
}

// TestAPodWithNoSampleWritesNoReading refuses a window that holds no sample of the Postgres
// container, and writes no file: a database nobody measured is not an idle one.
func TestAPodWithNoSampleWritesNoReading(t *testing.T) {
	t.Parallel()
	dir, samples, _ := writePodCPUStep(t, 10, func(int) float64 { return 8 }, nil)
	err := runPodCPU([]string{"-step", dir, "-samples", samples, "-role", "nats-0"})
	if err == nil || !strings.Contains(err.Error(), "nats-0") {
		t.Errorf("pod-cpu of a role with no sample: %v, want a refusal naming it", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, podCPUFileName)); statErr == nil {
		t.Error("pod-cpu wrote db-cpu.json for a role with no sample")
	}
}
