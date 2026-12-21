package runnerserver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

// greenCapture is the green GitHub group run of the staging of #7055 alone on main (run
// 50503770135; runner/testdata/native/README.md).
const greenCapture = "../runner/testdata/native/50503770135"

// runCapture runs the green captured staging on a runner of each architecture: the fake scripts
// give the capture's selection, at the run's own head, and the fake bazel a passing result for
// each requested test but those of failed. It answers each architecture's runner and result.
func runCapture(t *testing.T, failed ...string) (map[string]*Runner, map[string]runner.Result) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(greenCapture, "ci-targets", "selection.json"))
	if err != nil {
		t.Fatal(err)
	}
	var selection map[string]any
	if err := json.Unmarshal(data, &selection); err != nil {
		t.Fatal(err)
	}
	selection["head_sha"] = "@SHA@"
	if data, err = json.Marshal(selection); err != nil {
		t.Fatal(err)
	}
	f := newRunFixture(t)
	if err := os.WriteFile(filepath.Join(f.rec, "selection.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if len(failed) > 0 {
		if err := os.WriteFile(filepath.Join(f.rec, "fail"), []byte(strings.Join(failed, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	main := f.origin.tip(t, "main")
	staged := f.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	runners, results := map[string]*Runner{}, map[string]runner.Result{}
	for _, arch := range []string{"arm64", "x86_64"} {
		runners[arch] = f.runner(t, arch)
		results[arch] = start(t, runners[arch], testRequest("capture-"+arch, "automation/merge-bot-run", stagingA, 1, staged, main))
	}
	return runners, results
}

// evidenceOf is the runner's evidence of a staging from its runs on both architectures: their
// verdict, the selection their targets.py select wrote, each check's outcome on the two together,
// and every target of both.
func evidenceOf(t *testing.T, runners map[string]*Runner, results map[string]runner.Result) runner.RunnerEvidence {
	t.Helper()
	ev := runner.RunnerEvidence{Verdict: runner.Green, Checks: map[string]runner.Outcome{}}
	// rank is the contract's order of a check's outcomes on two architectures together: a failure
	// over a missing result over a pass over nothing owed.
	rank := []runner.Outcome{runner.NotOwed, runner.Passed, runner.Missing, runner.Failed}
	for arch, result := range results {
		if result.Verdict != runner.Green {
			ev.Verdict = result.Verdict
		}
		for _, check := range result.Checks {
			if prior, ok := ev.Checks[check.ID]; !ok || slices.Index(rank, check.Outcome) > slices.Index(rank, prior) {
				ev.Checks[check.ID] = check.Outcome
			}
		}
		ev.Targets = append(ev.Targets, result.Targets...)
		data, err := os.ReadFile(filepath.Join(runners[arch].archDir("work", result.Run, "ci-targets", "selection.json")))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &ev.Selection); err != nil {
			t.Fatal(err)
		}
	}
	return ev
}

// The runner's result of one fake run of the green captured staging, on both architectures,
// agrees with the GitHub run on each check row and each target row. The rows the runner owes
// nothing for (the table's NotNeeded entries) agree whatever GitHub did, so the test names them;
// every other row of the table, and every target of either side, must agree. The same evidence
// without one owed check's result disagrees on that check's row.
func TestTheRunnersRunOfTheGreenCaptureAgreesWithIt(t *testing.T) {
	native, err := runner.LoadNative(greenCapture)
	if err != nil {
		t.Fatal(err)
	}
	runners, results := runCapture(t)
	ev := evidenceOf(t, runners, results)
	c := runner.CompareGroup(native, ev)
	if !c.Native.Green || c.Runner != runner.Green {
		t.Fatalf("GitHub's run is green %v (%s), the runner's %s", c.Native.Green, strings.Join(c.Native.Reasons, "; "), c.Runner)
	}
	if !c.Agree {
		t.Fatalf("the runner's run of the green capture disagrees with it:\n%s", strings.Join(c.Disagreements(), "\n"))
	}
	var notNeeded []string
	for _, row := range c.Checks {
		if !row.Owed {
			notNeeded = append(notNeeded, row.ID)
		}
	}
	t.Logf("rows the runner owes nothing for, which agree whatever GitHub did: %s", strings.Join(notNeeded, ", "))
	rows := map[string]bool{}
	for _, leg := range native.Legs {
		for label := range leg.Summaries {
			rows[runner.CanonicalLabel(label)+"\x00"+runner.ArchOf(leg.Job)] = true
		}
	}
	if len(c.Targets) != len(rows) {
		t.Errorf("%d target rows, want one for each of the capture's %d targets", len(c.Targets), len(rows))
	}

	delete(ev.Checks, "graph-checks")
	c = runner.CompareGroup(native, ev)
	if c.Agree || !slices.Contains(c.Disagreements(), "check graph-checks: GitHub passed, runner missing") {
		t.Fatalf("the comparison of the run without its graph-checks result agrees %v:\n%s", c.Agree, strings.Join(c.Disagreements(), "\n"))
	}
}

// A test the runner's run of the captured commit fails, which the GitHub run passed, is a
// disagreement on that test's own row: here the fake Bazel fails one test of the capture's x86_64
// legs.
func TestARunnersFailureOfATestGitHubPassedDisagreesOnThatTest(t *testing.T) {
	native, err := runner.LoadNative(greenCapture)
	if err != nil {
		t.Fatal(err)
	}
	const failed = "//packages/daemon/internal/classify:classify_test"
	runners, results := runCapture(t, failed)
	c := runner.CompareGroup(native, evidenceOf(t, runners, results))
	want := "target " + failed + " on x86_64: GitHub PASSED, runner FAILED"
	if c.Agree || !slices.Contains(c.Disagreements(), want) {
		t.Fatalf("the comparison of a run that failed %s agrees %v, want %q among its disagreements:\n%s", failed, c.Agree, want, strings.Join(c.Disagreements(), "\n"))
	}
}
