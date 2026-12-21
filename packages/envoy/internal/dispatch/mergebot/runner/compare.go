package runner

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/cievidence"
)

// GroupVerdict is a group run's verdict and the reasons it is not green.
type GroupVerdict struct {
	Green   bool
	Reasons []string
}

// Comparison is a runner run held against a GitHub group run of the same staging.
type Comparison struct {
	Native GroupVerdict
	Runner string
	// Checks has one row for each RequiredChecks ID, in the table's order.
	Checks []CheckComparison
	// Targets has one row for each (label, architecture) of either side, the check labels
	// (DockerCanary, PostgresContract) left to their check rows.
	Targets []TargetComparison
	// Unknown names what keeps the comparison from being judged, one line each: each GitHub leg
	// with build events that kept no result rows, then each target row a side holds no input key
	// of. Missing evidence never agrees.
	Unknown []string
	// Agree says every check row and every target row agrees, and nothing is unknown.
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
// kept as each side recorded them and never compared across the routes. Unknown says why a row
// with a result on each side cannot be judged: a side holds no input key of the target, so no
// flaky-test exception at its inputs can be read. Such a row does not agree.
type TargetComparison struct {
	Label   string
	Arch    string
	Native  *TargetResult
	Runner  *TargetResult
	Unknown string
	Agree   bool
}

// CompareGroup holds the runner's evidence against GitHub's for one staging: for each required
// check both outcomes and whether they agree, and for each target of either side both results.
// The shadow report and R1's reader call it; the merge decider never does.
func CompareGroup(native NativeEvidence, runner RunnerEvidence) Comparison {
	c := Comparison{Native: NativeVerdict(native), Runner: runner.Verdict, Agree: true}
	nativeChecks := nativeCheckOutcomes(native)
	nativeChecks["judge"] = Failed
	if c.Native.Green {
		nativeChecks["judge"] = Passed
	}
	var seen []string
	for _, check := range RequiredChecks {
		if slices.Contains(seen, check.ID) {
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
	for _, leg := range native.Legs {
		if leg.Keys == nil && len(leg.Summaries) > 0 {
			c.Unknown = append(c.Unknown, fmt.Sprintf("GitHub's %s (%s) kept no result rows", leg.Job, leg.Leg))
		}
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
		row := TargetComparison{Label: label, Arch: arch, Native: n, Runner: r}
		switch {
		case n == nil || r == nil:
		case n.Key == "":
			row.Unknown = "GitHub holds no input key of it"
		case r.Key == "":
			row.Unknown = "the runner holds no input key of it"
		}
		if row.Unknown != "" {
			c.Unknown = append(c.Unknown, fmt.Sprintf("target %s on %s: %s", label, arch, row.Unknown))
		}
		row.Agree = n != nil && r != nil && n.Status == r.Status && row.Unknown == ""
		c.Agree = c.Agree && row.Agree
		c.Targets = append(c.Targets, row)
	}
	return c
}

// Disagreements names each row that does not agree, one line each; a row that cannot be judged is
// in Unknown instead.
func (c Comparison) Disagreements() []string {
	var out []string
	for _, row := range c.Checks {
		if !row.Agree {
			out = append(out, fmt.Sprintf("check %s: GitHub %s, runner %s", row.ID, row.Native, row.Runner))
		}
	}
	for _, row := range c.Targets {
		if row.Agree || row.Unknown != "" {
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

// byTarget is each (label, architecture)'s results together: the first status that did not pass,
// cached where each was, and every key (TargetResult.Key), none where one result has none.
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
		prior.Key = joinKeys(prior.Key, r.Key)
	}
	return out
}

// joinKeys is the keys of a and b (each TargetResult.Key) as one Key: empty where either is.
func joinKeys(a, b string) string {
	if a == "" || b == "" {
		return ""
	}
	keys := strings.Fields(a)
	for _, k := range strings.Fields(b) {
		if !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return strings.Join(keys, " ")
}

// NativeTargets is each test result of a GitHub run's legs, from each leg's build events: its
// summary status, cached where no result of it executed, and its key from the leg's result rows,
// empty where the leg kept no row of it or a row of it holds no whole key.
func NativeTargets(n NativeEvidence) []TargetResult {
	var out []TargetResult
	for _, leg := range n.Legs {
		for _, label := range slices.Sorted(maps.Keys(leg.Summaries)) {
			executed, known := leg.Executed[label]
			out = append(out, TargetResult{Label: label, Arch: ArchOf(leg.Job), Status: leg.Summaries[label], Key: leg.Keys[label], Cached: known && !executed})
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
// owed by no run of that file, so an entry the table gained after the run reads not owed. A job
// GitHub did not skip that lists no steps shows no result of any step, so each of its checks is
// missing. A leg's verdict is its own "Judge this leg" step, bazel-cache verdict as ci-leg.sh
// reads it; the comparison reads it and never judges the leg again.
func (n NativeEvidence) jobOutcomes(job NativeJob) map[string]Outcome {
	out := map[string]Outcome{}
	ran := !cievidence.Conclusion(job.Conclusion).RanNothing()
	for _, check := range RequiredChecks {
		if check.Job != job.Job {
			continue
		}
		o := NotOwed
		if s, ok := job.step(check.Step); ok {
			o = conclusionOutcome(s.Conclusion)
		} else if ran && len(job.Steps) == 0 {
			o = Missing
		}
		out[check.ID] = worse(out[check.ID], o)
	}
	if !strings.HasPrefix(job.Job, "test-") || !ran {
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

// nativeCheckOutcomes is each check ID's outcome over the whole GitHub run.
func nativeCheckOutcomes(n NativeEvidence) map[string]Outcome {
	out := map[string]Outcome{}
	for _, job := range n.Jobs {
		for id, o := range n.jobOutcomes(job) {
			out[id] = worse(out[id], o)
		}
	}
	return out
}

// nativeJob is one ci.yaml job of a GitHub run, its legs together, as NativeVerdict judges it.
type nativeJob struct {
	// result is the job's result as ci-ok's needs read it: failure where a leg failed on GitHub,
	// did not finish, or failed or left no result of a check that fails the group.
	result  cievidence.Conclusion
	reasons []string
	// failedOnGitHub: a leg's own conclusion failed. unadmittable: a leg was cancelled or did not
	// finish, or a check that fails the group left no result.
	failedOnGitHub, unadmittable bool
}

// nativeJobs is each job of the run, in the order the run lists them first.
func (n NativeEvidence) nativeJobs() (map[string]*nativeJob, []string) {
	jobs := map[string]*nativeJob{}
	var order []string
	for _, leg := range n.Jobs {
		j := jobs[leg.Job]
		if j == nil {
			j = &nativeJob{result: cievidence.ConclusionSkipped}
			jobs[leg.Job] = j
			order = append(order, leg.Job)
		}
		result := cievidence.Conclusion(leg.Conclusion)
		switch {
		case result.Class() == cievidence.ClassPass, result.RanNothing():
		case result == "":
			result = cievidence.ConclusionFailure
			j.unadmittable = true
			j.reasons = append(j.reasons, fmt.Sprintf("%s did not finish", leg.name()))
		default:
			j.unadmittable = j.unadmittable || result.Class() == cievidence.ClassCancelled
			j.failedOnGitHub = j.failedOnGitHub || result.Class() == cievidence.ClassFail
			result = cievidence.ConclusionFailure
		}
		if leg.Job != "ci-ok" {
			outcomes := n.jobOutcomes(leg)
			for _, id := range slices.Sorted(maps.Keys(outcomes)) {
				if o := outcomes[id]; failsGroup(leg.Job, id) && (o == Failed || o == Missing) {
					result = cievidence.ConclusionFailure
					j.unadmittable = j.unadmittable || o == Missing
					j.reasons = append(j.reasons, fmt.Sprintf("%s: check %s %s", leg.name(), id, o))
				}
			}
		}
		if j.result.RanNothing() || result.Class() == cievidence.ClassFail {
			j.result = result
		}
	}
	return jobs, order
}

// failsGroup says a failure of check id in job fails a group run and the runner owes it.
func failsGroup(job, id string) bool {
	return slices.ContainsFunc(RequiredChecks, func(c Check) bool {
		return c.Job == job && c.ID == id && c.FailsGroup && c.Runner != nil
	})
}

// admits says ci-ok admits the failed test job: ci-ok-judge.sh admits only test-arm64, test-x86_64
// and test-browser, only a job whose GitHub result is failure, and only where the untouched step,
// which ci.yaml runs on attempt 1 alone, said pass; that step speaks only of legs whose verdict
// failed, so no leg may be cancelled or unfinished and no check that fails the group may have left
// no result.
func (n NativeEvidence) admits(name string, j *nativeJob) bool {
	return n.Untouched == "pass" && n.Attempt == 1 && slices.Contains([]string{"test-arm64", "test-x86_64", "test-browser"}, name) &&
		j.failedOnGitHub && !j.unadmittable
}

// stagingPush says the run is the merge bot's staging push, as ci-ok-judge.sh reads it.
func (n NativeEvidence) stagingPush() bool {
	return n.Event == "push" && strings.HasPrefix(n.HeadBranch, "automation/merge-bot/")
}

// NativeVerdict reproduces ci-ok's conclusion of a GitHub group run from its evidence, as
// ci-ok-judge.sh and ci-ok's other steps reach it: each needed job succeeded, or skipped itself
// while targets succeeded, a failed test job admitted only where ci-ok admits it (admits); on the
// merge bot's staging push, private-names succeeded and the run is its first attempt; ci-ok's own
// steps passed; and ci-ok itself succeeded. A job's result is read from its steps, not from its
// recorded conclusion alone: a leg whose owed check failed or left no result (the canary of a
// docker leg, its verdict step, the graph checks) is failed, and an admitted job's failed checks
// then fail nothing, while a check that left no result fails it still.
func NativeVerdict(n NativeEvidence) GroupVerdict {
	var v GroupVerdict
	jobs, order := n.nativeJobs()
	staging := n.stagingPush()
	targets := cievidence.ConclusionSkipped
	if j := jobs["targets"]; j != nil {
		targets = j.result
	}
	for _, name := range n.CiOkNeeds {
		j := jobs[name]
		if j == nil {
			j = &nativeJob{result: cievidence.ConclusionSkipped}
		}
		if name == "private-names" && staging {
			v.Reasons = append(v.Reasons, j.reasons...)
			continue
		}
		if j.result.Class() == cievidence.ClassPass || j.result.RanNothing() && targets.Class() == cievidence.ClassPass || n.admits(name, j) {
			continue
		}
		v.Reasons = append(v.Reasons, j.reasons...)
		v.Reasons = append(v.Reasons, fmt.Sprintf("ci-ok: %s ended %s", name, j.result))
	}
	for _, name := range order {
		if !slices.Contains(n.CiOkNeeds, name) {
			v.Reasons = append(v.Reasons, jobs[name].reasons...)
		}
	}
	if staging {
		if names := jobs["private-names"]; names == nil || names.result.Class() != cievidence.ClassPass {
			result := cievidence.Conclusion("")
			if names != nil {
				result = names.result
			}
			v.Reasons = append(v.Reasons, fmt.Sprintf("ci-ok: private-names ended %q on the merge bot's staging push", result))
		}
		if n.Attempt != 1 {
			v.Reasons = append(v.Reasons, fmt.Sprintf("ci-ok: attempt %d of a merge-bot staging run", n.Attempt))
		}
	}
	if o := nativeCheckOutcomes(n)["browser-rows"]; o == Failed || o == Missing {
		v.Reasons = append(v.Reasons, fmt.Sprintf("ci-ok: browser rows %s", o))
	}
	ciOk := false
	for _, job := range n.Jobs {
		if job.Job != "ci-ok" {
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
