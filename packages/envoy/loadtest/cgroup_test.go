package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func cgNearPtr(value *float64, want float64) bool {
	return value != nil && math.Abs(*value-want) < 1e-9
}

func sameCgroupReasons(got []string, sortedWant ...string) bool {
	sorted := slices.Clone(got)
	slices.Sort(sorted)
	return slices.Equal(sorted, sortedWant)
}

// TestCgroupMergeInterpolatesTheWindowsEnds: 2 cores constant, sampled 3 s off the window's grid,
// gives 2.00 cores and 1,200 CPU-s over 600 s. The delta between the two bracketing samples alone
// would give 2.0167.
func TestCgroupMergeInterpolatesTheWindowsEnds(t *testing.T) {
	cf, _ := mergeLines(t, defaultSeries("dispatch", 2).lines(nil, nil))
	d, ok := cf.Roles["dispatch"]
	if !ok {
		t.Fatalf("no dispatch role: %+v", cf)
	}
	if !cgNearPtr(d.CoresMean, 2) || !cgNearPtr(d.CPUS, 1200) || !cgNearPtr(d.CoresPeak5s, 2) {
		t.Fatalf("cores_mean %v, cpu_s %v, cores_peak_5s %v; want 2, 1200, 2", deref(d.CoresMean), deref(d.CPUS), deref(d.CoresPeak5s))
	}
	if !cgNearPtr(d.ThrottledS, 0) || !cgNearPtr(d.LimitCores, 16) || d.CPUMax != "1600000 100000" {
		t.Errorf("throttled_s %v, limit_cores %v (cpu_max %q); want 0 and 16", deref(d.ThrottledS), deref(d.LimitCores), d.CPUMax)
	}
	if d.WorkingSetBytesMax == nil || *d.WorkingSetBytesMax != 2<<30 || !cgNearPtr(d.WorkingSetBytesMean, 2<<30) {
		t.Errorf("working set mean %v, max %v; want 2 GiB", deref(d.WorkingSetBytesMean), d.WorkingSetBytesMax)
	}
	if d.Samples != 120 || d.FailedReads != 0 || d.MaxGapS > 5 || d.Restarts != 0 {
		t.Errorf("samples %d, failed reads %d, max gap %v s, restarts %d; want 120, 0, at most 5, 0", d.Samples, d.FailedReads, d.MaxGapS, d.Restarts)
	}
	if cf.Failed || len(cf.Failures) != 0 || cf.WindowS != 600 {
		t.Errorf("failed %v %+v over %v s; want a 600 s window that did not fail", cf.Failed, cf.Failures, cf.WindowS)
	}
}

// TestCgroupMergeGivesEachMinuteItsThrottledTime: a role throttled for 100 ms of each second from the
// window's fourth minute on holds 0 s in the minutes before it and 6 s in each from it.
func TestCgroupMergeGivesEachMinuteItsThrottledTime(t *testing.T) {
	var lines []string
	from := curveCGStart.Add(3 * time.Minute)
	for at := curveCGStart.Add(-10 * time.Second); !at.After(curveCGEnd.Add(10 * time.Second)); at = at.Add(5 * time.Second) {
		throttled := max(0, at.Sub(from)) / 10
		lines = append(lines, cgLine(at, "runner-sql-proxy", "runner-0", at.Sub(curveCGStart.Add(-time.Minute)).Microseconds(), throttled.Microseconds(), "1600000 100000", 1<<30, 0))
	}
	cf, _ := mergeLines(t, lines)
	r := cf.Roles["runner-sql-proxy"]
	if len(r.Minutes) != 10 || !cgNearPtr(r.ThrottledS, 42) {
		t.Fatalf("%d minutes and throttled_s %v, want 10 and 42", len(r.Minutes), deref(r.ThrottledS))
	}
	for i, m := range r.Minutes {
		want := 6.0
		if i < 3 {
			want = 0
		}
		if m == nil || math.Abs(m.ThrottledS-want) > 1e-6 || math.Abs(m.Cores-1) > 1e-6 {
			t.Errorf("minute %d is %+v, want 1 core and %g s throttled", i, m, want)
		}
	}
}

// TestCgroupMergePeaksOverFiveSecondsAtASecondsSamples: an api pod's container sampled every
// second at 2 cores, with one second at 10, peaks at the 5 s span that holds that second, 3.6
// cores, not at the second's 10, and its mean takes that second's whole 8 core-seconds more.
func TestCgroupMergePeaksOverFiveSecondsAtASecondsSamples(t *testing.T) {
	var lines []string
	usage := int64(5e9)
	from, spike := curveCGStart.Add(-123*time.Second), curveCGStart.Add(101*time.Second)
	for at := from; !at.After(curveCGEnd.Add(7 * time.Second)); at = at.Add(time.Second) {
		if at.After(from) {
			usage += 2e6
		}
		if at.Equal(spike) {
			usage += 8e6
		}
		lines = append(lines, cgLine(at, "dispatch", "dispatch-0", usage, 1000, "1600000 100000", 3<<30, 1<<30))
	}
	cf, _ := mergeLines(t, lines)
	d := cf.Roles["dispatch"]
	if !cgNearPtr(d.CoresPeak5s, 3.6) || !cgNearPtr(d.CoresMean, 2+8.0/600) {
		t.Errorf("cores_peak_5s %v, cores_mean %v; want 3.6 and %.4f", deref(d.CoresPeak5s), deref(d.CoresMean), 2+8.0/600)
	}
}

// TestCgroupMergeNeverTakesANegativeOrInflatedDeltaAcrossARestart: the container restarts mid
// window, its usage falling to near 0 (same pod) or a new pod starting with a larger counter; the
// series is split there, so the cores stay between 0 and the true 2.
func TestCgroupMergeNeverTakesANegativeOrInflatedDeltaAcrossARestart(t *testing.T) {
	restart := curveCGStart.Add(300 * time.Second)
	for _, c := range []struct {
		name     string
		pod      string
		usage0   int64
		wantPods int
	}{{"usage falls", "dispatch-0", 1000, 1}, {"new pod", "dispatch-1", 9e12, 2}} {
		before := defaultSeries("dispatch", 2)
		before.to = restart.Add(-3 * time.Second)
		after := defaultSeries("dispatch", 2)
		after.pod, after.usage0, after.from = c.pod, c.usage0, restart.Add(2*time.Second)
		cf, _ := mergeLines(t, append(before.lines(nil, nil), after.lines(nil, nil)...))
		d := cf.Roles["dispatch"]
		if d.CoresMean == nil || *d.CoresMean < 0 || *d.CoresMean > 2+1e-9 || d.CoresPeak5s == nil || *d.CoresPeak5s > 2+1e-9 {
			t.Errorf("%s: cores_mean %v, peak %v; want between 0 and 2", c.name, deref(d.CoresMean), deref(d.CoresPeak5s))
		}
		if !cgNearPtr(d.CoresMean, 2*595.0/600) || d.Restarts != 1 || len(d.Pods) != c.wantPods {
			t.Errorf("%s: cores_mean %v, restarts %d, pods %q; want %.4f, 1 and %d pods", c.name, deref(d.CoresMean), d.Restarts, d.Pods, 2*595.0/600, c.wantPods)
		}
	}
}

func twoPods(first, second float64) (a, b cgSeries) {
	a, b = defaultSeries("dispatch", first), defaultSeries("dispatch", second)
	b.pod, b.usage0, b.memory = "dispatch-1", 9e12, 5<<30
	b.from, b.to = b.from.Add(2*time.Second), b.to.Add(2*time.Second)
	return a, b
}

func TestCgroupMergeSumsThePodsThatRunAtTheSameTime(t *testing.T) {
	a, b := twoPods(3, 15)
	cf, _ := mergeLines(t, append(a.lines(nil, nil), b.lines(nil, nil)...))
	d := cf.Roles["dispatch"]
	if !cgNearPtr(d.CoresMean, 18) || !cgNearPtr(d.CPUS, 10800) || !cgNearPtr(d.CoresPeak5s, 18) || !cgNearPtr(d.LimitCores, 16) {
		t.Errorf("cores_mean %v, cpu_s %v, cores_peak_5s %v, limit_cores %v; want 18, 10800, 18, and one container's 16",
			deref(d.CoresMean), deref(d.CPUS), deref(d.CoresPeak5s), deref(d.LimitCores))
	}
	if d.WorkingSetBytesMax == nil || *d.WorkingSetBytesMax != 4<<30 || !cgNearPtr(d.WorkingSetBytesMean, 3<<30) {
		t.Errorf("working set max %v, mean %v; want the highest pod's 4 GiB, and 3 GiB", d.WorkingSetBytesMax, deref(d.WorkingSetBytesMean))
	}
	if cf.Failed || d.Restarts != 0 || d.Samples != 240 || d.MaxGapS > 5 {
		t.Errorf("failed %v, restarts %d, samples %d, max gap %v s; want none, 0, 240, at most 5", cf.Failed, d.Restarts, d.Samples, d.MaxGapS)
	}
	for m, minute := range d.Minutes {
		if minute == nil || math.Abs(minute.Cores-18) > 1e-9 {
			t.Errorf("minute %d is %+v, want 18 cores", m, minute)
		}
	}
	for pod, want := range map[string]float64{"dispatch-0": 3, "dispatch-1": 15} {
		if p := d.ByPod[pod]; !cgNearPtr(p.CoresMean, want) || !cgNearPtr(p.LimitCores, 16) {
			t.Errorf("by_pod %s: cores_mean %v of %v; want %v of 16", pod, deref(p.CoresMean), deref(p.LimitCores), want)
		}
	}
	if c := cf.resources(); c.dispatch != "18.00 / 18.00" || c.workingSet != "4,096" {
		t.Errorf("the tables show Dispatch at %q cores and %q MiB; want 18.00 / 18.00 and 4,096", c.dispatch, c.workingSet)
	}
}

func TestCgroupMergeTellsAReplacedPodFromAnUnreadOne(t *testing.T) {
	a, b := twoPods(2, 2)
	unread := func(at time.Time) bool {
		return at.After(curveCGStart.Add(100*time.Second)) && at.Before(curveCGStart.Add(160*time.Second))
	}
	cf, _ := mergeLines(t, append(a.lines(nil, nil), b.lines(nil, unread)...))
	if d := cf.Roles["dispatch"]; !cf.Failed || d.MaxGapS != 65 {
		t.Errorf("one pod unread: failed %v, max gap %v s; want a failure over its 65 s", cf.Failed, d.MaxGapS)
	}

	a.to = curveCGStart.Add(297 * time.Second)
	c := defaultSeries("dispatch", 2)
	c.pod, c.from = "dispatch-2", curveCGStart.Add(320*time.Second)
	cf, _ = mergeLines(t, slices.Concat(a.lines(nil, nil), b.lines(nil, nil), c.lines(nil, nil)))
	d := cf.Roles["dispatch"]
	if want := 2 * (297.0 + 280 + 600); cf.Failed || !cgNearPtr(d.CPUS, want) || d.Restarts != 1 || len(d.ByPod) != 3 {
		t.Errorf("one pod replaced: failed %v %+v, cpu_s %v, restarts %d, by_pod %v; want none, %v, 1 and 3 pods",
			cf.Failed, cf.Failures, deref(d.CPUS), d.Restarts, d.ByPod, want)
	}
}

// TestCgroupMergeMarksASixtySecondGapFailedAndKeepsOtherReasons: a 60 s gap in Postgres's samples
// fails the step; step-failed.json keeps the shell's restart reason, gains one sampler_gap reason,
// and a re-run does not add it again. The merge still exits 0.
func TestCgroupMergeMarksASixtySecondGapFailedAndKeepsOtherReasons(t *testing.T) {
	gap := func(at time.Time) bool {
		return at.After(curveCGStart.Add(180*time.Second)) && at.Before(curveCGStart.Add(242*time.Second))
	}
	lines := append(defaultSeries("dispatch", 2).lines(nil, nil), defaultSeries("postgres", 1).lines(gap, nil)...)
	dir, samples := cgStepDir(t, lines)
	restart := `{"reasons": [{"kind": "restart", "container": "envoy-dispatch", "reason": "OOMKilled"}], "step": "cg"}`
	if err := os.WriteFile(filepath.Join(dir, "step-failed.json"), []byte(restart), 0o644); err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		if err := runCgroupMerge([]string{dir, samples}); err != nil {
			t.Fatalf("run %d: a failed step exits non-zero: %v", run, err)
		}
	}
	cf, err := readCgroupFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !cf.Failed || len(cf.Failures) != 1 || cf.Failures[0].Role != "postgres" || cf.Roles["postgres"].MaxGapS < 60 {
		t.Fatalf("failed %v, failures %+v, postgres max gap %v s; want postgres failed over a 60 s gap", cf.Failed, cf.Failures, cf.Roles["postgres"].MaxGapS)
	}
	b, err := os.ReadFile(filepath.Join(dir, "step-failed.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Reasons []map[string]string `json:"reasons"`
		Step    string              `json:"step"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("step-failed.json: %v\n%s", err, b)
	}
	if len(doc.Reasons) != 2 || doc.Step != "cg" {
		t.Fatalf("step-failed.json holds %d reasons, step %q; want the restart and one sampler gap, step kept:\n%s", len(doc.Reasons), doc.Step, b)
	}
	if r := doc.Reasons[0]; r["kind"] != "restart" || r["reason"] != "OOMKilled" || r["container"] != "envoy-dispatch" {
		t.Errorf("the shell's restart reason changed: %v", r)
	}
	if r := doc.Reasons[1]; r["kind"] != "sampler_gap" || r["role"] != "postgres" || !strings.Contains(r["detail"], "over 30 s") {
		t.Errorf("the sampler gap reason: %v", r)
	}
}

// TestCgroupMergeDoesNotCountAFailedReadAsZero: failed reads in the middle of the window are counted
// as failed reads and leave the cores, the working set and the series unbroken; a run of them over
// 30 s is a gap.
func TestCgroupMergeDoesNotCountAFailedReadAsZero(t *testing.T) {
	short := func(at time.Time) bool {
		return !at.Before(curveCGStart.Add(100*time.Second)) && at.Before(curveCGStart.Add(115*time.Second))
	}
	cf, _ := mergeLines(t, defaultSeries("dispatch", 2).lines(nil, short))
	d := cf.Roles["dispatch"]
	if d.FailedReads != 3 || d.Samples != 117 || d.Restarts != 0 {
		t.Fatalf("failed reads %d, samples %d, restarts %d; want 3, 117, 0", d.FailedReads, d.Samples, d.Restarts)
	}
	if !cgNearPtr(d.CoresMean, 2) || !cgNearPtr(d.CoresPeak5s, 2) || d.WorkingSetBytesMax == nil || !cgNearPtr(d.WorkingSetBytesMean, 2<<30) {
		t.Errorf("cores_mean %v, peak %v, working set mean %v: a failed read entered them", deref(d.CoresMean), deref(d.CoresPeak5s), deref(d.WorkingSetBytesMean))
	}
	if cf.Failed {
		t.Errorf("a 20 s run of failed reads failed the step: %+v", cf.Failures)
	}

	long := func(at time.Time) bool {
		return !at.Before(curveCGStart.Add(100*time.Second)) && at.Before(curveCGStart.Add(140*time.Second))
	}
	if cf, _ := mergeLines(t, defaultSeries("dispatch", 2).lines(nil, long)); !cf.Failed {
		t.Errorf("a 45 s run of failed reads did not fail the step: max gap %v s", cf.Roles["dispatch"].MaxGapS)
	}
	allFailed := func(at time.Time) bool { return !at.Before(curveCGStart) }
	cf, _ = mergeLines(t, defaultSeries("dispatch", 2).lines(nil, allFailed))
	if d := cf.Roles["dispatch"]; !cf.Failed || d.Samples != 0 || d.CoresMean != nil || d.WorkingSetBytesMax != nil {
		t.Errorf("a role with only failed reads in the window: failed %v, samples %d, cores %v, working set max %v; want failed and no number",
			cf.Failed, d.Samples, deref(d.CoresMean), d.WorkingSetBytesMax)
	}
}

// TestCgroupMergeLeavesAnUnbracketedRoleNull: a role whose first sample is after window_start has
// no cores_mean, cpu_s or throttled_s; cpu.max "max" has no limit.
func TestCgroupMergeLeavesAnUnbracketedRoleNull(t *testing.T) {
	late := defaultSeries("runner", 1)
	late.from, late.cpuMax = curveCGStart.Add(4*time.Second), "max 100000"
	cf, _ := mergeLines(t, append(defaultSeries("dispatch", 2).lines(nil, nil), late.lines(nil, nil)...))
	r := cf.Roles["runner"]
	if r.CoresMean != nil || r.CPUS != nil || r.ThrottledS != nil || r.LimitCores != nil {
		t.Fatalf("runner: cores_mean %v, cpu_s %v, throttled_s %v, limit %v; want all null", deref(r.CoresMean), deref(r.CPUS), deref(r.ThrottledS), deref(r.LimitCores))
	}
	if !cgNearPtr(r.CoresPeak5s, 1) || r.Samples == 0 || cf.Failed {
		t.Errorf("runner: peak %v, samples %d, failed %v; want 1 core, samples, not failed", deref(r.CoresPeak5s), r.Samples, cf.Failed)
	}
}

// TestCgroupMergeReadsOnlyWhatTheStepNeedsAndRefusesUnreadableInput: samples of another step, hours
// before, change nothing; an unterminated last line (the sampler mid-write) is skipped; a line that
// is not a sample in the middle of the file is an error naming the file and line.
func TestCgroupMergeReadsOnlyWhatTheStepNeedsAndRefusesUnreadableInput(t *testing.T) {
	early := defaultSeries("dispatch", 7)
	early.from, early.to, early.usage0 = curveCGStart.Add(-3*time.Hour), curveCGStart.Add(-2*time.Hour), 1
	lines := append(early.lines(nil, nil), defaultSeries("dispatch", 2).lines(nil, nil)...)
	dir, samples := cgStepDir(t, lines)
	f, err := os.OpenFile(samples, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"at":"2026-10-28T12:10:12Z","role":"dispa`); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := runCgroupMerge([]string{dir, samples}); err != nil {
		t.Fatalf("cgroup-merge: %v", err)
	}
	cf, _ := readCgroupFile(dir)
	if d := cf.Roles["dispatch"]; !cgNearPtr(d.CoresMean, 2) {
		t.Errorf("cores_mean %v, want 2: samples outside the step entered it", deref(d.CoresMean))
	}

	bad := append(defaultSeries("dispatch", 2).lines(nil, nil)[:5], "not json")
	dir, samples = cgStepDir(t, append(bad, defaultSeries("postgres", 1).lines(nil, nil)...))
	if err := runCgroupMerge([]string{dir, samples}); err == nil || !strings.Contains(err.Error(), samples+" line 6") {
		t.Errorf("a line that is not JSON: error %v, want one naming %s line 6", err, samples)
	}
	if err := runCgroupMerge([]string{dir, filepath.Join(dir, "absent.jsonl")}); err == nil {
		t.Errorf("an absent samples file did not fail")
	}
	if err := runCgroupMerge([]string{t.TempDir(), samples}); err == nil || !strings.Contains(err.Error(), "meta.json") {
		t.Errorf("a step directory without meta.json: error %v, want one naming meta.json", err)
	}
}

// TestCgroupMergeReadsALineWithAndWithoutMemoryMax: a samples file whose lines hold memory_max
// (digits, "max", and "" on a failed read) beside lines without it merges to the same cgroup.json,
// byte for byte, as the same samples in today's shape alone, and the reader keeps each line's
// memory.max text: digits or "max" as written, "" for a line without the key or a failed read.
func TestCgroupMergeReadsALineWithAndWithoutMemoryMax(t *testing.T) {
	failedAt := curveCGStart.Add(101 * time.Second)
	failed := fmt.Sprintf(`{"at":"%s","role":"dispatch","pod":"dispatch-0","container":"dispatch","error":"exec: container not found"`,
		failedAt.Format(time.RFC3339Nano))
	series := defaultSeries("dispatch", 2)
	today := series.lines(nil, nil)
	texts := []string{"", "34359738368", "max"}
	want := map[string]string{failedAt.Format(time.RFC3339Nano): ""}
	withMax := make([]string, 0, len(today)+1)
	for i, line := range today {
		if text := texts[i%len(texts)]; text != "" {
			line = strings.TrimSuffix(line, "}") + `,"memory_max":"` + text + `"}`
		}
		withMax = append(withMax, line)
		want[series.from.Add(time.Duration(i)*5*time.Second).Format(time.RFC3339Nano)] = texts[i%len(texts)]
	}
	today = append(today, failed+"}")
	withMax = append(withMax, failed+`,"memory_max":""}`)

	cfToday, _ := mergeLines(t, today)
	cfWithMax, dirWithMax := mergeLines(t, withMax)
	for name, measurement := range map[string]cgroupFile{"without memory.max": cfToday, "with memory.max": cfWithMax} {
		role := measurement.Roles["dispatch"]
		if role.Samples != 120 || role.FailedReads != 1 || !cgNearPtr(role.CoresMean, 2) ||
			role.WorkingSetBytesMax == nil || *role.WorkingSetBytesMax != 2<<30 || measurement.Failed {
			t.Errorf("%s: samples %d, failed reads %d, cores %v, working set %v, step failed %v; want 120, 1, 2, 2 GiB and not failed",
				name, role.Samples, role.FailedReads, deref(role.CoresMean), role.WorkingSetBytesMax, measurement.Failed)
		}
	}

	samples := filepath.Join(dirWithMax, "cgroup.jsonl")
	roles, err := readCgroupSamples(samples, curveCGStart.Add(-time.Hour), curveCGEnd, curveCGEnd.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	in := roles["dispatch"].in
	if len(in) != len(withMax) {
		t.Fatalf("the reader kept %d samples of %d lines", len(in), len(withMax))
	}
	for _, s := range in {
		at := s.At.Format(time.RFC3339Nano)
		if text, ok := want[at]; !ok || s.MemoryMax != text {
			t.Errorf("sample at %s: memory_max %q, want %q", at, s.MemoryMax, text)
		}
	}
}

func cgPiecewise(from, to time.Time, coresAt func(time.Time) float64, skip func(time.Time) bool) []string {
	usage := int64(5e9)
	var out []string
	for at := from; !at.After(to); at = at.Add(5 * time.Second) {
		if at.After(from) {
			usage += int64(math.Round(coresAt(at.Add(-5*time.Second)) * 5e6))
		}
		if skip == nil || !skip(at) {
			out = append(out, cgLine(at, "dispatch", "dispatch-0", usage, 1000, "1600000 100000", 3<<30, 1<<30))
		}
	}
	return out
}

func replayCores(in float64) func(time.Time) float64 {
	return func(at time.Time) float64 {
		switch {
		case at.Before(curveCGStart):
			return 0.5
		case at.Before(curveCGEnd):
			return in
		}
		return 1
	}
}

const (
	replayDocHead = "{\n  \"config\": {\n    \"step\": \"r16\",\n    \"source\": \"replay\"\n  },\n  \"replay\": "
	replayDocTail = ",\n  \"sse_bytes\": 7\n}\n"
)

func cgReplayDir(t *testing.T, lines []string, end time.Time, reasons ...string) (dir, samples string) {
	t.Helper()
	dir, samples = cgStepDir(t, lines)
	meta, err := json.Marshal(metaFile{Step: "r16", WindowStart: curveCGStart, WindowEnd: curveCGEnd, End: end})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), meta, 0o600); err != nil {
		t.Fatal(err)
	}
	rec := replayRecord{Inputs: replayInputs{RateFactor: 0.5, ReadMix: map[string]float64{"read": 1}}, WindowS: 600, CPUSource: "none",
		Writes: map[string]replayWriteCount{"plain": {Planned: 3, Sent: 3}}, SkippedMissingDep: map[string]int{},
		Timeouts: 1, InflightAtEnd: 21, Saturated: len(reasons) > 0, SaturatedReasons: append([]string{}, reasons...), Roster: 762}
	value, err := json.MarshalIndent(rec, "  ", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "summary.json"), []byte(replayDocHead+string(value)+replayDocTail), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, samples
}

func mergeReplay(t *testing.T, dir, samples string) (string, replayRecord) {
	t.Helper()
	if err := runCgroupMerge([]string{dir, samples}); err != nil {
		t.Fatalf("cgroup-merge: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "summary.json"))
	if err != nil {
		t.Fatal(err)
	}
	var sum summary
	if err := json.Unmarshal(b, &sum); err != nil || sum.Replay == nil {
		t.Fatalf("summary.json: %v, replay %v:\n%s", err, sum.Replay, b)
	}
	return string(b), *sum.Replay
}

// TestCgroupMergeFillsTheReplayBlock: Dispatch at 0.5 cores before the window, 4 in it and 1
// after it, meta.json's end 400 s after the window: dispatch_cpu_s 2,400, cores_full_rate 2400 /
// 600 / 0.5 = 8, idle_cores_before 0.5, idle-corrected (2400 - 0.5 × 600) / 600 / 0.5 = 7, and
// drain_cpu_s over 300 s (the cap, not 400) = 300, from the cgroup. loadgen's timeouts and
// inflight_at_end reasons stay, 4 cores of a 16-core limit adds no dispatch_cpu, every other byte
// of summary.json is kept, the drain's samples change no figure of cgroup.json, and a re-run
// writes the same file.
func TestCgroupMergeFillsTheReplayBlock(t *testing.T) {
	lines := cgPiecewise(curveCGStart.Add(-2*time.Minute), curveCGEnd.Add(400*time.Second), replayCores(4), nil)
	dir, samples := cgReplayDir(t, lines, curveCGEnd.Add(400*time.Second), saturatedTimeouts, saturatedInflight)
	text, rec := mergeReplay(t, dir, samples)
	if rec.CPUSource != "cgroup" || !cgNearPtr(rec.DispatchCPUS, 2400) || !cgNearPtr(rec.CoresFullRate, 8) || rec.WindowS != 600 {
		t.Fatalf("cpu_source %q, dispatch_cpu_s %v, cores_full_rate %v, window_s %v; want cgroup, 2400, 8, 600",
			rec.CPUSource, deref(rec.DispatchCPUS), deref(rec.CoresFullRate), rec.WindowS)
	}
	if !cgNearPtr(rec.IdleCoresBefore, 0.5) || !cgNearPtr(rec.CoresFullRateIdleCorrected, 7) || !cgNearPtr(rec.DrainCPUS, 300) {
		t.Errorf("idle_cores_before %v, cores_full_rate_idle_corrected %v, drain_cpu_s %v; want 0.5, 7, 300",
			deref(rec.IdleCoresBefore), deref(rec.CoresFullRateIdleCorrected), deref(rec.DrainCPUS))
	}
	if !rec.Saturated || strings.Join(rec.SaturatedReasons, ",") != "timeouts,inflight_at_end" {
		t.Errorf("saturated %v %v; want true with loadgen's timeouts,inflight_at_end alone", rec.Saturated, rec.SaturatedReasons)
	}
	if rec.Roster != 762 || rec.Writes["plain"].Sent != 3 || rec.Inputs.ReadMix["read"] != 1 {
		t.Errorf("fields cgroup-merge does not fill changed: %+v", rec)
	}
	if !strings.HasPrefix(text, replayDocHead) || !strings.HasSuffix(text, replayDocTail) {
		t.Errorf("summary.json outside the replay block changed:\n%s", text)
	}
	cf, err := readCgroupFile(dir)
	if err != nil || cf == nil {
		t.Fatalf("cgroup.json: %v", err)
	}
	if d := cf.Roles["dispatch"]; !cgNearPtr(d.CoresMean, 4) || !cgNearPtr(d.CoresPeak5s, 4) || d.Samples != 121 || d.MaxGapS > 5 {
		t.Errorf("cgroup.json dispatch: cores_mean %v, peak %v, samples %d, max gap %v; want 4, 4, 121, at most 5",
			deref(d.CoresMean), deref(d.CoresPeak5s), d.Samples, d.MaxGapS)
	}
	again, _ := mergeReplay(t, dir, samples)
	if again != text {
		t.Errorf("a re-run changed summary.json:\n%s\nthen\n%s", text, again)
	}
}

// TestCgroupMergeAddsDispatchCPUSaturation: 15 cores of a 16-core limit in every 5 s interval
// (at or over 0.9 × 16 = 14.4) adds dispatch_cpu before loadgen's own reasons, once on a re-run;
// 15 cores in 5 of the window's 120 intervals (4%, under 10%) adds none, and drops a dispatch_cpu
// reason an earlier merge left, keeping the step's timeouts reason.
func TestCgroupMergeAddsDispatchCPUSaturation(t *testing.T) {
	lines := cgPiecewise(curveCGStart.Add(-2*time.Minute), curveCGEnd.Add(time.Minute), replayCores(15), nil)
	dir, samples := cgReplayDir(t, lines, curveCGEnd.Add(time.Minute), saturatedInflight)
	_, rec := mergeReplay(t, dir, samples)
	if !rec.Saturated || !sameCgroupReasons(rec.SaturatedReasons, "dispatch_cpu", "inflight_at_end") {
		t.Fatalf("saturated %v %v; want dispatch_cpu,inflight_at_end", rec.Saturated, rec.SaturatedReasons)
	}
	if _, rec = mergeReplay(t, dir, samples); !sameCgroupReasons(rec.SaturatedReasons, "dispatch_cpu", "inflight_at_end") {
		t.Errorf("a re-run gave %v; want dispatch_cpu,inflight_at_end once", rec.SaturatedReasons)
	}

	burst := func(at time.Time) float64 {
		if !at.Before(curveCGStart) && at.Before(curveCGStart.Add(25*time.Second)) {
			return 15
		}
		return 2
	}
	lines = cgPiecewise(curveCGStart.Add(-2*time.Minute), curveCGEnd.Add(time.Minute), burst, nil)
	dir, samples = cgReplayDir(t, lines, curveCGEnd.Add(time.Minute), saturatedCPU, saturatedTimeouts)
	if _, rec = mergeReplay(t, dir, samples); !rec.Saturated || !sameCgroupReasons(rec.SaturatedReasons, "timeouts") {
		t.Errorf("15 cores in 4%% of the intervals: saturated %v %v; want true with timeouts alone", rec.Saturated, rec.SaturatedReasons)
	}
	dir, samples = cgReplayDir(t, lines, curveCGEnd.Add(time.Minute), saturatedCPU)
	if _, rec = mergeReplay(t, dir, samples); rec.Saturated || len(rec.SaturatedReasons) != 0 {
		t.Errorf("15 cores in 4%% of the intervals and no loadgen reason: saturated %v %v; want false with none", rec.Saturated, rec.SaturatedReasons)
	}
}

func TestCgroupMergeFillsTheReplayBlockFromEachPod(t *testing.T) {
	pods := func(first, second float64) []string {
		from, to := curveCGStart.Add(-2*time.Minute), curveCGEnd.Add(time.Minute)
		lines := cgPiecewise(from, to, replayCores(first), nil)
		for _, line := range cgPiecewise(from, to, replayCores(second), nil) {
			lines = append(lines, strings.Replace(line, `"pod":"dispatch-0"`, `"pod":"dispatch-1"`, 1))
		}
		return lines
	}
	dir, samples := cgReplayDir(t, pods(8, 8), curveCGEnd.Add(time.Minute))
	_, rec := mergeReplay(t, dir, samples)
	if !cgNearPtr(rec.DispatchCPUS, 9600) || !cgNearPtr(rec.IdleCoresBefore, 1) || !cgNearPtr(rec.DrainCPUS, 120) || rec.Saturated {
		t.Errorf("dispatch_cpu_s %v, idle_cores_before %v, drain_cpu_s %v, saturated %v; want 9600, 1, 120 and no",
			deref(rec.DispatchCPUS), deref(rec.IdleCoresBefore), deref(rec.DrainCPUS), rec.SaturatedReasons)
	}
	dir, samples = cgReplayDir(t, pods(0.5, 15), curveCGEnd.Add(time.Minute))
	if _, rec = mergeReplay(t, dir, samples); !sameCgroupReasons(rec.SaturatedReasons, "dispatch_cpu") {
		t.Errorf("one pod at 15 of its 16 cores: %v; want dispatch_cpu", rec.SaturatedReasons)
	}
}

// TestCgroupMergeLeavesTheReplaysUnmeasurableFieldsNull: a 60 s gap in the 30 s before the window
// leaves idle_cores_before and the idle-corrected cores null; samples that end 20 s before the
// window's end leave dispatch_cpu_s, cores_full_rate and drain_cpu_s null; a meta.json without an
// end leaves drain_cpu_s null; no Dispatch samples at all leave cpu_source none. Each null is
// written as null, never as 0.
func TestCgroupMergeLeavesTheReplaysUnmeasurableFieldsNull(t *testing.T) {
	gap := func(at time.Time) bool { return at.After(curveCGStart.Add(-61*time.Second)) && at.Before(curveCGStart) }
	lines := cgPiecewise(curveCGStart.Add(-2*time.Minute), curveCGEnd.Add(time.Minute), replayCores(4), gap)
	dir, samples := cgReplayDir(t, lines, curveCGEnd.Add(time.Minute))
	text, rec := mergeReplay(t, dir, samples)
	if rec.IdleCoresBefore != nil || rec.CoresFullRateIdleCorrected != nil || !strings.Contains(text, `"idle_cores_before": null`) {
		t.Errorf("a gap before the window: idle_cores_before %v, corrected %v; want both null", deref(rec.IdleCoresBefore), deref(rec.CoresFullRateIdleCorrected))
	}
	if rec.CPUSource != "cgroup" || !cgNearPtr(rec.DispatchCPUS, 2400) || !cgNearPtr(rec.DrainCPUS, 60) {
		t.Errorf("a gap before the window: cpu_source %q, dispatch_cpu_s %v, drain_cpu_s %v; want cgroup, 2400, 60", rec.CPUSource, deref(rec.DispatchCPUS), deref(rec.DrainCPUS))
	}

	lines = cgPiecewise(curveCGStart.Add(-2*time.Minute), curveCGEnd.Add(-20*time.Second), replayCores(4), nil)
	dir, samples = cgReplayDir(t, lines, curveCGEnd.Add(time.Minute))
	text, rec = mergeReplay(t, dir, samples)
	if rec.DispatchCPUS != nil || rec.CoresFullRate != nil || rec.DrainCPUS != nil || !cgNearPtr(rec.IdleCoresBefore, 0.5) {
		t.Errorf("samples that end before the window's end: dispatch_cpu_s %v, cores_full_rate %v, drain_cpu_s %v, idle %v; want null, null, null, 0.5",
			deref(rec.DispatchCPUS), deref(rec.CoresFullRate), deref(rec.DrainCPUS), deref(rec.IdleCoresBefore))
	}
	for _, field := range []string{"dispatch_cpu_s", "cores_full_rate", "drain_cpu_s"} {
		if !strings.Contains(text, `"`+field+`": null`) {
			t.Errorf("summary.json does not write %s as null:\n%s", field, text)
		}
	}

	lines = cgPiecewise(curveCGStart.Add(-2*time.Minute), curveCGEnd.Add(time.Minute), replayCores(4), nil)
	dir, samples = cgReplayDir(t, lines, time.Time{})
	if _, rec = mergeReplay(t, dir, samples); rec.DrainCPUS != nil || !cgNearPtr(rec.DispatchCPUS, 2400) {
		t.Errorf("meta.json without an end: drain_cpu_s %v, dispatch_cpu_s %v; want null and 2400", deref(rec.DrainCPUS), deref(rec.DispatchCPUS))
	}

	dir, samples = cgReplayDir(t, defaultSeries("postgres", 1).lines(nil, nil), curveCGEnd.Add(time.Minute), saturatedTimeouts)
	if _, rec = mergeReplay(t, dir, samples); rec.CPUSource != "none" || rec.DispatchCPUS != nil || strings.Join(rec.SaturatedReasons, ",") != "timeouts" {
		t.Errorf("no Dispatch samples: cpu_source %q, dispatch_cpu_s %v, reasons %v; want none, null, timeouts", rec.CPUSource, deref(rec.DispatchCPUS), rec.SaturatedReasons)
	}
}

// TestCgroupMergeLeavesProcReplaysAndOtherStepsAlone: a replay block with cpu_source proc (the
// local stack's /proc reads) and a summary.json without a replay block keep their bytes.
func TestCgroupMergeLeavesProcReplaysAndOtherStepsAlone(t *testing.T) {
	lines := cgPiecewise(curveCGStart.Add(-2*time.Minute), curveCGEnd.Add(time.Minute), replayCores(4), nil)
	for name, doc := range map[string]string{
		"proc":      replayDocHead + `{"inputs": {"rate_factor": 1}, "cpu_source": "proc", "dispatch_cpu_s": 12, "saturated": false, "saturated_reasons": []}` + replayDocTail,
		"no replay": `{"config": {"step": "1x"}, "sse_bytes": 3}` + "\n",
	} {
		dir, samples := cgReplayDir(t, lines, curveCGEnd.Add(time.Minute))
		path := filepath.Join(dir, "summary.json")
		if err := os.WriteFile(path, []byte(doc), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := runCgroupMerge([]string{dir, samples}); err != nil {
			t.Fatalf("%s: cgroup-merge: %v", name, err)
		}
		if b, _ := os.ReadFile(path); string(b) != doc {
			t.Errorf("%s: summary.json changed:\n%s", name, b)
		}
	}
}

func deref(p *float64) float64 {
	if p == nil {
		return math.NaN()
	}
	return *p
}

// TestCgroupMergeComparesEachPodWithItsOwnLimit: two API pods of 16 cores and two workers of 9,
// sampled at once, keep a figure each. The hot worker's 8.7 cores stand beside its own 9, no pod
// counts the change of pod between two samples as a restart, and no figure stands for all four.
func TestCgroupMergeComparesEachPodWithItsOwnLimit(t *testing.T) {
	var lines []string
	for _, p := range []struct {
		deployment, pod, cpuMax string
		cores                   float64
	}{
		{"dispatch", "dispatch-a", "1600000 100000", 1}, {"dispatch", "dispatch-b", "1600000 100000", 2},
		{"dispatch-worker", "worker-a", "900000 100000", 8.7}, {"dispatch-worker", "worker-b", "900000 100000", 0.1},
	} {
		s := defaultSeries("dispatch", p.cores)
		s.pod, s.cpuMax = p.pod, p.cpuMax
		for _, line := range s.lines(nil, nil) {
			lines = append(lines, strings.Replace(line, `"role":`, `"deployment":"`+p.deployment+`","role":`, 1))
		}
	}
	alone := defaultSeries("dispatch", 2)
	gone := defaultSeries("dispatch", 7)
	gone.pod, gone.to = "worker-old", curveCGStart.Add(-30*time.Second)
	before := gone.lines(nil, nil)
	for i, line := range before {
		before[i] = strings.Replace(line, `"role":`, `"deployment":"dispatch-worker","role":`, 1)
	}
	if one, _ := mergeLines(t, append(before, alone.lines(nil, nil)...)); !cgNearPtr(one.Roles["dispatch"].CoresMean, 2) {
		t.Errorf("one pod in the window beside one gone before it: roles %v, want one dispatch of 2 cores", slices.Sorted(maps.Keys(one.Roles)))
	}

	cf, _ := mergeLines(t, lines)
	for name, want := range map[string]struct{ cores, limit float64 }{
		"dispatch/dispatch/dispatch-a": {1, 16}, "dispatch/dispatch/dispatch-b": {2, 16},
		"dispatch/dispatch-worker/worker-a": {8.7, 9}, "dispatch/dispatch-worker/worker-b": {0.1, 9},
	} {
		r, ok := cf.Roles[name]
		if !ok || r.CoresMean == nil || math.Abs(*r.CoresMean-want.cores) > 1e-6 || !cgNearPtr(r.LimitCores, want.limit) || r.Restarts != 0 {
			t.Errorf("%s: present %t, cores_mean %v, limit %v, restarts %d; want %v of %v and 0", name, ok, deref(r.CoresMean), deref(r.LimitCores), r.Restarts, want.cores, want.limit)
		}
	}
	if r, ok := cf.Roles["dispatch"]; ok {
		t.Errorf("one dispatch figure stands for four pods: cores_mean %v, limit %v, restarts %d", deref(r.CoresMean), deref(r.LimitCores), r.Restarts)
	}
	if got := cf.resources(); got.dispatch != "11.80 / -" || got.workingSet != "-" || cf.Failed {
		t.Errorf("Dispatch's cell %q, working set %q, failed %v; want the pods' sum, 11.80, with no peak and no working set", got.dispatch, got.workingSet, cf.Failed)
	}
	if _, why := dispatchRole(&cf); !strings.Contains(why, "4 Dispatch pods") || !strings.Contains(why, "dispatch-worker/worker-a") {
		t.Errorf("codepaths' reason %q does not name the four pods", why)
	}
}
