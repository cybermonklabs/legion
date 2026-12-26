package mergewindow

import (
	"slices"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
)

func RequiredHeadChecks(rules []string) []string {
	checks := make([]string, 0, len(rules))
	for _, verdict := range []string{contracts.CIOKJob, contracts.CIJob} {
		if slices.Contains(rules, verdict) {
			checks = append(checks, verdict)
		}
	}
	for _, name := range rules {
		if name == checknames.MergeWindowCheck || name == checknames.MergeOrderCheck || slices.Contains(checks, name) {
			continue
		}
		checks = append(checks, name)
	}
	return checks
}

func IsMergeOutputRun(name string, app int64, pins []int64) bool {
	if name == checknames.MergeBotCheck {
		return app == MergeBotApp || !slices.Contains(pins, app)
	}
	return IsMergeOutputCheck(name)
}

func IsMergeOutputCheck(name string) bool {
	return name == checknames.MergeWindowCheck || name == checknames.MergeOrderCheck || name == checknames.MergeBotCheck
}

const MergeBotApp int64 = 5341240

func otherAppsMergeBot(pins []int64) []int64 {
	return slices.DeleteFunc(slices.Clone(pins), func(app int64) bool { return app == MergeBotApp })
}

func FirstUnsuccessfulCheck(pr PullRequest, required []string, apps map[string][]int64) (string, bool) {
	for _, name := range required {
		pins := apps[name]
		if name == checknames.MergeBotCheck {
			if pins = otherAppsMergeBot(pins); len(pins) == 0 {
				continue
			}
		}
		if len(pins) == 0 && !slices.Contains(pr.SuccessfulChecks, name) {
			return name, true
		}
		for _, app := range pins {
			run, found := checkRunOfApp(pr.CheckRuns, name, app)
			if !found || run.Failed || cievidence.Conclusion(run.Conclusion).Class() != cievidence.ClassPass {
				return name, true
			}
		}
	}
	return "", false
}

func checkRunOfApp(runs []CheckRun, name string, app int64) (CheckRun, bool) {
	for _, run := range runs {
		if run.Name == name && run.App == app {
			return run, true
		}
	}
	return CheckRun{}, false
}
