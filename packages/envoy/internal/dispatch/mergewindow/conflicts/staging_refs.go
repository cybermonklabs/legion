package conflicts

import "strconv"

// The merge bot's staging refs. Each tester pushes a staging commit to <prefix><staging>/<n>: the
// staging's lowercase UUIDv7, then its push number from 1. The shadow has a prefix of its own. Only a
// push under GitHubStagingRefs starts a run of ci.yaml, whose push trigger is
// automation/merge-bot/**: the other two prefixes are not under it. No ref is the bare
// <prefix><staging>, which Git cannot hold beside the numbered refs under it.
const (
	GitHubStagingRefs = "automation/merge-bot/"
	BuildStagingRefs  = "automation/merge-bot-build/"
	ShadowStagingRefs = "automation/merge-bot-shadow/"
)

// StagingRef is the ref of the nth push of staging under prefix.
func StagingRef(prefix, staging string, n int) string {
	return prefix + staging + "/" + strconv.Itoa(n)
}

// IsStagingRef reports whether ref is one that StagingRef names.
func IsStagingRef(ref string) bool { return stagingRefRule.MatchString(ref) }
