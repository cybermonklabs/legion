package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The window of the cgroup tests: 10 minutes from 12:00:00.
var (
	curveCGStart = time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	curveCGEnd   = curveCGStart.Add(10 * time.Minute)
)

// cgSeries is a role's samples as the cluster sampler writes them: every 5 s from `from` to `to`
// (offset from the window's grid, so the window's ends fall between samples), usage at a constant
// cores rate from usage0, and a constant working set.
type cgSeries struct {
	role, pod     string
	from, to      time.Time
	cores         float64
	usage0        int64
	cpuMax        string
	memory, inact int64
}

// lines is the series as cgroup.jsonl lines, in the sampler's exact shape; skip drops the samples
// for which it is true and fail turns them into failed reads.
func (c cgSeries) lines(skip, fail func(time.Time) bool) []string {
	var out []string
	for at := c.from; !at.After(c.to); at = at.Add(5 * time.Second) {
		switch {
		case skip != nil && skip(at):
		case fail != nil && fail(at):
			out = append(out, fmt.Sprintf(`{"at":"%s","role":"%s","pod":"%s","container":"%s","error":"exec: container not found"}`,
				at.Format(time.RFC3339Nano), c.role, c.pod, c.role))
		default:
			usage := c.usage0 + int64(math.Round(c.cores*1e6*at.Sub(c.from).Seconds()))
			out = append(out, cgLine(at, c.role, c.pod, usage, 1000, c.cpuMax, c.memory, c.inact))
		}
	}
	return out
}

// cgLine is one good sample line.
func cgLine(at time.Time, role, pod string, usage, throttled int64, cpuMax string, memory, inactive int64) string {
	return fmt.Sprintf(`{"at":"%s","role":"%s","pod":"%s","container":"%s","usage_usec":%d,"throttled_usec":%d,"cpu_max":"%s","memory_current":%d,"inactive_file":%d}`,
		at.Format(time.RFC3339Nano), role, pod, role, usage, throttled, cpuMax, memory, inactive)
}

// cgStepDir is a step directory whose meta.json holds the test window, and a samples file of lines.
func cgStepDir(t *testing.T, lines []string) (dir, samples string) {
	t.Helper()
	dir = t.TempDir()
	meta, err := json.Marshal(metaFile{Step: "cg", WindowStart: curveCGStart, WindowEnd: curveCGEnd})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), meta, 0o600); err != nil {
		t.Fatal(err)
	}
	samples = filepath.Join(dir, "cgroup.jsonl")
	if err := os.WriteFile(samples, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, samples
}

// mergeLines runs loadgen cgroup-merge on lines and reads back cgroup.json.
func mergeLines(t *testing.T, lines []string) (cgroupFile, string) {
	t.Helper()
	dir, samples := cgStepDir(t, lines)
	if err := runCgroupMerge([]string{dir, samples}); err != nil {
		t.Fatalf("cgroup-merge: %v", err)
	}
	cf, err := readCgroupFile(dir)
	if err != nil || cf == nil {
		t.Fatalf("cgroup.json: %v", err)
	}
	return *cf, dir
}

// The default series: from 2 minutes before the window, 3 s off its grid, to 7 s after it.
func defaultSeries(role string, cores float64) cgSeries {
	return cgSeries{role: role, pod: role + "-0", from: curveCGStart.Add(-123 * time.Second), to: curveCGEnd.Add(7 * time.Second),
		cores: cores, usage0: 5e9, cpuMax: "1600000 100000", memory: 3 << 30, inact: 1 << 30}
}
