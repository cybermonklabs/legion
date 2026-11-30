package prepush

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// local is a local result of the steps given.
func local(steps ...run.StepResult) run.CIResult {
	return run.CIResult{Steps: steps}
}

// localCheck is a local check result of job (GitHub's display, "caller / called") named name: its
// Name is the step's display, the job's id then the step's name, as the executor writes it.
func localCheck(job, name string, index int, status, by string) run.StepResult {
	id := job[strings.LastIndex(job, " / ")+len(" / "):]
	return run.StepResult{Job: job, Name: id + "/" + name, Class: string(run.ClassCheck), Index: index, Status: status, SelectedBy: by}
}

func ciJob(name string, attempt int, steps ...CIStep) CIJob {
	return CIJob{Name: name, Attempt: attempt, Conclusion: "success", Steps: steps}
}

func TestCompareParityAgreesAndDisagrees(t *testing.T) {
	lint := func(conclusion string) CIJob {
		return ciJob("lint / lint", 1, CIStep{Number: 1, Name: "Set up job", Conclusion: "success"}, CIStep{Number: 2, Name: "Rule", Conclusion: conclusion})
	}
	for _, tc := range []struct {
		name  string
		local run.CIResult
		pr    []CIJob
		full  []CIJob
		wants []string // each a substring of one finding; none means agreement
	}{
		{"a step both ran and passed", local(localCheck("lint / lint", "Rule", 0, run.StepPassed, "ci")), []CIJob{lint("success")}, nil, nil},
		{"a step both ran and failed", local(localCheck("lint / lint", "Rule", 0, run.StepFailed, "ci")), []CIJob{lint("failure")}, nil, nil},
		{"a step neither ran", local(localCheck("lint / lint", "Rule", 0, run.StepNotApplicable, "")), []CIJob{lint("skipped")}, nil, nil},
		{"CI ran a step the local run left out", local(localCheck("lint / lint", "Rule", 0, run.StepNotApplicable, "")), []CIJob{lint("success")}, nil, []string{"CI ran it and the local run did not"}},
		{"a skipped CI step is no proof", local(localCheck("lint / lint", "Rule", 0, run.StepPassed, "ci")), []CIJob{lint("skipped")}, nil, []string{"the local run ran it and CI did not"}},
		{"the verdicts differ", local(localCheck("lint / lint", "Rule", 0, run.StepPassed, "ci")), []CIJob{lint("failure")}, nil, []string{"passed here and failure on CI"}},
		{"an incomplete local step is unknown", local(localCheck("lint / lint", "Rule", 0, run.StepIncomplete, "ci")), []CIJob{lint("success")}, nil, []string{"UNKNOWN"}},
		{"a lane step the full run ran", local(localCheck("lint / lint", "Rule", 0, run.StepPassed, "lane")), []CIJob{lint("skipped")}, []CIJob{lint("success")}, nil},
		{"a lane step the full run did not run", local(localCheck("lint / lint", "Rule", 0, run.StepPassed, "lane")), []CIJob{lint("skipped")}, []CIJob{lint("skipped")}, []string{"the full run did not run it"}},
		{"a lane step with no full run", local(localCheck("lint / lint", "Rule", 0, run.StepPassed, "lane")), []CIJob{lint("skipped")}, nil, []string{"no full run"}},
		{"a lane step the pull request ran", local(localCheck("lint / lint", "Rule", 0, run.StepPassed, "lane")), []CIJob{lint("success")}, nil, []string{"CI held it back"}},
		{"a step CI named otherwise", local(localCheck("lint / lint", "Other", 0, run.StepPassed, "ci")), []CIJob{lint("success")}, nil, []string{"names step 2"}},
		{"a later attempt wins", local(localCheck("lint / lint", "Rule", 0, run.StepPassed, "ci")), []CIJob{lint("failure"), func() CIJob { j := lint("success"); j.Attempt = 2; return j }()}, nil, nil},
		{"nothing compared", local(), []CIJob{lint("success")}, nil, []string{"UNKNOWN: no step"}},
	} {
		got := CompareParity(tc.local, tc.pr, tc.full)
		if len(tc.wants) == 0 && len(got) != 0 {
			t.Errorf("%s: findings %v, want agreement", tc.name, got)
		}
		for _, w := range tc.wants {
			if !strings.Contains(strings.Join(got, "\n"), w) {
				t.Errorf("%s: findings %v hold no %q", tc.name, got, w)
			}
		}
	}
}
