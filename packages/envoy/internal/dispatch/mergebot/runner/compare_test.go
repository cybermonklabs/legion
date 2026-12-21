package runner

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The three captured GitHub group runs (testdata/native/README.md says how each was read and
// trimmed).
const (
	// greenStaging is the merge bot's staging run of #7055 alone on main b53a7a8d: green.
	greenStaging = "50503770135"
	// redGroup is a staging run whose test-x86_64 (12) failed
	// //packages/daemon/internal/daemon:daemon_group5_test; its untouched step said fail, so ci-ok
	// failed.
	redGroup = "50559890508"
	// greenBrowser is a green staging run whose seven test-browser legs ran 22 browser targets.
	greenBrowser = "50554931514"
)

func load(t *testing.T, run string) NativeEvidence {
	t.Helper()
	n, err := LoadNative(filepath.Join("testdata", "native", run))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func ciOkConclusion(t *testing.T, n NativeEvidence) string {
	t.Helper()
	for _, job := range n.Jobs {
		if job.Job == "ci-ok" {
			return job.Conclusion
		}
	}
	t.Fatalf("run %d has no ci-ok job", n.RunID)
	return ""
}

// runnerFromNative is a runner run that saw exactly what the GitHub run saw: each check the
// runner records with GitHub's outcome, the same targets and statuses, and the canary and the
// Postgres contract as targets. Its keys are its own (runnerKey), as a runner key holds the
// runner's executing environment and never equals a GitHub key.
func runnerFromNative(n NativeEvidence) RunnerEvidence {
	checks := maps.Clone(nativeCheckOutcomes(n))
	r := RunnerEvidence{Verdict: "red", Selection: n.Selection, Checks: checks}
	if NativeVerdict(n).Green {
		r.Verdict = "green"
	}
	r.Targets = NativeTargets(n)
	for i := range r.Targets {
		r.Targets[i].Key = runnerKey(r.Targets[i].Key)
	}
	status := map[Outcome]string{Passed: "PASSED", Failed: "FAILED"}
	if s, ok := status[checks["ci-step"]]; ok {
		for _, arch := range n.Selection.dockerArches() {
			r.Targets = append(r.Targets, TargetResult{Label: DockerCanary, Arch: arch, Status: s})
		}
	}
	if s, ok := status[checks["service-settings"]]; ok {
		r.Targets = append(r.Targets, TargetResult{Label: PostgresContract, Arch: "x86_64", Status: s})
	}
	return r
}

// runnerKey is a runner side's own key for each GitHub key of a TargetResult.Key, the SHA-256 of
// `runner <key>`; empty for none.
func runnerKey(native string) string {
	var keys []string
	for _, k := range strings.Fields(native) {
		keys = append(keys, fmt.Sprintf("%x", sha256.Sum256([]byte("runner "+k))))
	}
	slices.Sort(keys)
	return strings.Join(keys, " ")
}

// NativeVerdict reproduces GitHub's ci-ok conclusion of each captured run.
func TestNativeVerdictReproducesCiOk(t *testing.T) {
	for run, wantGreen := range map[string]bool{greenStaging: true, redGroup: false, greenBrowser: true} {
		t.Run(run, func(t *testing.T) {
			n := load(t, run)
			if got := ciOkConclusion(t, n) == "success"; got != wantGreen {
				t.Fatalf("captured ci-ok concluded %q; the fixture is not the run it names", ciOkConclusion(t, n))
			}
			v := NativeVerdict(n)
			if v.Green != wantGreen {
				t.Fatalf("NativeVerdict green=%v, GitHub's ci-ok concluded %s; reasons:\n%s", v.Green, ciOkConclusion(t, n), strings.Join(v.Reasons, "\n"))
			}
			if !wantGreen && !slices.ContainsFunc(v.Reasons, func(r string) bool {
				return strings.Contains(r, "test-x86_64 (12)") || strings.Contains(r, "ci-ok: test-x86_64 ended failure")
			}) {
				t.Fatalf("the red run's reasons do not name its failed leg:\n%s", strings.Join(v.Reasons, "\n"))
			}
		})
	}
}

// asMergeGroup makes a captured staging push the queue's merge_group run of the same commit.
func asMergeGroup(n *NativeEvidence) {
	n.Event = "merge_group"
	n.HeadBranch = "gh-readonly-queue/main/pr-7055-b53a7a8d"
}

// assertVerdict fails t unless v is green where reason is empty, and otherwise red giving reason;
// alone, it is the only reason.
func assertVerdict(t *testing.T, v GroupVerdict, reason string, alone bool) {
	t.Helper()
	switch {
	case reason == "" && !v.Green:
		t.Fatalf("want green; reasons:\n%s", strings.Join(v.Reasons, "\n"))
	case reason != "" && (v.Green || !slices.Contains(v.Reasons, reason) || alone && len(v.Reasons) != 1):
		t.Fatalf("want red for %q (alone: %v); green=%v, reasons:\n%s", reason, alone, v.Green, strings.Join(v.Reasons, "\n"))
	}
}

// NativeVerdict judges each group route as ci.yaml's ci-ok does: only the merge bot's staging push
// refuses an attempt after the first, since a merge group's failed jobs may run again in the same
// run; the staging push requires that private-names ran and succeeded; and elsewhere private-names
// is judged as every other needed job.
func TestNativeVerdictJudgesEachGroupRouteAsCiOkDoes(t *testing.T) {
	for _, row := range []struct {
		name   string
		mutate func(t *testing.T, n *NativeEvidence)
		// reason is the reason the verdict must give; empty where it stays green.
		reason string
	}{
		{
			name:   "a merge group's second attempt",
			mutate: func(t *testing.T, n *NativeEvidence) { asMergeGroup(n); n.Attempt = 2 },
		},
		{
			name:   "a staging push's second attempt",
			mutate: func(t *testing.T, n *NativeEvidence) { n.Attempt = 2 },
			reason: "ci-ok: attempt 2 of a merge-bot staging run",
		},
		{
			name: "a merge group whose private-names failed",
			mutate: func(t *testing.T, n *NativeEvidence) {
				asMergeGroup(n)
				jobLeg(t, n, "private-names", "").Conclusion = "failure"
			},
			reason: "ci-ok: private-names ended failure",
		},
		{
			// Skipped, since the rule for every other job passes a job that skipped itself while
			// targets succeeded.
			name:   "a staging push whose private-names skipped",
			mutate: func(t *testing.T, n *NativeEvidence) { jobLeg(t, n, "private-names", "").Conclusion = "skipped" },
			reason: `ci-ok: private-names ended "skipped" on the merge bot's staging push`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			n := load(t, greenStaging)
			row.mutate(t, &n)
			assertVerdict(t, NativeVerdict(n), row.reason, true)
		})
	}
}

// ci-ok admits a failed test job where its untouched step said pass, and so does NativeVerdict: the
// admitted job's failed checks then fail no verdict. ci-ok-judge.sh admits only a job whose GitHub
// result is failure, and the untouched step speaks only of legs whose verdict failed. So a failed
// leg the untouched step did not admit stays red; so does a job with a cancelled or unfinished leg;
// so does a job whose legs GitHub passed, whatever check failed in them; and an owed check that
// left no result stays red in any job.
func TestNativeVerdictAdmitsWhatCiOkAdmits(t *testing.T) {
	for _, row := range []struct {
		name      string
		untouched string
		mutate    func(t *testing.T, n *NativeEvidence)
		// reason is a reason the verdict must give; empty where it is green.
		reason string
	}{
		{name: "a failed leg the untouched step admitted", untouched: "pass"},
		{
			// ci.yaml runs the untouched step on attempt 1 alone, so a later attempt's ci-ok
			// reads no verdict and admits nothing.
			name:      "a failed leg the untouched step admitted, on a merge group's second attempt",
			untouched: "pass",
			mutate:    func(t *testing.T, n *NativeEvidence) { asMergeGroup(n); n.Attempt = 2 },
			reason:    "ci-ok: test-x86_64 ended failure",
		},
		{name: "a failed leg the untouched step did not admit", untouched: "fail", reason: "ci-ok: test-x86_64 ended failure"},
		{
			name:      "a cancelled leg beside the failed one",
			untouched: "pass",
			mutate:    func(t *testing.T, n *NativeEvidence) { jobLeg(t, n, "test-x86_64", "1").Conclusion = "cancelled" },
			reason:    "ci-ok: test-x86_64 ended failure",
		},
		{
			name:      "an unfinished leg beside the failed one",
			untouched: "pass",
			mutate:    func(t *testing.T, n *NativeEvidence) { jobLeg(t, n, "test-x86_64", "1").Conclusion = "" },
			reason:    "ci-ok: test-x86_64 ended failure",
		},
		{
			name:      "a docker leg GitHub passed whose canary was skipped",
			untouched: "pass",
			mutate: func(t *testing.T, n *NativeEvidence) {
				concludeStep(t, dockerLeg(t, n, "test-arm64", "1"), "Check the test Docker's contract", "skipped")
			},
			reason: "test-arm64 (1): check ci-step missing",
		},
		{
			name:      "a leg GitHub passed whose graph checks failed",
			untouched: "pass",
			mutate: func(t *testing.T, n *NativeEvidence) {
				concludeStep(t, jobLeg(t, n, "test-arm64", "1"), "Check the graph, its inputs, the image triggers and the Go test name lists", "failure")
			},
			reason: "test-arm64 (1): check graph-checks failed",
		},
		{
			name:      "the failed leg's own canary left no result",
			untouched: "pass",
			mutate: func(t *testing.T, n *NativeEvidence) {
				leg := n.Selection.Legs["test-x86_64"]["12"]
				leg.Docker = true
				n.Selection.Legs["test-x86_64"]["12"] = leg
			},
			reason: "test-x86_64 (12): check ci-step missing",
		},
		{
			name:      "a docker leg GitHub passed whose canary was skipped, beside a failed leg of its job",
			untouched: "pass",
			mutate: func(t *testing.T, n *NativeEvidence) {
				canary := dockerLeg(t, n, "test-arm64", "1")
				// test-arm64 (2) fails by its verdict alone, so the job has a leg GitHub failed and
				// only the missing canary keeps it from admission.
				failed := jobLeg(t, n, "test-arm64", "2")
				concludeStep(t, failed, "Judge this leg", "failure")
				failed.Conclusion = "failure"
				concludeStep(t, canary, "Check the test Docker's contract", "skipped")
			},
			reason: "test-arm64 (1): check ci-step missing",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			n := load(t, redGroup)
			if n.Untouched != "fail" || jobLeg(t, &n, "test-x86_64", "12").Conclusion != "failure" {
				t.Fatalf("the red run's untouched step said %q; want fail, over a failed test-x86_64 (12)", n.Untouched)
			}
			// The run as ci-ok ends it where it admits the failed leg: its judge step and the job
			// itself succeed.
			ci := jobLeg(t, &n, "ci-ok", "")
			judge := slices.IndexFunc(ci.Steps, func(s NativeStep) bool { return s.Label == "Judge every job of this run" })
			if judge < 0 {
				t.Fatal("ci-ok has no step \"Judge every job of this run\"")
			}
			ci.Steps[judge].Conclusion = "success"
			ci.Conclusion = "success"
			n.Untouched = row.untouched
			if row.mutate != nil {
				row.mutate(t, &n)
			}
			assertVerdict(t, NativeVerdict(n), row.reason, false)
		})
	}
}

// A runner run that saw what the GitHub run saw, with keys of its own, agrees with it on every
// row, and the comparison reads every check ID and every target of both sides, each GitHub target
// with its status and the key its leg's rows hold (testdata/native/README.md says how each was
// written).
func TestCompareGroupAgreesWithAFaithfulRunner(t *testing.T) {
	for _, run := range []string{greenStaging, redGroup, greenBrowser} {
		t.Run(run, func(t *testing.T) {
			n := load(t, run)
			c := CompareGroup(n, runnerFromNative(n))
			if !c.Agree {
				t.Fatalf("disagreements:\n%s\nunknown:\n%s", strings.Join(c.Disagreements(), "\n"), strings.Join(c.Unknown, "\n"))
			}
			ids := map[string]bool{}
			for _, check := range RequiredChecks {
				ids[check.ID] = true
			}
			if len(c.Checks) != len(ids) {
				t.Fatalf("%d check rows, want one for each of the %d RequiredChecks IDs", len(c.Checks), len(ids))
			}
			if len(c.Targets) < 100 {
				t.Fatalf("only %d target rows: the comparison read too little of the run", len(c.Targets))
			}
			written := map[string]string{}
			for _, leg := range n.Legs {
				for label := range leg.Summaries {
					written[label+"\x00"+ArchOf(leg.Job)] = fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%d %s-%s %s", n.RunID, leg.Job, leg.Leg, label)))
				}
			}
			for _, row := range c.Targets {
				if row.Native == nil || row.Native.Arch == "" || row.Native.Status == "" || row.Native.Key != written[row.Label+"\x00"+row.Arch] {
					t.Fatalf("target row %+v: want a native result with its architecture, its status and the key its leg's rows hold, %s", row, written[row.Label+"\x00"+row.Arch])
				}
			}
			if run == redGroup {
				failed := slices.IndexFunc(c.Targets, func(row TargetComparison) bool {
					return row.Label == "//packages/daemon/internal/daemon:daemon_group5_test" && row.Arch == "x86_64"
				})
				if failed < 0 || c.Targets[failed].Native.Status != "FAILED" {
					t.Fatalf("the red run's failed target is not read FAILED on x86_64")
				}
			}
		})
	}
}

// A test leg GitHub skipped ran nothing, so the checks it would owe are owed by no one, also where
// the job lists no steps, as a job GitHub skipped lists none.
func TestASkippedLegThatListsNoStepsOwesNothing(t *testing.T) {
	n := load(t, greenStaging)
	leg := jobLeg(t, &n, "test-x86_64", "1")
	leg.Conclusion, leg.Steps = "skipped", nil
	for id, o := range n.jobOutcomes(*leg) {
		if o != NotOwed {
			t.Errorf("check %s of the skipped leg is %s, want %s", id, o, NotOwed)
		}
	}
	assertVerdict(t, NativeVerdict(n), "", false)
}

func jobLeg(t *testing.T, n *NativeEvidence, job, leg string) *NativeJob {
	t.Helper()
	for i := range n.Jobs {
		if n.Jobs[i].Job == job && n.Jobs[i].Leg == leg {
			return &n.Jobs[i]
		}
	}
	t.Fatalf("run %d has no %s (%s)", n.RunID, job, leg)
	return nil
}

// dockerLeg is jobLeg for a leg whose selection entry says docker, which a canary control needs.
func dockerLeg(t *testing.T, n *NativeEvidence, job, leg string) *NativeJob {
	t.Helper()
	if !n.Selection.Legs[job][leg].Docker {
		t.Fatalf("%s (%s) is no docker leg in the capture", job, leg)
	}
	return jobLeg(t, n, job, leg)
}

// legOf is the bazel-bep leg of job and leg in n.
func legOf(t *testing.T, n *NativeEvidence, job, leg string) *NativeLeg {
	t.Helper()
	for _, l := range n.Legs {
		if l.Job == job && l.Leg == leg {
			return l
		}
	}
	t.Fatalf("run %d has no leg artifact of %s (%s)", n.RunID, job, leg)
	return nil
}

// targetAt is the index in results of the result of label on arch.
func targetAt(t *testing.T, results []TargetResult, label, arch string) int {
	t.Helper()
	i := slices.IndexFunc(results, func(r TargetResult) bool { return r.Label == label && r.Arch == arch })
	if i < 0 {
		t.Fatalf("no result of %s on %s", label, arch)
	}
	return i
}

func concludeStep(t *testing.T, job *NativeJob, label, conclusion string) {
	t.Helper()
	for i := range job.Steps {
		if job.Steps[i].Label == label {
			if job.Steps[i].Conclusion != "success" {
				t.Fatalf("%s's step %q concluded %q in the capture; the control needs a step that passed", job.name(), label, job.Steps[i].Conclusion)
			}
			job.Steps[i].Conclusion = conclusion
			return
		}
	}
	t.Fatalf("%s has no step %q", job.name(), label)
}

// firstLegLabel is the first label test-x86_64 (1) requested in the capture; empty where it has
// none, which t (where given) fails.
func firstLegLabel(t *testing.T, n NativeEvidence) string {
	labels := n.Selection.Legs["test-x86_64"]["1"].Labels
	if len(labels) == 0 {
		if t != nil {
			t.Fatal("test-x86_64 (1) requested no label in the capture")
		}
		return ""
	}
	return canonicalLabel(labels[0])
}

// The mutated-run controls: each a copy of a green captured run with one owed result broken.
// Each makes the native verdict red for its own reason, and CompareGroup reports the disagreement
// with a runner run that omitted the same check; one breaks the runner side while both verdicts
// are green.
var controls = []struct {
	name   string
	run    string
	native func(t *testing.T, n *NativeEvidence)
	runner func(t *testing.T, r *RunnerEvidence)
	// reason is a native verdict reason the control must give; empty where the verdict stays green.
	reason string
	// id is the check row that must disagree.
	id string
	// label, where set, names the x86_64 target row that must disagree, and absentOn the side that
	// has no result of it.
	label    func(n NativeEvidence) string
	absentOn string
}{
	{
		name: "the canary's result removed from a docker leg",
		run:  greenBrowser,
		native: func(t *testing.T, n *NativeEvidence) {
			job := dockerLeg(t, n, "test-arm64", "1")
			before := len(job.Steps)
			job.Steps = slices.DeleteFunc(job.Steps, func(s NativeStep) bool { return s.Label == "Check the test Docker's contract" })
			if len(job.Steps) != before-1 {
				t.Fatal("test-arm64 (1) has no canary step to remove")
			}
		},
		reason: "test-arm64 (1): check ci-step missing",
		id:     "ci-step",
	},
	{
		name: "graph-checks.sh's step concluded failure",
		run:  greenBrowser,
		native: func(t *testing.T, n *NativeEvidence) {
			concludeStep(t, jobLeg(t, n, "test-arm64", "1"), "Check the graph, its inputs, the image triggers and the Go test name lists", "failure")
		},
		reason: "test-arm64 (1): check graph-checks failed",
		id:     "graph-checks",
	},
	{
		name: "ci-ok's browser-rows step concluded failure",
		run:  greenBrowser,
		native: func(t *testing.T, n *NativeEvidence) {
			concludeStep(t, jobLeg(t, n, "ci-ok", ""), "Account for every browser target's rows", "failure")
		},
		reason: "ci-ok: browser rows failed",
		id:     "browser-rows",
	},
	{
		name: "one requested label without a judgment, and its leg's verdict step failed",
		run:  greenStaging,
		native: func(t *testing.T, n *NativeEvidence) {
			label := firstLegLabel(t, *n)
			leg := legOf(t, n, "test-x86_64", "1")
			if _, ok := leg.Summaries[label]; !ok {
				t.Fatalf("%s has no judgment to remove", label)
			}
			delete(leg.Summaries, label)
			// bazel-cache verdict fails a requested label with no judgment, so GitHub's verdict step
			// concludes failure on such a stream.
			concludeStep(t, jobLeg(t, n, "test-x86_64", "1"), "Judge this leg", "failure")
		},
		reason:   "test-x86_64 (1): check verdict failed",
		id:       "verdict",
		label:    func(n NativeEvidence) string { return firstLegLabel(nil, n) },
		absentOn: "native",
	},
	{
		name: "a host leg's Postgres connection check concluded failure",
		run:  greenStaging,
		native: func(t *testing.T, n *NativeEvidence) {
			concludeStep(t, jobLeg(t, n, "test-x86_64", "1"), "Check the service allows the tests' Dispatch processes", "failure")
		},
		reason: "test-x86_64 (1): check service-settings failed",
		id:     "service-settings",
	},
	{
		// A leg GitHub ran whose job lists no steps shows no result of any check it owed.
		name: "a leg GitHub ran that lists no steps",
		run:  greenStaging,
		native: func(t *testing.T, n *NativeEvidence) {
			job := jobLeg(t, n, "test-x86_64", "1")
			if job.Conclusion != "success" {
				t.Fatalf("test-x86_64 (1) concluded %q in the capture; the control needs a leg that ran", job.Conclusion)
			}
			job.Steps = nil
		},
		reason: "test-x86_64 (1): check verdict missing",
		id:     "verdict",
	},
	{
		name: "one requested test missing from the runner side while both verdicts are green",
		run:  greenStaging,
		runner: func(t *testing.T, r *RunnerEvidence) {
			if r.Verdict != "green" {
				t.Fatalf("the faithful runner run is %s, not green", r.Verdict)
			}
			labels := r.Selection.Requested()["x86_64"]
			i := targetAt(t, r.Targets, labels[0], "x86_64")
			r.Targets = slices.Delete(r.Targets, i, i+1)
		},
		id:       "verdict",
		label:    func(n NativeEvidence) string { return n.Selection.Requested()["x86_64"][0] },
		absentOn: "runner",
	},
	{
		name: "ci-ok failed at its checkout",
		run:  greenStaging,
		native: func(t *testing.T, n *NativeEvidence) {
			job := jobLeg(t, n, "ci-ok", "")
			concludeStep(t, job, "uses actions/checkout", "failure")
			job.Conclusion = "failure"
		},
		reason: `ci-ok concluded "failure"`,
		id:     "judge",
	},
	{
		name: "the build graph's step concluded failure on a run whose ci.yaml has it",
		run:  greenStaging,
		native: func(t *testing.T, n *NativeEvidence) {
			// As LoadNative reads a run whose own ci.yaml has the two graph steps after Set up Bazel:
			// every test-arm64 leg lists them, and leg 1's write step failed.
			const read, write = "Read whether this leg runs a test that reads the build graph", "Write the build graph for this leg's tests that read it"
			legs := 0
			for i := range n.Jobs {
				job := &n.Jobs[i]
				if job.Job != "test-arm64" {
					continue
				}
				if slices.ContainsFunc(job.Steps, func(s NativeStep) bool { return s.Label == write }) {
					t.Fatalf("the capture's ci.yaml already has %q", write)
				}
				at := slices.IndexFunc(job.Steps, func(s NativeStep) bool { return s.Label == "Set up Bazel" })
				if at < 0 {
					t.Fatalf("%s has no step \"Set up Bazel\"", job.name())
				}
				conclusion := "skipped"
				if job.Leg == "1" {
					conclusion = "failure"
				}
				job.Steps = slices.Insert(job.Steps, at+1, NativeStep{Label: read, Conclusion: "success"}, NativeStep{Label: write, Conclusion: conclusion})
				legs++
			}
			if legs == 0 {
				t.Fatal("the capture has no test-arm64 leg")
			}
		},
		reason: "test-arm64 (1): check prepare failed",
		id:     "prepare",
	},
}

func TestMutatedRunsAreRedAndDisagree(t *testing.T) {
	for _, control := range controls {
		t.Run(control.name, func(t *testing.T) {
			runner := runnerFromNative(load(t, control.run))
			native := load(t, control.run)
			if control.native != nil {
				control.native(t, &native)
			}
			if control.runner != nil {
				control.runner(t, &runner)
			}
			v := NativeVerdict(native)
			if control.runner == nil && v.Green {
				t.Fatalf("the mutated run's native verdict is green")
			}
			if control.reason != "" && !slices.Contains(v.Reasons, control.reason) {
				t.Fatalf("the native verdict does not give %q; reasons:\n%s", control.reason, strings.Join(v.Reasons, "\n"))
			}
			if control.runner != nil && (!v.Green || runner.Verdict != "green") {
				t.Fatalf("both aggregate verdicts must be green: native %v (%s), runner %s", v.Green, strings.Join(v.Reasons, "; "), runner.Verdict)
			}
			c := CompareGroup(native, runner)
			if c.Agree {
				t.Fatal("CompareGroup agrees with a runner run that omitted the broken result")
			}
			row := slices.IndexFunc(c.Checks, func(row CheckComparison) bool { return row.ID == control.id })
			if row < 0 || c.Checks[row].Agree {
				t.Fatalf("check %s agrees; disagreements:\n%s", control.id, strings.Join(c.Disagreements(), "\n"))
			}
			if control.label != nil {
				label := control.label(native)
				target := slices.IndexFunc(c.Targets, func(row TargetComparison) bool { return row.Label == label && row.Arch == "x86_64" })
				if target < 0 || c.Targets[target].Agree {
					t.Fatalf("target %s on x86_64 agrees or has no row", label)
				}
				if absent := map[string]*TargetResult{"native": c.Targets[target].Native, "runner": c.Targets[target].Runner}[control.absentOn]; absent != nil {
					t.Fatalf("target %s on x86_64 has a %s result, want none", label, control.absentOn)
				}
			}
			t.Logf("native: %s", strings.Join(v.Reasons, "; "))
			t.Logf("disagreements: %s", strings.Join(c.Disagreements(), "; "))
		})
	}
}
