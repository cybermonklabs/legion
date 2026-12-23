package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// cshapedKindOrder is everything a plan draws for one kind: its starts or pairs with their order,
// slots and cuts, as JSON.
func cshapedKindOrder(t *testing.T, plan cshapedPlan, kind string) string {
	t.Helper()
	var v any
	switch kind {
	case cshapedFirst:
		v = plan.First
	case cshapedComment:
		v = plan.Comment
	case cshapedWarm:
		v = plan.Warm
	case cshapedMinute:
		v = plan.Minute
	default:
		t.Fatalf("no kind %s", kind)
	}
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// cshapedPartitions is every split of kinds into parts, the first part marked stored.
func cshapedPartitions(kinds []string) []cshapedSplit {
	var out []cshapedSplit
	var walk func(i int, parts [][]string)
	walk = func(i int, parts [][]string) {
		if i == len(kinds) {
			var s cshapedSplit
			for n, p := range parts {
				s.Parts = append(s.Parts, cshapedSplitPart{Name: strconv.Itoa(n), Kinds: slices.Clone(p), Stored: n == 0})
			}
			out = append(out, s)
			return
		}
		for n := range parts {
			parts[n] = append(parts[n], kinds[i])
			walk(i+1, parts)
			parts[n] = parts[n][:len(parts[n])-1]
		}
		walk(i+1, append(parts, []string{kinds[i]}))
	}
	walk(0, nil)
	return out
}

func cshapedWriteJSON(t *testing.T, path string, v any) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// cshapedPlanCommand runs loadgen cshaped-plan as the Job's script runs it and returns its plan.
func cshapedPlanCommand(t *testing.T, args ...string) cshapedPlan {
	t.Helper()
	out := filepath.Join(t.TempDir(), "plan.json")
	if err := runCshapedPlan(append(args, "-out", out)); err != nil {
		t.Fatalf("cshaped-plan %v: %v", args, err)
	}
	var plan cshapedPlan
	if err := cshapedReadJSON(out, &plan); err != nil {
		t.Fatal(err)
	}
	return plan
}

// TestCshapedSplitDrawsTheWholeOrder holds each part of a split to the whole record's plan: for the
// record, the second control and the calibration, both comment kinds and both slot layouts, every
// part's Job draws each of its kinds exactly as the Job that runs every kind draws it (the starts'
// and pairs' order, the head's side, the slots, the calibration's cuts, the minute rounds), plans no
// other kind, and keeps the whole check's m. The shipped split goes through the command the Job
// runs; every other split of the four kinds through the plan itself.
func TestCshapedSplitDrawsTheWholeOrder(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	delays := filepath.Join(dir, "delays.json")
	cshapedWriteJSON(t, delays, cshapedTestDelays())
	shipped, err := cshapedReadSplit("cshaped/split.json")
	if err != nil {
		t.Fatal(err)
	}
	partitions := cshapedPartitions(cshapedRunKinds)
	if len(partitions) != 15 {
		t.Fatalf("%d splits of four kinds, want 15", len(partitions))
	}
	for _, seed := range []uint64{7290, 149107298136052} {
		for _, role := range cshapedSplitRoles {
			for _, comment := range []string{cshapedCommentAll, cshapedCommentOne} {
				for _, alternate := range []bool{false, true} {
					name := fmt.Sprintf("seed %d %s comment=%s alternate=%t", seed, role, comment, alternate)
					args := []string{"-seed", strconv.FormatUint(seed, 10), "-role", role, "-issues", strings.Join(cshapedTestIssues, " "),
						"-forms", strings.Join(cshapedTestForms, " "), "-comment-per-start", comment}
					if role == "control" {
						args = append(args, "-delays", delays)
					}
					if alternate {
						args = append(args, "-alternate-slots")
					}
					whole := cshapedPlanCommand(t, args...)
					check := func(how string, part cshapedSplitPart, plan cshapedPlan) {
						if plan.M != whole.M || plan.Alpha != whole.Alpha || plan.M != 30 {
							t.Errorf("%s, %s part %s: m = %d and alpha %g, the whole plan's %d and %g", name, how, part.Name, plan.M, plan.Alpha, whole.M, whole.Alpha)
						}
						if !slices.Equal(plan.Kinds, part.Kinds) || plan.Part != part.Name {
							t.Errorf("%s, %s part %s: plans kinds %v as part %q", name, how, part.Name, plan.Kinds, plan.Part)
						}
						for _, kind := range cshapedRunKinds {
							got, want := cshapedKindOrder(t, plan, kind), cshapedKindOrder(t, whole, kind)
							if !slices.Contains(part.Kinds, kind) {
								want = "null"
							}
							if got != want {
								t.Errorf("%s, %s part %s: kind %s is drawn %.120s, the whole plan's %.120s", name, how, part.Name, kind, got, want)
							}
						}
					}
					for _, part := range shipped.Parts {
						check("the shipped split's", part, cshapedPlanCommand(t, append(args, "-split", "cshaped/split.json", "-part", part.Name)...))
					}
					for _, split := range partitions {
						for _, part := range split.Parts {
							plan, err := cshapedSplitPlan(seed, role, cshapedTestIssues, cshapedTestForms, split, part.Name, false, map[bool]*cshapedDelayFile{true: cshapedTestDelays()}[role == "control"], comment)
							if err != nil {
								t.Fatalf("%s, split %v part %s: %v", name, split, part.Name, err)
							}
							if alternate {
								plan.alternateSlots()
							}
							check(fmt.Sprintf("split %v's", split.Parts), part, plan)
						}
					}
				}
			}
		}
	}
}

// TestCshapedSplitRefuses holds a split to each kind whole in exactly one part, one part holding the
// record's stored sets, and the roles that split; and the command to a split's part in place of
// -kinds.
func TestCshapedSplitRefuses(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		why   string
		split cshapedSplit
	}{
		{"a kind in no part", cshapedSplit{Parts: []cshapedSplitPart{{Name: "a", Kinds: []string{cshapedFirst, cshapedComment, cshapedWarm}, Stored: true}}}},
		{"a kind in two parts", cshapedSplit{Parts: []cshapedSplitPart{{Name: "a", Kinds: []string{cshapedFirst, cshapedMinute}, Stored: true}, {Name: "b", Kinds: []string{cshapedComment, cshapedWarm, cshapedMinute}}}}},
		{"no stored part", cshapedSplit{Parts: []cshapedSplitPart{{Name: "a", Kinds: cshapedRunKinds}}}},
		{"two stored parts", cshapedSplit{Parts: []cshapedSplitPart{{Name: "a", Kinds: []string{cshapedFirst}, Stored: true}, {Name: "b", Kinds: []string{cshapedComment, cshapedWarm, cshapedMinute}, Stored: true}}}},
		{"a name twice", cshapedSplit{Parts: []cshapedSplitPart{{Name: "a", Kinds: []string{cshapedFirst}, Stored: true}, {Name: "a", Kinds: []string{cshapedComment, cshapedWarm, cshapedMinute}}}}},
		{"the until reads as a kind", cshapedSplit{Parts: []cshapedSplitPart{{Name: "a", Kinds: append([]string{cshapedUntil}, cshapedRunKinds...), Stored: true}}}},
	} {
		if err := c.split.check(); err == nil {
			t.Errorf("%s: no refusal", c.why)
		}
	}
	shipped, err := cshapedReadSplit("cshaped/split.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"rerun", "diagnostic"} {
		if _, err := cshapedSplitPlan(1, role, cshapedTestIssues, cshapedTestForms, shipped, "a", false, nil, cshapedCommentAll); err == nil {
			t.Errorf("role %s split", role)
		}
	}
	if _, err := cshapedSplitPlan(1, "record", cshapedTestIssues, cshapedTestForms, shipped, "d", false, nil, cshapedCommentAll); err == nil {
		t.Error("a part the split lacks gave a plan")
	}
	out := filepath.Join(t.TempDir(), "plan.json")
	base := []string{"-seed", "1", "-role", "record", "-issues", strings.Join(cshapedTestIssues, " "), "-out", out}
	for _, args := range [][]string{
		{"-split", "cshaped/split.json"},
		{"-part", "a"},
		{"-split", "cshaped/split.json", "-part", "a", "-kinds", "first"},
		{"-split", "cshaped/split.json", "-part", "a", "-attribution-blocks", "1"},
	} {
		if err := runCshapedPlan(append(slices.Clone(base), args...)); err == nil {
			t.Errorf("cshaped-plan %v gave a plan", args)
		}
	}
}

// cshapedSplitJobs is one Job of each part of split, each with the records its schedule makes, the
// reads' times from elapsed.
func cshapedSplitJobs(t *testing.T, split cshapedSplit, role string, elapsed func(side, kind, issue, form string, pair, seq int) int) []cshapedSplitJob {
	t.Helper()
	var jobs []cshapedSplitJob
	for _, part := range split.Parts {
		plan, err := cshapedSplitPlan(7290, role, cshapedTestIssues, cshapedTestForms, split, part.Name, false, map[bool]*cshapedDelayFile{true: cshapedTestDelays()}[role == "control"], cshapedCommentAll)
		if err != nil {
			t.Fatal(err)
		}
		s := &cshapedSynth{plan: plan, elapsed: elapsed}
		s.build()
		jobs = append(jobs, cshapedSplitJob{Dir: "job-" + part.Name, Plan: plan, Starts: s.starts, Reads: s.reads})
	}
	return jobs
}

// cshapedOwnSets is how many sets a Job of these kinds judges on its own: the first reads' start
// also gives the reads until the count.
func cshapedOwnSets(kinds []string) int {
	n := len(kinds)
	if slices.Contains(kinds, cshapedFirst) {
		n++
	}
	return n * len(cshapedTestIssues) * len(cshapedTestForms)
}

// TestCshapedJudgeSplitUsesTheChecksM judges the shipped split's three Jobs: every set at 0.05/m
// with m = 30, every set of the check, never a Job's own count of sets. A head slower in 11 of the
// 16 warm pairs of one set and faster in the other 5 gives a signed-rank p between 0.05/30 and
// 0.05/12 (12 the sets of the warm kind's Job), so the set passes at the check's m and would fail at
// the Job's; every set's verdict equals the one Job that runs the whole check gives the same reads.
func TestCshapedJudgeSplitUsesTheChecksM(t *testing.T) {
	t.Parallel()
	shipped, err := cshapedReadSplit("cshaped/split.json")
	if err != nil {
		t.Fatal(err)
	}
	shift := []int{-1, -2, -3, -4, -5, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30}
	elapsed := func(side, kind, issue, form string, pair, seq int) int {
		ms := cshapedAlike(side, kind, issue, form, pair, seq)
		if side == "head" && kind == cshapedWarm && issue == "PRJA-1" && form == "noform" {
			ms += shift[pair]
		}
		return ms
	}
	j, err := cshapedJudgeSplit(cshapedSplitJobs(t, shipped, "record", elapsed))
	if err != nil {
		t.Fatal(err)
	}
	if j.M != 30 || math.Abs(j.Alpha-0.05/30) > 1e-15 || len(j.Sets) != 30 || len(j.Parts) != 3 {
		t.Fatalf("m = %d, alpha %g, %d sets, %d parts; want 30, 0.05/30, 30 and 3", j.M, j.Alpha, len(j.Sets), len(j.Parts))
	}
	warmJob := 0
	for _, p := range j.Parts {
		if slices.Contains(p.Kinds, cshapedWarm) {
			warmJob = cshapedOwnSets(p.Kinds)
		}
	}
	if warmJob != 12 {
		t.Fatalf("the warm kind's Job judges %d sets on its own, want 12", warmJob)
	}
	s := cshapedSetOf(t, j, "warm|PRJA-1|noform")
	if s.P <= 0.05/30 || s.P > 0.05/float64(warmJob) || s.HL <= float64(s.Tolerance) || s.Noisy {
		t.Fatalf("warm|PRJA-1|noform: p %g, hl %g, tolerance %d, noisy %t; want p in (0.05/30, 0.05/%d], hl above the tolerance, not noisy", s.P, s.HL, s.Tolerance, s.Noisy, warmJob)
	}
	if s.Verdict != cshapedPass {
		t.Errorf("warm|PRJA-1|noform: %s at p %g, want pass at the check's 0.05/30; a FAIL is 0.05/%d, the Job's own count", s.Verdict, s.P, warmJob)
	}
	whole := cshapedTestPlan(t, "record", cshapedTestForms, nil)
	synth := &cshapedSynth{plan: whole, elapsed: elapsed}
	synth.build()
	one := cshapedJudge(whole, synth.starts, synth.reads)
	for _, w := range one.Sets {
		key := (cshapedSetKey{w.Kind, w.Issue, w.Form}).String()
		got := cshapedSetOf(t, j, key)
		if got.Verdict != w.Verdict || got.P != w.P || got.HL != w.HL || got.NoiseP != w.NoiseP || !slices.Equal(got.Diffs, w.Diffs) {
			t.Errorf("%s: split %s p %g hl %g, one Job %s p %g hl %g", key, got.Verdict, got.P, got.HL, w.Verdict, w.P, w.HL)
		}
	}
	if j.Passing != one.Passing || !slices.Equal(j.RerunKinds, one.RerunKinds) || len(j.Architect) != len(one.Architect) {
		t.Errorf("split: %d passing, rerun %v, architect %v; one Job: %d, %v, %v", j.Passing, j.RerunKinds, j.Architect, one.Passing, one.RerunKinds, one.Architect)
	}
}

// TestCshapedJudgeSplitControl counts the second control's passing sets over every part's Job
// against the table's most (3), as one Job of the whole check counts them: with the control's
// delay seen in every set but PRJA-1's read with no form, each part passes at most 2 sets, under
// the most, and the check 5, over it. A part's own Job names no count of its own against the table.
func TestCshapedJudgeSplitControl(t *testing.T) {
	t.Parallel()
	shipped, err := cshapedReadSplit("cshaped/split.json")
	if err != nil {
		t.Fatal(err)
	}
	jobs := cshapedSplitJobs(t, shipped, "control", func(side, kind, issue, form string, pair, seq int) int {
		ms := cshapedAlike(side, kind, issue, form, pair, seq)
		if side == "head" && kind != cshapedWarmUp && (issue != "PRJA-1" || form != "noform") {
			ms += 60
		}
		return ms
	})
	j, err := cshapedJudgeSplit(jobs)
	if err != nil {
		t.Fatal(err)
	}
	if j.Passing != 5 || j.MaxPassing != 3 || j.ControlOK == nil || *j.ControlOK || len(j.Architect) == 0 {
		t.Errorf("the check: %d pass of at most %d, as required %v, to the architect %v; want 5, 3, not as required, named", j.Passing, j.MaxPassing, j.ControlOK, j.Architect)
	}
	for _, job := range jobs {
		pj := cshapedJudge(job.Plan, job.Starts, job.Reads)
		if pj.Passing > 2 || pj.ControlOK != nil || pj.Part != job.Plan.Part {
			t.Errorf("part %s's own judgement: %d pass, control as required %v, part %q; want at most 2, none, the part", job.Plan.Part, pj.Passing, pj.ControlOK, pj.Part)
		}
	}
}

// TestCshapedJudgeSplitNeedsEveryPart gives the check no result where a part's Job is missing or
// given twice, or where the Jobs are not one check's parts; through the command, from the Jobs'
// evidence directories.
func TestCshapedJudgeSplitNeedsEveryPart(t *testing.T) {
	t.Parallel()
	shipped, err := cshapedReadSplit("cshaped/split.json")
	if err != nil {
		t.Fatal(err)
	}
	jobs := cshapedSplitJobs(t, shipped, "record", cshapedAlike)
	dirs := map[string]string{}
	for _, job := range jobs {
		dir := filepath.Join(t.TempDir(), job.Plan.Part)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		cshapedWriteJSON(t, filepath.Join(dir, "plan.json"), job.Plan)
		for _, v := range job.Starts {
			if err := cshapedAppendJSONLines(filepath.Join(dir, "live-starts.jsonl"), v); err != nil {
				t.Fatal(err)
			}
		}
		for _, v := range job.Reads {
			if err := cshapedAppendJSONLines(filepath.Join(dir, "live-reads.jsonl"), v); err != nil {
				t.Fatal(err)
			}
		}
		dirs[job.Plan.Part] = dir
	}
	judge := func(parts ...string) error {
		var args []string
		for _, p := range parts {
			args = append(args, "-job", dirs[p])
		}
		return runCshapedJudgeSplit(args)
	}
	if err := judge("a", "b", "c"); err != nil {
		t.Fatalf("every part: %v", err)
	}
	for _, parts := range [][]string{{"a", "c"}, {"a", "b"}, {"b"}} {
		err := judge(parts...)
		if err == nil || !strings.Contains(err.Error(), "has no Job, so the check has no result") {
			t.Errorf("parts %v alone: %v, want no result", parts, err)
		}
	}
	if err := judge("a", "b", "c", "b"); err == nil || !strings.Contains(err.Error(), "part b has two Jobs") {
		t.Errorf("part b twice: %v", err)
	}
	other := cshapedSplitJobs(t, shipped, "calibration", cshapedAlike)
	if _, err := cshapedJudgeSplit([]cshapedSplitJob{jobs[0], jobs[1], other[2]}); err == nil {
		t.Error("a calibration's part judged with a record's")
	}
	reseeded := slices.Clone(jobs)
	reseeded[1].Plan.Seed++
	if _, err := cshapedJudgeSplit(reseeded); err == nil {
		t.Error("a part of another seed judged with the record's")
	}
	narrowed := slices.Clone(jobs)
	narrowed[2].Plan.Kinds = []string{cshapedComment}
	if _, err := cshapedJudgeSplit(narrowed); err == nil {
		t.Error("a part that ran fewer kinds than the split gives it was judged")
	}
	whole := cshapedTestPlan(t, "record", cshapedTestForms, nil)
	if _, err := cshapedJudgeSplit([]cshapedSplitJob{{Dir: "whole", Plan: whole}}); err == nil {
		t.Error("a whole Job's plan judged as a split")
	}
}

// TestCshapedScriptSplitPart runs the Job script's split_part: a part's kinds become the Job's live
// kinds, and in the record the stored sets run in the part marked stored alone; a role that does
// not split, a LIVE_KINDS beside the part and a part the split lacks each fail the Job. The whole
// script parses, since a quote left open in one function hides the rest of the script from bash.
func TestCshapedScriptSplitPart(t *testing.T) {
	t.Parallel()
	if out, err := exec.Command("bash", "-n", "cshaped/cshaped-v26.sh").CombinedOutput(); err != nil {
		t.Fatalf("bash -n cshaped/cshaped-v26.sh: %v: %s", err, out)
	}
	split, err := os.ReadFile("cshaped/split.json")
	if err != nil {
		t.Fatal(err)
	}
	fn := cshapedScriptFunc(t, "cshaped/cshaped-v26.sh", "split_part")
	run := func(role, part, liveKinds string) string {
		dir := t.TempDir()
		stored := "0"
		if role == "record" {
			stored = "1"
		}
		cmd := exec.Command("bash", "-c", `fail() { echo "FAILED $*"; exit 1; }
say() { :; }
`+fn+`split_part
echo "kinds=$LIVE_KINDS stored=$RECORD_STORED"`)
		cmd.Env = append(os.Environ(), "ROLE="+role, "SPLIT="+string(split), "SPLIT_PART="+part, "SPLIT_FILE="+filepath.Join(dir, "split.json"),
			"RECORD_STORED="+stored, "LIVE_KINDS="+liveKinds)
		out, _ := cmd.Output()
		return strings.TrimSpace(string(out))
	}
	for _, c := range []struct{ role, part, live, want string }{
		{"record", "a", "", "kinds=first stored=0"},
		{"record", "b", "", "kinds=minute stored=0"},
		{"record", "c", "", "kinds=comment warm stored=1"},
		{"control", "c", "", "kinds=comment warm stored=0"},
		{"calibration", "b", "", "kinds=minute stored=0"},
	} {
		if got := run(c.role, c.part, c.live); got != c.want {
			t.Errorf("%s part %s: %q, want %q", c.role, c.part, got, c.want)
		}
	}
	for _, c := range []struct{ role, part, live string }{
		{"rerun", "a", ""}, {"diagnostic", "a", ""}, {"record", "a", "first"}, {"record", "d", ""},
	} {
		if got := run(c.role, c.part, c.live); !strings.HasPrefix(got, "FAILED ") {
			t.Errorf("%s part %s LIVE_KINDS=%q: %q, want the Job failed", c.role, c.part, c.live, got)
		}
	}
}

// TestCshapedScriptPlaceCPU runs the Job script's place_cpu: on the CPU platform PLACE_CPU names the
// Job goes on; on another it stops with exit 75 and a PLACEMENT line before anything after it runs,
// so no build or read runs there.
func TestCshapedScriptPlaceCPU(t *testing.T) {
	t.Parallel()
	fn := cshapedScriptFunc(t, "cshaped/cshaped-v26.sh", "place_cpu")
	cpuinfo := filepath.Join(t.TempDir(), "cpuinfo")
	if err := os.WriteFile(cpuinfo, []byte("processor\t: 0\nvendor_id\t: AuthenticAMD\nmodel name\t: AMD EPYC 9B45\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(named string) (string, int) {
		cmd := exec.Command("bash", "-c", `say() { echo "$*"; }
`+fn+`place_cpu
echo "a read"`)
		cmd.Env = append(os.Environ(), "CPUINFO="+cpuinfo, "PLACE_CPU="+named, "NODE_NAME=n1")
		out, err := cmd.Output()
		code := 0
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		}
		return strings.TrimSpace(string(out)), code
	}
	if out, code := run("AMD EPYC 9B45"); code != 0 || out != "PLACEMENT cpu='AMD EPYC 9B45' as named node=n1\na read" {
		t.Errorf("on the named platform: exit %d, %q", code, out)
	}
	if out, code := run("AMD EPYC 9B14"); code != 75 || strings.Contains(out, "a read") || !strings.HasPrefix(out, "PLACEMENT wrong cpu='AMD EPYC 9B45' named='AMD EPYC 9B14'") {
		t.Errorf("on another platform: exit %d, %q; want exit 75 before the read", code, out)
	}
}
