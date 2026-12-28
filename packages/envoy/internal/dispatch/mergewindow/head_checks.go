package mergewindow

import (
	"slices"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
)

// HeadCheckPriority names the aggregate verdict and the pull request's own CI gate.
type HeadCheckPriority struct {
	VerdictJob string
	OwnCIJob   string
}

// RequiredHeadChecks puts the configured gates first when the rules require them.
// It excludes the window's outputs to avoid circular readiness. Merge-bot stays so that
// FirstUnsuccessfulCheck can require it from Apps the rules pin other than the bot's own.
func RequiredHeadChecks(rules []string, priority HeadCheckPriority) []string {
	checks := make([]string, 0, len(rules))
	for _, name := range []string{priority.VerdictJob, priority.OwnCIJob} {
		if name != "" && !isWindowOutputCheck(name) && !slices.Contains(checks, name) && slices.Contains(rules, name) {
			checks = append(checks, name)
		}
	}
	for _, name := range rules {
		if isWindowOutputCheck(name) || slices.Contains(checks, name) {
			continue
		}
		checks = append(checks, name)
	}
	return checks
}

// IsMergeOutputRun is whether a run of name by app is an outcome of the merge window or the merge
// bot, under pins, the Apps the rules take name from alone: the window's check by either name, and
// merge-bot from any App but one other than the bot's own (MergeBotApp) that pins name, as
// otherAppsMergeBot keeps them. A run of merge-bot from such an App is an input of readiness.
func IsMergeOutputRun(name string, app int64, pins []int64) bool {
	if name == checknames.MergeBotCheck {
		return app == MergeBotApp || !slices.Contains(pins, app)
	}
	return IsMergeOutputCheck(name)
}

// IsMergeOutputCheck identifies checks written as outcomes of the merge window or merge bot.
// Treating these outputs as inputs to the readiness decision would make that decision circular.
func IsMergeOutputCheck(name string) bool {
	return isWindowOutputCheck(name) || name == checknames.MergeBotCheck
}

func isWindowOutputCheck(name string) bool {
	return name == checknames.MergeWindowCheck || name == checknames.MergeOrderCheck
}

// MergeBotApp is the GitHub App Dispatch posts merge-bot from, legion-implementer: the cutover's
// ruleset takes merge-bot from this App alone (its integration_id).
const MergeBotApp int64 = 5341240

func otherAppsMergeBot(pins []int64) []int64 {
	return slices.DeleteFunc(slices.Clone(pins), func(app int64) bool { return app == MergeBotApp })
}

// FirstUnsuccessfulCheck is the first of required, in its order, with no strict success at pr's
// head. Each App named in BranchRules.CheckApps must have a run of the check that concluded
// success and that the view does not group failed. An unpinned check succeeds
// by SuccessfulChecks, which holds strict successes only, so a running, skipped, neutral or
// cancelled check, and one with no recorded conclusion, is unsuccessful. Merge-bot counts only by
// the runs of the Apps other than the bot's own that the rules take it from (otherAppsMergeBot).
// The window in stage and land mode and the bot's readiness judge head checks by this one rule.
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
