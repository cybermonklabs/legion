package mergewindow

import (
	"slices"

	"github.com/sjawhar/envoy/checknames"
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
		if isMergeOutputCheck(name) || slices.Contains(checks, name) {
			continue
		}
		checks = append(checks, name)
	}
	return checks
}

func isMergeOutputCheck(name string) bool {
	return name == checknames.MergeWindowCheck || name == checknames.LegionMergeOrderCheck || name == checknames.MergeBotCheck
}

// FirstUnsuccessfulCheck is the first of required, in its order, with no strict success at pr's
// head. SuccessfulChecks holds strict successes only, so a running, skipped, neutral or cancelled
// check, and one with no recorded conclusion, is unsuccessful. The window in stage and land mode
// and the bot's readiness judge head checks by this one rule.
func FirstUnsuccessfulCheck(pr PullRequest, required []string) (string, bool) {
	for _, name := range required {
		if !slices.Contains(pr.SuccessfulChecks, name) {
			return name, true
		}
	}
	return "", false
}
