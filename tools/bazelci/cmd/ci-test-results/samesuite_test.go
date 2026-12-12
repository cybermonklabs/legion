package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// raceDocsLog is lines of the job log of envoy-go-race-docs leg 1 in run 48663001290 (job
// 149577028168): the Uses: line, the header group of its go test step, and the composite step
// that uploads its events. A go-cpu-start step of envoy-go leg 1's log (job 149577027914) stands
// for a run step inside a composite action.
var raceDocsLog = []string{
	"2026-12-10T22:57:38.9988381Z Uses: cybermonklabs/legion/.github/workflows/ci-job-envoy-go-race-docs.yaml@refs/heads/scratch/oidc-split-proof-base-b7563a82 (b7563a8277b6f7c0f422231635dc920d5f053ce0)",
	"2026-12-10T22:57:45.8142974Z ##[group]Run ./.github/actions/go-cpu-start",
	"2026-12-10T22:57:45.8143316Z with:",
	"2026-12-10T22:57:45.8148764Z ##[endgroup]",
	"2026-12-10T22:57:45.8220941Z ##[start-action display=Start the Go CPU record;id=__self.__run]",
	"2026-12-10T22:57:45.8292057Z ##[group]Run set -euo pipefail",
	"2026-12-10T22:57:45.8293244Z \x1b[36;1mset -euo pipefail\x1b[0m",
	"2026-12-10T22:57:45.8297660Z \x1b[36;1m\"$GITHUB_ACTION_PATH/../../scripts/go-cpu-runner.py\" start \"${arguments[@]}\"\x1b[0m",
	"2026-12-10T22:57:45.8340940Z ##[endgroup]",
	"2026-12-10T22:57:46.0000000Z ##[end-action id=__self.__run;outcome=success;conclusion=success;duration_ms=420]",
	"2026-12-10T22:58:19.5524949Z ##[group]Run set -o pipefail",
	"2026-12-10T22:58:19.5525524Z \x1b[36;1mset -o pipefail\x1b[0m",
	"2026-12-10T22:58:19.5526600Z \x1b[36;1mpython3 ../../.github/scripts/go_legs.py packages/envoy envoy-go-race-docs 1 3 -race | xargs -r env GODEBUG=checkfinalizers=1 RACE_MEM_LIMIT_KB=8388608 ../../.github/scripts/race_memory.py go test -json -race -count=1 -timeout 60m\x1b[0m",
	"2026-12-10T22:58:19.5555786Z shell: /usr/bin/bash -e {0}",
	"2026-12-10T22:58:19.5558946Z ##[endgroup]",
	"2026-12-10T23:05:21.1739792Z ##[group]Run ./.github/actions/go-test-events-upload",
	"2026-12-10T23:05:21.1742062Z ##[endgroup]",
	"2026-12-10T23:05:21.1800799Z ##[start-action display=Upload the go test events;id=__self.__actions_upload-artifact]",
	"2026-12-10T23:05:21.1847492Z ##[group]Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a",
	"2026-12-10T23:05:22.3165911Z ##[end-action id=__self.__actions_upload-artifact;outcome=success;conclusion=success;duration_ms=1136]",
}

const raceDocsJob = "envoy-go-race-docs / envoy-go-race-docs (leg 1)"

var raceDocsCommand = []string{"go", "test", "-json", "-race", "-count=1", "-timeout", "60m"}

func writeLog(t *testing.T, lines []string) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "job.log")
	if err := os.WriteFile(name, []byte("\ufeff"+strings.Join(lines, "\r\n")+"\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestProducingStepNamesTheLogSectionThatPrintedTheCommand(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		lines   []string
		command []string
		want    string
	}{
		{"run step", raceDocsLog, raceDocsCommand, ".github/workflows/ci-job-envoy-go-race-docs.yaml:" + raceDocsJob + ":Run set -o pipefail"},
		{"step inside a composite action", raceDocsLog, []string{`"$GITHUB_ACTION_PATH/../../scripts/go-cpu-runner.py"`, "start"}, ".github/workflows/ci-job-envoy-go-race-docs.yaml:" + raceDocsJob + ":Start the Go CPU record"},
		{"no Uses: line", raceDocsLog[1:], raceDocsCommand, "error: job log has no Uses: line naming its workflow"},
		{"command printed by no step", raceDocsLog, []string{"go", "test", "-json", "-count=1"}, "error: 0 steps of the job log print"},
		{"command printed by two steps", append(append([]string(nil), raceDocsLog...), raceDocsLog[10:15]...), raceDocsCommand, "error: 2 steps of the job log print"},
	} {
		got, err := producingStep(writeLog(t, c.lines), raceDocsJob, c.command)
		if err != nil {
			got = "error: " + err.Error()
		}
		if !strings.HasPrefix(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

const raceDocsBase, raceDocsHead = "b7563a8277b6f7c0f422231635dc920d5f053ce0", "562b084399cb3344f8f5047e139893c21ccee60d"

func raceDocsStep(job string) string {
	return ".github/workflows/ci-job-envoy-go-race-docs.yaml:" + job + ":Run set -o pipefail"
}

// nativeReport is a native report of TestA in a job of a suite, with its step identity or the
// problem that leaves it without one.
func nativeReport(side, pkg, suite, job, commit, problem, action string) sameSuiteReport {
	n := &nativeStep{Command: raceDocsCommand, Step: raceDocsStep(job), Problem: problem}
	if problem != "" {
		n.Step = ""
	}
	u := suiteUnit{Report: side, Suite: suite, Job: job, Commit: commit, Native: n}
	return sameSuiteReport{unit: u, side: side, pkg: pkg, key: suite + " native", actions: map[string]map[string]bool{"TestA": {action: true}}}
}

var docsMove = &proofManifest{Moves: []moveInput{{Test: "TestA", From: "internal/dispatch/docs", To: "internal/dispatch/docsview"}}}

// A native pair is DECLARED, never compared on flags: it passes with the head's report of the
// suite passing the test and a step identity on each side, and fails without them.
func TestSameSuiteDeclaresANativePairWithItsSteps(t *testing.T) {
	t.Parallel()
	baseReport := nativeReport("base", "internal/dispatch/docs", "envoy-go-race-docs", raceDocsJob, raceDocsBase, "", "pass")
	for _, c := range []struct {
		name   string
		head   sameSuiteReport
		status string
		line   string
	}{
		{"declared", nativeReport("head", "internal/dispatch/docsview", "envoy-go-race-docs", raceDocsJob, raceDocsHead, "", "pass"), "declared",
			`DECLARED TestA suite=envoy-go-race-docs unit="` + raceDocsJob + `" native_command="go test -json -race -count=1 -timeout 60m" step="` + raceDocsStep(raceDocsJob) + `" base=` + raceDocsBase + ` head=` + raceDocsHead},
		{"no step identity", nativeReport("head", "internal/dispatch/docsview", "envoy-go-race-docs", raceDocsJob, raceDocsHead, "no step identity: no job log of job 1 is bound", "pass"), "no-step", ""},
		{"another suite", nativeReport("head", "internal/dispatch/docsview", "envoy-go", "envoy-go / envoy-go (leg 1)", raceDocsHead, "", "pass"), "missing", ""},
		{"not passing", nativeReport("head", "internal/dispatch/docsview", "envoy-go-race-docs", raceDocsJob, raceDocsHead, "", "fail"), "missing", ""},
	} {
		moves := sameSuite(docsMove, []sameSuiteReport{baseReport, c.head})
		pair := moves[0].Pairs[0]
		if pair.Status != c.status || (c.status == "declared") != (moves[0].Status == "declared") {
			t.Errorf("%s: pair %s, move %s; want pair %s", c.name, pair.Status, moves[0].Status, c.status)
		}
		if c.line != "" {
			if got := declaredLine(moves[0], pair); got != c.line {
				t.Errorf("%s: row\n%s\nwant\n%s", c.name, got, c.line)
			}
		}
	}
}

// A native test that moves to another unit of the same suite passes, and its row names the old
// and the new unit and step.
func TestSameSuiteDeclaresANativeMoveToAnotherUnitOfTheSuite(t *testing.T) {
	t.Parallel()
	leg2 := "envoy-go-race-docs / envoy-go-race-docs (leg 2)"
	moves := sameSuite(docsMove, []sameSuiteReport{
		nativeReport("base", "internal/dispatch/docs", "envoy-go-race-docs", raceDocsJob, raceDocsBase, "", "pass"),
		nativeReport("head", "internal/dispatch/docsview", "envoy-go-race-docs", leg2, raceDocsHead, "", "pass"),
	})
	pair := moves[0].Pairs[0]
	want := `DECLARED TestA suite=envoy-go-race-docs unit="` + raceDocsJob + `" head_unit="` + leg2 + `" native_command="go test -json -race -count=1 -timeout 60m" step="` + raceDocsStep(raceDocsJob) + `" head_step="` + raceDocsStep(leg2) + `" base=` + raceDocsBase + ` head=` + raceDocsHead
	if pair.Status != "declared" || moves[0].Status != "declared" || !pair.UnitChanged {
		t.Errorf("pair %s, move %s, unit changed %t; want declared, declared, true", pair.Status, moves[0].Status, pair.UnitChanged)
	}
	if got := declaredLine(moves[0], pair); got != want {
		t.Errorf("row\n%s\nwant\n%s", got, want)
	}
}
