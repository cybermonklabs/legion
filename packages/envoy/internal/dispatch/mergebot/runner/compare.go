package runner

import (
	"fmt"
	"slices"
	"strings"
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
	// Checks has one row for each RequiredChecks ID, in the table's order.
	Checks []CheckComparison
	// Targets has one row for each (label, architecture) of either side, the check labels
	// (DockerCanary, PostgresContract) left to their check rows.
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
		labels := make([]string, 0, len(leg.BEP.Summaries))
		for label := range leg.BEP.Summaries {
			labels = append(labels, label)
		}
		slices.Sort(labels)
		for _, label := range labels {
			executed, known := leg.Executed[label]
			out = append(out, TargetResult{Label: label, Arch: ArchOf(leg.Job), Status: leg.BEP.Summaries[label], Cached: known && !executed})
		}
	}
	return out
}

// conclusionOutcome reads a step's conclusion.
func conclusionOutcome(conclusion string) Outcome {
	switch conclusion {
	case "success":
		return Passed
	case "skipped":
		return NotOwed
	case "":
		return Missing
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

func (n NativeEvidence) leg(job NativeJob) *NativeLeg {
	for _, leg := range n.Legs {
		if leg.Job == job.Job && leg.Leg == job.Leg {
			return leg
		}
	}
	return nil
}

// jobOutcomes is each check ID's outcome in one job of a GitHub run: read from its steps'
// conclusions, and for a test leg read again from its evidence: the canary on a leg whose
// selection says docker, and its verdict over the labels its part requested.
func (n NativeEvidence) jobOutcomes(job NativeJob) map[string]Outcome {
	out := map[string]Outcome{}
	ran := len(job.Steps) > 0
	for _, check := range RequiredChecks {
		if check.Job != job.Job {
			continue
		}
		o := NotOwed
		if ran {
			if s, ok := job.step(check.Step); ok {
				o = conclusionOutcome(s.Conclusion)
			} else {
				o = Missing
			}
		}
		out[check.ID] = worse(out[check.ID], o)
	}
	if !strings.HasPrefix(job.Job, "test-") || job.Conclusion == "skipped" {
		return out
	}
	selected, ok := n.Selection.Legs[job.Job][job.Leg]
	if !ok {
		out["validate"] = worse(out["validate"], Missing)
		return out
	}
	if selected.Docker {
		canary := Missing
		if s, ok := job.step("Check the test Docker's contract"); ok && s.Conclusion != "skipped" {
			canary = conclusionOutcome(s.Conclusion)
		}
		out["ci-step"] = canary
	}
	if len(selected.Labels) > 0 {
		out["verdict"] = worse(out["verdict"], judgeLeg(n.leg(job), selected.Labels))
	}
	return out
}

// judgeLeg is the leg's verdict over its requested labels, as ci-leg.sh's judge reads
// bazel-cache verdict: a complete stream, and each requested label with a PASSED summary. A label
// with no judgment is missing.
func judgeLeg(leg *NativeLeg, requested []string) Outcome {
	if leg == nil || !leg.BEP.Present {
		return Missing
	}
	outcome := Passed
	if !leg.BEP.Started || !leg.BEP.Finished || !leg.BEP.LastMessage {
		outcome = Failed
	}
	for _, label := range requested {
		status, ok := leg.BEP.Summaries[canonicalLabel(label)]
		switch {
		case !ok:
			outcome = worse(outcome, Missing)
		case status != "PASSED":
			outcome = worse(outcome, Failed)
		}
	}
	return outcome
}

// nativeCheckOutcomes is each check ID's outcome over the whole GitHub run, ci-ok's browser rows
// read again from the browser legs' records.
func nativeCheckOutcomes(n NativeEvidence) map[string]Outcome {
	out := map[string]Outcome{}
	for _, job := range n.Jobs {
		for id, o := range n.jobOutcomes(job) {
			out[id] = worse(out[id], o)
		}
	}
	if out["browser-rows"] == Passed || out["browser-rows"] == Missing {
		if len(BrowserRowFaults(n.BrowserExpected, n.BrowserRecords())) > 0 {
			out["browser-rows"] = Failed
		}
	}
	return out
}

// BrowserRecords is each test-browser leg's records, in leg order.
func (n NativeEvidence) BrowserRecords() []BrowserRecord {
	var records []BrowserRecord
	for _, leg := range n.Legs {
		records = append(records, leg.Records...)
	}
	return records
}

// ciOkNeeds is ci-ok's needs: list in ci.yaml.
var ciOkNeeds = []string{"gate", "targets", "pr-title", "test-arm64", "test-x86_64", "test-browser", "daily-report", "private-names"}

// NativeVerdict reproduces ci-ok's conclusion of a GitHub group run from its evidence, as
// ci-ok-judge.sh and ci-ok's other steps reach it: each needed job succeeded, or skipped itself
// while targets succeeded, a failed test job admitted only where the untouched step said pass; on
// the merge bot's staging push, private-names succeeded; and ci-ok's own steps passed. A job's
// result is read from its steps and evidence, not from its recorded conclusion alone: a leg whose
// owed check failed or left no result (the canary of a docker leg, the verdict over a requested
// label, the graph checks) is failed.
func NativeVerdict(n NativeEvidence) Verdict {
	var v Verdict
	results := map[string]string{}
	failsGroup := map[string]bool{}
	for _, check := range RequiredChecks {
		if check.FailsGroup && check.Runner != nil {
			failsGroup[check.Job+"\x00"+check.ID] = true
		}
	}
	for _, job := range n.Jobs {
		result := job.Conclusion
		switch result {
		case "success", "skipped":
		case "":
			result = "failure"
			v.Reasons = append(v.Reasons, fmt.Sprintf("%s did not finish", job.name()))
		default:
			result = "failure"
		}
		if job.Job != "ci-ok" {
			for id, o := range n.jobOutcomes(job) {
				if failsGroup[job.Job+"\x00"+id] && (o == Failed || o == Missing) {
					result = "failure"
					v.Reasons = append(v.Reasons, fmt.Sprintf("%s: check %s %s", job.name(), id, o))
				}
			}
		}
		prior, ok := results[job.Job]
		switch {
		case !ok || prior == "skipped":
			results[job.Job] = result
		case result == "failure":
			results[job.Job] = "failure"
		}
	}
	admitted := map[string]bool{}
	if n.Untouched == "pass" {
		admitted = map[string]bool{"test-arm64": true, "test-x86_64": true, "test-browser": true}
	}
	targets := results["targets"]
	for _, job := range ciOkNeeds {
		if job == "private-names" {
			continue
		}
		result, ok := results[job]
		if !ok {
			result = "skipped"
		}
		if result == "success" || result == "skipped" && targets == "success" || result == "failure" && admitted[job] {
			continue
		}
		v.Reasons = append(v.Reasons, fmt.Sprintf("ci-ok: %s ended %s", job, result))
	}
	if n.Event == "push" && strings.HasPrefix(n.HeadBranch, "automation/merge-bot/") && results["private-names"] != "success" {
		v.Reasons = append(v.Reasons, fmt.Sprintf("ci-ok: private-names ended %q on the merge bot's staging push", results["private-names"]))
	}
	if n.Attempt != 1 {
		v.Reasons = append(v.Reasons, fmt.Sprintf("ci-ok: attempt %d of a group run", n.Attempt))
	}
	all := nativeCheckOutcomes(n)
	if o := all["browser-rows"]; o == Failed || o == Missing {
		v.Reasons = append(v.Reasons, fmt.Sprintf("ci-ok: browser rows %s: %s", o, strings.Join(BrowserRowFaults(n.BrowserExpected, n.BrowserRecords()), "; ")))
	}
	for _, job := range n.Jobs {
		if job.Job != "ci-ok" {
			continue
		}
		if s, ok := job.step("Judge the failed test legs against the group's change"); ok && conclusionOutcome(s.Conclusion) == Failed {
			v.Reasons = append(v.Reasons, "ci-ok: the untouched step failed")
		}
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

// runnerVerdict: the verdict reader over each architecture's requested labels: each with a
// PASSED result, and the runner's record that its stream was complete.
func runnerVerdict(r RunnerEvidence) Outcome {
	out := recorded("verdict")(r)
	for arch, labels := range r.Selection.Requested() {
		for _, label := range labels {
			out = worse(out, targetOutcome(r.Targets, label, arch))
		}
	}
	return out
}

func runnerBrowserRows(r RunnerEvidence) Outcome {
	if len(BrowserRowFaults(r.BrowserExpected, r.BrowserRecords)) > 0 {
		return Failed
	}
	return Passed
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
