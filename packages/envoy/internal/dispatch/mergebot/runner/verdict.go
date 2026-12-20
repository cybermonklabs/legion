package runner

import (
	"fmt"
	"maps"
	"slices"
	"time"
)

// verdictInput is what a verdict reads: the architectures it judges and the run's evidence on
// them, each Bazel command's exit status by "<arch>/<check>", the run's time against its bound,
// and the reason the runner could not judge the run, where it could not.
type verdictInput struct {
	Arches      []string
	Evidence    RunnerEvidence
	ExitCodes   map[string]int
	Elapsed     time.Duration
	Bound       time.Duration
	Unavailable string
}

// bazelInfraExits are the exit statuses with which Bazel says it could not run the build rather
// than that a test failed: 34, a remote execution or cache fault; 36, a local environment fault;
// 37, an internal fault or a crash.
var bazelInfraExits = []int{34, 36, 37}

// verdictOf is a run's verdict and its reason. Unavailable comes first, since a run the runner
// could not finish judges nothing: a reason of the runner's, the run past its bound, or an exit of
// Bazel's own fault. Then red, naming the first owed check of the table's order that failed
// (`<id>`) or left no result (`missing_check:<id>`), then a test command that did not exit 0
// (`tests`). Green only where every owed check passed and every test command exited 0.
func verdictOf(in verdictInput) (Verdict, string) {
	if in.Unavailable != "" {
		return Unavailable, in.Unavailable
	}
	if in.Elapsed > in.Bound {
		return Unavailable, "run_bound"
	}
	for _, key := range slices.Sorted(maps.Keys(in.ExitCodes)) {
		if exit := in.ExitCodes[key]; slices.Contains(bazelInfraExits, exit) {
			return Unavailable, fmt.Sprintf("bazel_exit_%d", exit)
		}
	}
	evidence := in.Evidence.on(in.Arches)
	for _, check := range owedChecks() {
		if !check.FailsGroup || check.ID == "judge" {
			continue
		}
		switch check.Runner(evidence) {
		case Failed:
			return Red, check.ID
		case Missing:
			return Red, "missing_check:" + check.ID
		}
	}
	for _, arch := range in.Arches {
		if exit, ok := in.ExitCodes[arch+"/tests"]; ok && exit != 0 {
			return Red, "tests"
		}
	}
	return Green, ""
}

// owedChecks is each check ID the runner owes, once, in the table's order, with the entry that
// says what the runner owes for it.
func owedChecks() []Check {
	var out []Check
	for _, check := range RequiredChecks {
		if check.Runner != nil && !slices.ContainsFunc(out, func(c Check) bool { return c.ID == check.ID }) {
			out = append(out, check)
		}
	}
	return out
}

// on is the evidence of the architectures named: the selection's classes of those architectures,
// and their targets.
func (r RunnerEvidence) on(arches []string) RunnerEvidence {
	out := r
	out.Selection = r.Selection.on(arches)
	out.Targets = nil
	for _, t := range r.Targets {
		if slices.Contains(arches, t.Arch) {
			out.Targets = append(out.Targets, t)
		}
	}
	return out
}

// on is the selection of the classes of the architectures named.
func (s Selection) on(arches []string) Selection {
	out := s
	out.Legs = map[string]map[string]SelectedLeg{}
	for job, legs := range s.Legs {
		if slices.Contains(arches, ArchOf(job)) {
			out.Legs[job] = legs
		}
	}
	return out
}
