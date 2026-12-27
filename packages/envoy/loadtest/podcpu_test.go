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

func writePodStepMeta(t *testing.T, dir string, ws, we time.Time) {
	t.Helper()
	meta := fmt.Sprintf(`{"step": "tenfold", "window_start": %q, "window_end": %q}`, ws.Format(time.RFC3339), we.Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte(meta), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writePodCPUStep(t *testing.T, minutes int, cores func(minute int) float64, skip map[int]bool) (dir, samples string, ws time.Time) {
	t.Helper()
	dir = t.TempDir()
	ws = time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)
	we := ws.Add(time.Duration(minutes) * time.Minute)
	writePodStepMeta(t, dir, ws, we)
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

func diskStatJSON(device string, writes, sectors int) string {
	return fmt.Sprintf(`{"device": %q, "writes": %d, "sectors_written": %d}`, device, writes, sectors)
}

func writePodDiskStep(t *testing.T, diskstats func(k, sec int) []string) (dir, samples string, ws time.Time) {
	t.Helper()
	dir = t.TempDir()
	ws = time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)
	writePodStepMeta(t, dir, ws, ws.Add(2*time.Minute))
	var lines []string
	for k := 0; k <= 26; k++ {
		sec := 5 * k
		if k == 14 {
			sec--
		}
		at := ws.Add(time.Duration(sec-8) * time.Second)
		lines = append(lines, fmt.Sprintf(`{"at": %q, "role": "postgres", "pod": "postgres-0", "container": "postgres", "usage_usec": %d, "throttled_usec": 0, "cpu_max": "3200000 100000", "memory_current": %d, "inactive_file": 0, "memory_max": "223338299392", "diskstats": [%s], "error": ""}`,
			at.Format(time.RFC3339Nano), int64(sec)*8e6, int64(1<<30), strings.Join(diskstats(k, sec), ", ")))
	}
	samples = filepath.Join(dir, "cgroup.jsonl")
	if err := os.WriteFile(samples, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, samples, ws
}

func readPodCPUFile(t *testing.T, dir string) podCPUFile {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, podCPUFileName))
	if err != nil {
		t.Fatal(err)
	}
	var f podCPUFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func readPodDisk(t *testing.T, dir, samples string) *podDiskReading {
	t.Helper()
	if err := runPodCPU([]string{"-step", dir, "-samples", samples}); err != nil {
		t.Fatalf("pod-cpu: %v", err)
	}
	f := readPodCPUFile(t, dir)
	if f.Disk == nil {
		t.Fatal("db-cpu.json holds no disk reading")
	}
	return f.Disk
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

// TestThePodsNodeDisksAreTheirWritesAndBytesASecondOverTheWindow reads two minutes of samples,
// 5 s apart but for one 4 s interval, from 8 s before the window to 2 s after it. The node holds
// two whole disks, sda and nvme0n1, a partition of sda, sda1, and a loop device, loop0. sda writes
// 690 times and 11500 sectors from the window's first sample, at 04:00:02, to its last, at
// 04:01:57, 470 times and 9300 sectors of them in the 4 s interval, and far more in the intervals
// before and after the window; nvme0n1 writes 5 times and 400 sectors a second throughout. The
// disk reading holds sda and nvme0n1 alone, each with its writes and bytes a second over those
// 115 s and its highest between two samples, and those two samples as its edges.
func TestThePodsNodeDisksAreTheirWritesAndBytesASecondOverTheWindow(t *testing.T) {
	t.Parallel()
	dir, samples, ws := writePodDiskStep(t, func(k, sec int) []string {
		sdaWrites, sdaSectors := 10000+10*k, 500000+100*k
		if k == 0 {
			sdaWrites, sdaSectors = 5000, 300000
		}
		if k >= 14 {
			sdaWrites, sdaSectors = sdaWrites+460, sdaSectors+9200
		}
		if k == 26 {
			sdaWrites, sdaSectors = sdaWrites+10000, sdaSectors+1000000
		}
		return []string{
			diskStatJSON("loop0", 100+7*k, 800+56*k),
			diskStatJSON("sda", sdaWrites, sdaSectors),
			diskStatJSON("sda1", 9000+9*k, 72000+72*k),
			diskStatJSON("nvme0n1", 20000+5*sec, 1000000+400*sec),
		}
	})
	d := readPodDisk(t, dir, samples)
	if d.From == nil || d.To == nil || !d.From.Equal(ws.Add(2*time.Second)) || !d.To.Equal(ws.Add(117*time.Second)) {
		t.Errorf("the disk rates run from %v to %v, want from the window's first sample, at 04:00:02, to its last, at 04:01:57", d.From, d.To)
	}
	want := map[string]podDiskRates{
		"sda":     {WritesPerS: 6, BytesPerS: 51200, WritesPerSPeak5s: 117.5, BytesPerSPeak5s: 1190400},
		"nvme0n1": {WritesPerS: 5, BytesPerS: 204800, WritesPerSPeak5s: 5, BytesPerSPeak5s: 204800},
	}
	if len(d.Devices) != len(want) {
		t.Errorf("the disk reading holds %v, want sda and nvme0n1 alone: no partition and no loop device", d.Devices)
	}
	for name, w := range want {
		got, held := d.Devices[name]
		if !held || !within(got.WritesPerS, w.WritesPerS, 1e-9) || !within(got.BytesPerS, w.BytesPerS, 1e-6) ||
			!within(got.WritesPerSPeak5s, w.WritesPerSPeak5s, 1e-9) || !within(got.BytesPerSPeak5s, w.BytesPerSPeak5s, 1e-6) {
			t.Errorf("%s is %+v (held %t), want %+v", name, got, held, w)
		}
	}
	if len(d.LeftOut) != 0 || d.Reason != "" {
		t.Errorf("the disk reading leaves out %v with reason %q, want nothing left out", d.LeftOut, d.Reason)
	}
}

// TestAPodDiskMissingFromAnEdgeOrWhoseCountersFellIsLeftOutWithItsReason reads the window of
// TestThePodsNodeDisksAreTheirWritesAndBytesASecondOverTheWindow with five disks: sdb is missing
// from the window's first sample, sdc from its last, sdd's writes fall between the samples at
// 04:00:37 and 04:00:42, as on a node that restarted, and sde is missing from the sample at 04:00:42
// alone. sdb, sdc and sdd are left out, each with a reason that names its samples; sde keeps its
// two writes and 16 sectors a second.
func TestAPodDiskMissingFromAnEdgeOrWhoseCountersFellIsLeftOutWithItsReason(t *testing.T) {
	t.Parallel()
	dir, samples, _ := writePodDiskStep(t, func(k, sec int) []string {
		var stats []string
		if k > 2 {
			stats = append(stats, diskStatJSON("sdb", 3*sec, 24*sec))
		}
		if k < 25 {
			stats = append(stats, diskStatJSON("sdc", 3*sec, 24*sec))
		}
		sddWrites := 1000 + sec
		if k >= 10 {
			sddWrites = sec
		}
		stats = append(stats, diskStatJSON("sdd", sddWrites, 1000+sec))
		if k != 10 {
			stats = append(stats, diskStatJSON("sde", 2*sec, 16*sec))
		}
		return stats
	})
	d := readPodDisk(t, dir, samples)
	if got, held := d.Devices["sde"]; len(d.Devices) != 1 || !held || !within(got.WritesPerS, 2, 1e-9) || !within(got.BytesPerS, 16*512, 1e-6) ||
		!within(got.WritesPerSPeak5s, 2, 1e-9) || !within(got.BytesPerSPeak5s, 16*512, 1e-6) {
		t.Errorf("the disk reading holds %v, want sde alone at 2 writes and 8192 bytes a second", d.Devices)
	}
	for name, times := range map[string][]string{
		"sdb": {"2026-12-19T04:00:02Z"},
		"sdc": {"2026-12-19T04:01:57Z"},
		"sdd": {"2026-12-19T04:00:37Z", "2026-12-19T04:00:42Z"},
	} {
		reason := d.LeftOut[name]
		for _, at := range times {
			if !strings.Contains(reason, at) {
				t.Errorf("%s is left out for %q, want a reason that names the sample at %s", name, reason, at)
			}
		}
	}
	if len(d.LeftOut) != 3 {
		t.Errorf("the disk reading leaves out %v, want sdb, sdc and sdd", d.LeftOut)
	}
}

// TestAPodDiskReadingWithoutTwoSamplesOfADiskSaysWhy gives the disk reading two samples of a
// window that hold no diskstat line, and one sample alone: neither reading holds a disk, and each
// says why.
func TestAPodDiskReadingWithoutTwoSamplesOfADiskSaysWhy(t *testing.T) {
	t.Parallel()
	ws := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)
	for name, good := range map[string][]cgroupSample{
		"no diskstat line": {{At: ws.Add(10 * time.Second)}, {At: ws.Add(40 * time.Second)}},
		"one sample":       {{At: ws.Add(30 * time.Second), DiskStats: []diskStat{{Device: "sda", Writes: 10, SectorsWritten: 80}}}},
	} {
		if d := summarizePodDisk(good, ws, ws.Add(time.Minute)); len(d.Devices) != 0 || len(d.LeftOut) != 0 || d.Reason == "" {
			t.Errorf("%s: the disk reading is %+v, want no disk and a reason", name, d)
		}
	}
}
