package mergebot

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"

// StagingRefPrefix is the ref prefix of the stagings of tester: each push of a staging, its first,
// a restart or a retry, goes under it at the next number.
func StagingRefPrefix(tester string) string {
	if tester == TesterBuild {
		return conflicts.BuildStagingRefs
	}
	return conflicts.GitHubStagingRefs
}
