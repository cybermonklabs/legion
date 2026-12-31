package subjectforms

import "github.com/cybermonklabs/legion/packages/envoy/internal/contracts"

const (
	IssueTopicPrefix = contracts.DispatchIssueTopicPrefix
	RoleTopicPrefix  = contracts.RoleTopicPrefix
)

func IssueEventKey(subject string) (key string, legacy, ok bool) {
	return contracts.IssueEventKey(subject)
}

func CanonicalRole(role string) (project, name string, legacy bool) {
	return contracts.CanonicalRole(role)
}

const GithubEventStreamsKind = contracts.GithubEventStreamsKind

func GithubFiltersWithoutNamedOnly(prefix string) []string {
	return contracts.GithubFiltersWithoutNamedOnly(prefix)
}

// NotificationRetention is how long the notification stream keeps a message.
const NotificationRetention = contracts.DeliveryDuplicateWindow
