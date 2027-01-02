package delivery

import (
	"github.com/sjawhar/envoy/consumernames"
)

// Generation 6 adds the intake's filter for a change of a repository's default branch
// (contracts.GitHubRepositoryDefaultBranchKind) to generation 5's list. It is pinned here, in the
// table of intake_consumer_test.go, so that file stays as it is; its tests then pin generation 6.
func init() {
	row := consumerGenerations[5][consumernames.DispatchDeliveryDurable]
	row.filterSubjects += ",notifications.github.*.*.repository_default_branch"
	consumerGenerations[6] = map[string]consumerGenerationRow{consumernames.DispatchDeliveryDurable: row}
}
