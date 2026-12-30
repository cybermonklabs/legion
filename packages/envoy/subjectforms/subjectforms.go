package subjectforms

import "github.com/sjawhar/envoy/internal/contracts"

const (
	IssueTopicPrefix = contracts.DispatchIssueTopicPrefix
	RoleTopicPrefix  = contracts.RoleTopicPrefix
)

func IssueEventKey(subject string) (key string, legacy, ok bool) {
	return contracts.IssueEventKey(subject)
}

func PrivateSubject(project, subject string) string {
	return contracts.PrivateSubject(project, subject)
}

func CanonicalRole(role string) (project, name string, legacy bool) {
	return contracts.CanonicalRole(role)
}

const GithubEventStreamsKind = contracts.GithubEventStreamsKind

func GithubFiltersWithoutNamedOnly(prefix string) []string {
	return contracts.GithubFiltersWithoutNamedOnly(prefix)
}
