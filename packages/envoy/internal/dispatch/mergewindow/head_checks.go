package mergewindow

import (
	"slices"

	"github.com/sjawhar/envoy/cievidence"
)

// RequiredHeadChecks is what the merge bot and its window require at a pull request's head: the
// ruleset's checks, ci-ok first so it is the first refusal, as the bot has always named it, and
// without the window's check, by either name, and the bot's, which would make readiness circular.
func RequiredHeadChecks(rules []string) []string {
	checks := make([]string, 0, len(rules))
	if slices.Contains(rules, "ci-ok") {
		checks = append(checks, "ci-ok")
	}
	for _, name := range rules {
		if name == CheckRunName || name == OrderCheckRunName || name == BotCheckRunName || slices.Contains(checks, name) {
			continue
		}
		checks = append(checks, name)
	}
	return checks
}

// FirstUnsuccessfulCheck is the first of required, in its order, with no strict success at pr's
// head. A check that apps, the Apps the rules take each required check from alone
// (BranchRules.CheckApps), pins to an App succeeds only by a run of one of those Apps that
// concluded success and that the view does not group failed (pinnedRun). Any other check succeeds
// by SuccessfulChecks, which holds strict successes only, so a running, skipped, neutral or
// cancelled check, and one with no recorded conclusion, is unsuccessful. The window in stage and
// land mode and the bot's readiness judge head checks by this one rule.
func FirstUnsuccessfulCheck(pr PullRequest, required []string, apps map[string][]int64) (string, bool) {
	for _, name := range required {
		run, found, pinned := pinnedRun(pr, name, apps)
		switch {
		case pinned && !(found && !run.Failed && cievidence.Conclusion(run.Conclusion).Class() == cievidence.ClassPass):
			return name, true
		case !pinned && !slices.Contains(pr.SuccessfulChecks, name):
			return name, true
		}
	}
	return "", false
}

// pinnedRun is, where apps (BranchRules.CheckApps) pins the check name to one App or more
// (pinned), the run of name at pr's ChecksHead that one of those Apps posted (found). GitHub's
// rules take a pinned check from those Apps alone, so a commit status of that name, and a run of
// it by another App, never pass it. A check that no rule pins (pinned false) counts from every
// producer of its name, as GitHub counts it, by the lists that merge them.
func pinnedRun(pr PullRequest, name string, apps map[string][]int64) (run CheckRun, found, pinned bool) {
	if name == "ci-ok" {
		return CheckRun{}, false, false
	}
	pins := apps[name]
	if len(pins) == 0 {
		return CheckRun{}, false, false
	}
	for _, run := range pr.CheckRuns {
		if run.Name == name && slices.Contains(pins, run.App) {
			return run, true, true
		}
	}
	return CheckRun{}, false, true
}
