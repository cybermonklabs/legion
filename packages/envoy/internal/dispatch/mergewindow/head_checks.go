package mergewindow

import (
	"slices"
	"strings"
)

var legionHeadChecks = []string{"ci-ok", "pr-title", "private-names"}
var defaultHeadChecks = []string{"ci-ok"}

// RepositoryRequiredChecks is the bot's repository-specific head-check policy.
func RepositoryRequiredChecks(repo string) []string {
	if strings.EqualFold(repo, "cybermonklabs/legion") {
		return legionHeadChecks
	}
	return defaultHeadChecks
}

// RequiredHeadChecks combines the bot's policy with the ruleset for one head, the
// repository's own checks first so ci-ok is the first refusal, as the bot has always named it.
// A stacked head skips private-names only where the repository's own policy requires it; another
// repository's ruleset keeps it.
func RequiredHeadChecks(repo, defaultBranch, base string, rules []string) []string {
	policy := RepositoryRequiredChecks(repo)
	checks := make([]string, 0, len(rules)+3)
	for _, names := range [][]string{policy, rules} {
		for _, name := range names {
			if name == CheckRunName || name == BotCheckRunName || name == "private-names" && base != defaultBranch && slices.Contains(policy, name) || slices.Contains(checks, name) {
				continue
			}
			checks = append(checks, name)
		}
	}
	return checks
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
