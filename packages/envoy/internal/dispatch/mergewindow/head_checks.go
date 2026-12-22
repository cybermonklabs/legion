package mergewindow

import (
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
)

// RequiredHeadChecks puts the ruleset's whole-CI gate first. The window and bot's own checks
// are excluded to avoid circular readiness.
func RequiredHeadChecks(rules []string) []string {
	checks := make([]string, 0, len(rules))
	if verdict := contracts.CIVerdictJob(slices.Contains(rules, contracts.CIOKJob), slices.Contains(rules, contracts.CIJob)); verdict != "" {
		checks = append(checks, verdict)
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
