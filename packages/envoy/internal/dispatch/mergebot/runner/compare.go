package runner

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// Verdict is a group run's verdict and the reasons it is not green.
type Verdict struct {
	Green   bool
	Reasons []string
}

// Comparison is a runner run held against a GitHub group run of the same staging.
type Comparison struct {
	Native Verdict
	Runner string
	// Checks compares the overall verdict for ci, or each check recorded by
	// the ci-ok workflow and its runner counterpart.
	Checks []CheckComparison
	// Targets compares ci-ok's per-architecture test results, excluding the
	// Docker and Postgres contract tests accounted for in Checks.
	Targets []TargetComparison
	// Agree says every check row and every target row agrees.
	Agree bool
}

// CheckComparison is one check's outcome on each side. A check the runner owes nothing for
// (NotNeeded) agrees whatever GitHub's outcome.
type CheckComparison struct {
	ID     string
	Owed   bool
	Native Outcome
	Runner Outcome
	Agree  bool
}

// TargetComparison is one target's result on each side; nil where that side has none. Keys are
// kept as each side recorded them and never compared across the routes.
type TargetComparison struct {
	Label  string
	Arch   string
	Native *TargetResult
	Runner *TargetResult
	Agree  bool
}

// CompareGroup compares only outcomes the two routes record independently.
func CompareGroup(native NativeEvidence, runner RunnerEvidence) Comparison {
	if native.singleCI {
		// The single job does not record the per-leg facts the runner compares.
		n, outcome := native.singleCIVerdict()
		r := runnerJudge(runner)
		agree := outcome != Missing && outcome == r
		return Comparison{
			Native: n, Runner: runner.Verdict, Agree: agree,
			Checks: []CheckComparison{{ID: mergebot.CICheck, Owed: true, Native: outcome, Runner: r, Agree: agree}},
		}
	}
	c := Comparison{Native: NativeVerdict(native), Runner: runner.Verdict, Agree: true}
	nativeChecks := nativeCheckOutcomes(native)
	nativeChecks["judge"] = Failed
	if c.Native.Green {
		nativeChecks["judge"] = Passed
	}
	var seen []string
	for _, check := range RequiredChecks {
		if check.Job == mergebot.CICheck || slices.Contains(seen, check.ID) {
			continue
		}
		seen = append(seen, check.ID)
		row := CheckComparison{ID: check.ID, Native: nativeChecks[check.ID], Runner: NotNeeded, Agree: true}
		if runnerOf := owedRunner(check.ID); runnerOf != nil {
			row.Owed = true
			row.Runner = runnerOf(runner)
			row.Agree = row.Native == row.Runner
		}
		c.Agree = c.Agree && row.Agree
		c.Checks = append(c.Checks, row)
	}
	nativeTargets, runnerTargets := byTarget(NativeTargets(native)), byTarget(runner.Targets)
	var keys []string
	for key := range nativeTargets {
		keys = append(keys, key)
	}
	for key := range runnerTargets {
		if _, ok := nativeTargets[key]; !ok {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	for _, key := range keys {
		n, r := nativeTargets[key], runnerTargets[key]
		label, arch, _ := strings.Cut(key, "\x00")
		row := TargetComparison{Label: label, Arch: arch, Native: n, Runner: r, Agree: n != nil && r != nil && n.Status == r.Status}
		c.Agree = c.Agree && row.Agree
		c.Targets = append(c.Targets, row)
	}
	return c
}

// Disagreements names each row that does not agree, one line each.
func (c Comparison) Disagreements() []string {
	var out []string
	for _, row := range c.Checks {
		if !row.Agree {
			out = append(out, fmt.Sprintf("check %s: GitHub %s, runner %s", row.ID, row.Native, row.Runner))
		}
	}
	for _, row := range c.Targets {
		if row.Agree {
			continue
		}
		status := func(t *TargetResult) string {
			if t == nil {
				return "no result"
			}
			return t.Status
		}
		out = append(out, fmt.Sprintf("target %s on %s: GitHub %s, runner %s", row.Label, row.Arch, status(row.Native), status(row.Runner)))
	}
	return out
}

func owedRunner(id string) func(RunnerEvidence) Outcome {
	for _, check := range RequiredChecks {
		if check.ID == id && check.Runner != nil {
			return check.Runner
		}
	}
	return nil
}

func byTarget(results []TargetResult) map[string]*TargetResult {
	out := map[string]*TargetResult{}
	for _, r := range results {
		if r.Label == DockerCanary || r.Label == PostgresContract {
			continue
		}
		key := r.Label + "\x00" + r.Arch
		prior, ok := out[key]
		if !ok {
			copied := r
			out[key] = &copied
			continue
		}
		if prior.Status == "PASSED" {
			prior.Status = r.Status
		}
		prior.Cached = prior.Cached && r.Cached
	}
	return out
}

// NativeTargets is each test result of a GitHub run's legs, from each leg's build events: its
// summary status, and cached where no result of it executed. The GitHub legs record no key.
func NativeTargets(n NativeEvidence) []TargetResult {
	var out []TargetResult
	for _, leg := range n.Legs {
		for _, label := range slices.Sorted(maps.Keys(leg.Summaries)) {
			executed, known := leg.Executed[label]
			out = append(out, TargetResult{Label: label, Arch: ArchOf(leg.Job), Status: leg.Summaries[label], Cached: known && !executed})
		}
	}
	return out
}

// conclusionOutcome reads a step's conclusion by cievidence's table: a step with no conclusion has
// no result, a step GitHub skipped is owed nothing, a pass passes, and every other conclusion fails.
func conclusionOutcome(conclusion string) Outcome {
	switch c := cievidence.Conclusion(conclusion); {
	case c == "":
		return Missing
	case c.RanNothing():
		return NotOwed
	case c.Class() == cievidence.ClassPass:
		return Passed
	default:
		return Failed
	}
}

func (j NativeJob) step(label string) (NativeStep, bool) {
	for _, s := range j.Steps {
		if s.Label == label {
			return s, true
		}
	}
	return NativeStep{}, false
}

// jobOutcomes is each check ID's outcome in one job of a GitHub run, read from its steps'
// conclusions; for a test leg whose selection says docker, a canary step that did not run is
// missing. A step that the run's own ci.yaml does not have (LoadNative labels the steps by it) was
// owed by no run of that file, so an entry the table gained after the run reads not owed. A leg's
// verdict is its own "Judge this leg" step, bazel-cache verdict as ci-leg.sh reads it; the
// comparison reads it and never judges the leg again.
func (n NativeEvidence) jobOutcomes(job NativeJob) map[string]Outcome {
	out := map[string]Outcome{}
	for _, check := range RequiredChecks {
		if check.Job != job.Job {
			continue
		}
		o := NotOwed
		if s, ok := job.step(check.Step); ok {
			o = conclusionOutcome(s.Conclusion)
		}
		out[check.ID] = worse(out[check.ID], o)
	}
	if !strings.HasPrefix(job.Job, "test-") || cievidence.Conclusion(job.Conclusion).RanNothing() {
		return out
	}
	selected, ok := n.Selection.Legs[job.Job][job.Leg]
	if !ok {
		out["validate"] = worse(out["validate"], Missing)
		return out
	}
	if selected.Docker {
		canary := Missing
		if s, ok := job.step("Check the test Docker's contract"); ok && !cievidence.Conclusion(s.Conclusion).RanNothing() {
			canary = conclusionOutcome(s.Conclusion)
		}
		out["ci-step"] = canary
	}
	return out
}

// nativeCheckOutcomes folds only the checks that belong to the ci-ok comparison.
func nativeCheckOutcomes(n NativeEvidence) map[string]Outcome {
	out := map[string]Outcome{}
	for _, job := range n.Jobs {
		if job.Job == mergebot.CICheck {
			continue
		}
		for id, o := range n.jobOutcomes(job) {
			out[id] = worse(out[id], o)
		}
	}
	return out
}

// NativeVerdict reads the selected job's verdict. Ci-ok can admit a failed
// test leg only when its untouched step explicitly admitted the failure.
func NativeVerdict(n NativeEvidence) Verdict {
	if n.singleCI {
		v, _ := n.singleCIVerdict()
		return v
	}
	var v Verdict
	results := map[string]cievidence.Conclusion{}
	reasons := map[string][]string{}
	failedOnGitHub := map[string]bool{}
	unadmitted := map[string]bool{}
	var jobs []string
	failsGroup := map[string]bool{}
	for _, check := range RequiredChecks {
		if check.FailsGroup && check.Runner != nil {
			failsGroup[check.Job+"\x00"+check.ID] = true
		}
	}
	for _, job := range n.Jobs {
		if !slices.Contains(jobs, job.Job) {
			jobs = append(jobs, job.Job)
		}
		result := cievidence.Conclusion(job.Conclusion)
		switch {
		case result.Class() == cievidence.ClassPass, result.RanNothing():
		case result == "":
			result = cievidence.ConclusionFailure
			unadmitted[job.Job] = true
			reasons[job.Job] = append(reasons[job.Job], fmt.Sprintf("%s did not finish", job.name()))
		default:
			unadmitted[job.Job] = unadmitted[job.Job] || result.Class() == cievidence.ClassCancelled
			failedOnGitHub[job.Job] = failedOnGitHub[job.Job] || result.Class() == cievidence.ClassFail
			result = cievidence.ConclusionFailure
		}
		if job.Job != mergebot.CIOKCheck {
			outcomes := n.jobOutcomes(job)
			for _, id := range slices.Sorted(maps.Keys(outcomes)) {
				if o := outcomes[id]; failsGroup[job.Job+"\x00"+id] && (o == Failed || o == Missing) {
					result = cievidence.ConclusionFailure
					unadmitted[job.Job] = unadmitted[job.Job] || o == Missing
					reasons[job.Job] = append(reasons[job.Job], fmt.Sprintf("%s: check %s %s", job.name(), id, o))
				}
			}
		}
		prior, ok := results[job.Job]
		switch {
		case !ok || prior.RanNothing():
			results[job.Job] = result
		case result.Class() == cievidence.ClassFail:
			results[job.Job] = cievidence.ConclusionFailure
		}
	}
	admitted := map[string]bool{}
	if n.Untouched == "pass" {
		admitted = map[string]bool{"test-arm64": true, "test-x86_64": true, "test-browser": true}
	}
	targets := results["targets"]
	staging := n.Event == "push" && strings.HasPrefix(n.HeadBranch, "automation/merge-bot/")
	for _, job := range n.CiOkNeeds {
		if job == "private-names" && staging {
			v.Reasons = append(v.Reasons, reasons[job]...)
			continue
		}
		result, ok := results[job]
		if !ok {
			result = cievidence.ConclusionSkipped
		}
		if result.Class() == cievidence.ClassPass || result.RanNothing() && targets.Class() == cievidence.ClassPass ||
			result.Class() == cievidence.ClassFail && admitted[job] && failedOnGitHub[job] && !unadmitted[job] {
			continue
		}
		v.Reasons = append(v.Reasons, reasons[job]...)
		v.Reasons = append(v.Reasons, fmt.Sprintf("ci-ok: %s ended %s", job, result))
	}
	for _, job := range jobs {
		if !slices.Contains(n.CiOkNeeds, job) {
			v.Reasons = append(v.Reasons, reasons[job]...)
		}
	}
	if staging && results["private-names"].Class() != cievidence.ClassPass {
		v.Reasons = append(v.Reasons, fmt.Sprintf("ci-ok: private-names ended %q on the merge bot's staging push", results["private-names"]))
	}
	if n.Event == "push" && n.Attempt != 1 {
		v.Reasons = append(v.Reasons, fmt.Sprintf("ci-ok: attempt %d of a merge-bot staging run", n.Attempt))
	}
	all := nativeCheckOutcomes(n)
	if o := all["browser-rows"]; o == Failed || o == Missing {
		v.Reasons = append(v.Reasons, fmt.Sprintf("ci-ok: browser rows %s", o))
	}
	ciOk := false
	for _, job := range n.Jobs {
		if job.Job != mergebot.CIOKCheck {
			continue
		}
		ciOk = true
		if s, ok := job.step("Judge the failed test legs against the group's change"); ok && conclusionOutcome(s.Conclusion) == Failed {
			v.Reasons = append(v.Reasons, "ci-ok: the untouched step failed")
		}
		if cievidence.Conclusion(job.Conclusion).Class() != cievidence.ClassPass {
			v.Reasons = append(v.Reasons, fmt.Sprintf("ci-ok concluded %q", job.Conclusion))
		}
	}
	if !ciOk {
		v.Reasons = append(v.Reasons, "the run has no ci-ok job")
	}
	v.Green = len(v.Reasons) == 0
	return v
}

func (n NativeEvidence) singleCIVerdict() (Verdict, Outcome) {
	if len(n.Jobs) != 1 || n.Jobs[0].Job != mergebot.CICheck || n.Jobs[0].Leg != "" {
		return Verdict{Reasons: []string{"the run has no single ci job"}}, Missing
	}
	job := n.Jobs[0]
	out := conclusionOutcome(job.Conclusion)
	if !cievidence.Conclusion(job.Conclusion).Ended() || out == NotOwed {
		out = Missing
	}
	var v Verdict
	if out != Passed {
		v.Reasons = append(v.Reasons, fmt.Sprintf("ci concluded %q", job.Conclusion))
	}
	add := func(outcome Outcome, reason string) {
		out = worse(out, outcome)
		v.Reasons = append(v.Reasons, reason)
	}
	buildSeen := false
	for _, step := range job.Steps {
		build := step.Label == mergebot.BazelBuildStep
		buildSeen = buildSeen || build
		o := conclusionOutcome(step.Conclusion)
		if o == Passed || o == NotOwed && !build {
			continue
		}
		if !cievidence.Conclusion(step.Conclusion).Ended() || o == NotOwed {
			o = Missing
		}
		add(o, fmt.Sprintf("ci: step %q %s", step.Label, o))
	}
	if !buildSeen {
		add(Missing, fmt.Sprintf("ci: missing step %q", mergebot.BazelBuildStep))
	}
	switch {
	case n.bazelErr != nil:
		add(Missing, n.bazelErr.Error())
	case n.bazel.Command != "test":
		add(Missing, fmt.Sprintf("ci: bazel-bep records command %q, not test", n.bazel.Command))
	case n.bazel.ExitCode != 0:
		add(Failed, fmt.Sprintf("ci: bazel test exited %d", n.bazel.ExitCode))
	}
	var failed []string
	for label, status := range n.bazel.Summaries {
		if status != "PASSED" && status != "FLAKY" {
			failed = append(failed, label)
		}
	}
	slices.Sort(failed)
	for _, label := range failed {
		add(Failed, fmt.Sprintf("ci: %s %s", label, n.bazel.Summaries[label]))
	}
	v.Green = out == Passed
	return v, out
}

func (j NativeJob) name() string {
	if j.Leg == "" {
		return j.Job
	}
	return fmt.Sprintf("%s (%s)", j.Job, j.Leg)
}

// The runner's side of each owed check that is read from its run rather than recorded.

// runnerCIStep: each architecture whose selection holds a docker leg owes the canary's result.
func runnerCIStep(r RunnerEvidence) Outcome {
	arches := r.Selection.dockerArches()
	if len(arches) == 0 {
		return NotOwed
	}
	out := Passed
	for _, arch := range arches {
		out = worse(out, targetOutcome(r.Targets, DockerCanary, arch))
	}
	return out
}

// runnerServiceSettings: the Postgres contract test, owed where a host leg has work.
func runnerServiceSettings(r RunnerEvidence) Outcome {
	out := NotOwed
	for _, t := range r.Targets {
		if t.Label == PostgresContract {
			out = worse(out, statusOutcome(t.Status))
		}
	}
	if out == NotOwed && r.Selection.hostWork() {
		return Missing
	}
	return out
}

// runnerPrepare: a test left out by MERGE_BOT_RUNNER_EXCLUDE_TAGS is a preparation the runner has
// not taken over, so the run owes it and has no result.
func runnerPrepare(r RunnerEvidence) Outcome {
	if len(r.ExcludedTags) > 0 {
		return Missing
	}
	return Passed
}

// runnerTests: the runner's bazel test of the union of the parts ran to its end. As ci-leg.sh's
// ordinary step, which succeeds unless its run was cut, it fails only on a cut run; a failed test
// is the verdict's.
func runnerTests(r RunnerEvidence) Outcome {
	return recorded("tests")(r)
}

// runnerVerdict: the runner's record of bazel-cache verdict over each architecture's BEP and its
// requested labels, and each requested label with a PASSED result among its targets.
func runnerVerdict(r RunnerEvidence) Outcome {
	out := recorded("verdict")(r)
	for arch, labels := range r.Selection.Requested() {
		for _, label := range labels {
			out = worse(out, targetOutcome(r.Targets, label, arch))
		}
	}
	return out
}

func runnerJudge(r RunnerEvidence) Outcome {
	switch r.Verdict {
	case "green":
		return Passed
	case "red":
		return Failed
	default:
		return Missing
	}
}

func targetOutcome(results []TargetResult, label, arch string) Outcome {
	out := Missing
	for _, t := range results {
		if canonicalLabel(t.Label) == canonicalLabel(label) && t.Arch == arch {
			if out == Missing {
				out = statusOutcome(t.Status)
			} else {
				out = worse(out, statusOutcome(t.Status))
			}
		}
	}
	return out
}

func statusOutcome(status string) Outcome {
	if status == "PASSED" {
		return Passed
	}
	return Failed
}
