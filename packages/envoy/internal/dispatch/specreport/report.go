package specreport

import (
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specgraph"
)

type Planned struct {
	Check, Test, Outcome, Observed, Why string
}

const (
	outcomeAbsent   = "absent"
	outcomeTwoTests = "two_tests"
)

const notRun = "the test did not run at this commit"

func Recorded(outcome string) bool {
	return outcome == "pass" || outcome == "fail" || outcome == "could_not_run"
}

func PlanReports(tree specgraph.Tree, job string, ran []specgraph.TestOutcome) []Planned {
	var planned []Planned
	for _, check := range tree.Checks {
		if check.Procedure != specgraph.ProcedureProgram || check.Test == nil || check.Test.Job != job {
			continue
		}
		p := Planned{Check: check.ID, Test: check.Test.Selector}
		if check.Test.Runner != "go" && check.Test.Runner != "models" {
			p.Outcome, p.Why = outcomeAbsent, "the reporter reads reports for go and models only; this check's runner is "+check.Test.Runner
			planned = append(planned, p)
			continue
		}
		matched, err := specgraph.MatchTests(*check.Test, ran)
		switch {
		case err != nil:
			p.Outcome, p.Why = outcomeAbsent, notRun+": "+err.Error()
		case len(matched) == 0:
			p.Outcome, p.Why = outcomeAbsent, notRun
		case len(matched) > 1:
			p.Outcome = outcomeTwoTests
			p.Why = fmt.Sprintf("the report holds %d runs of the test, and a result is the result of one test", len(matched))
		default:
			p.Outcome, p.Observed = matched[0].Outcome, matched[0].Output
			switch p.Outcome {
			case "skip":
				p.Why = "the test skipped at this commit"
			case "could_not_run":
				if check.Test.Runner == "models" {
					p.Why = "the report gives the property no one end: the run did not decide it, or the report gives it two ends"
				} else {
					p.Why = "the report gives the test no one end: go test stopped it at its time limit, its process or the job ended inside it, or the report gives it two ends"
				}
			}
		}
		planned = append(planned, p)
	}
	return planned
}
