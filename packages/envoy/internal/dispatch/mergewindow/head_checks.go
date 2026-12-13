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

// RequiredHeadChecks combines the bot's policy with the ruleset for one head.
func RequiredHeadChecks(repo, defaultBranch, base string, rules []string) []string {
	checks := make([]string, 0, len(rules)+3)
	for _, names := range [][]string{rules, RepositoryRequiredChecks(repo)} {
		for _, name := range names {
			if name == CheckRunName || name == BotCheckRunName || name == "private-names" && base != defaultBranch || slices.Contains(checks, name) {
				continue
			}
			checks = append(checks, name)
		}
	}
	return checks
}
