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

// GithubTopicPrefix begins every GitHub subject, before the repository's owner and name.
const GithubTopicPrefix = contracts.GithubTopicPrefix

// SanitizeSubjectSegment makes a value one subject segment, as the listener spells an owner or a
// repository in the subjects it publishes.
func SanitizeSubjectSegment(value string) string {
	return contracts.SanitizeSubjectSegment(value)
}

// GithubRepositoryPrefix begins every GitHub subject of one repository.
func GithubRepositoryPrefix(owner, repo string) string {
	return contracts.GithubRepositoryPrefix(owner, repo)
}

// GithubWorkflowSubject is the subject of one action of a workflow's runs, named by the workflow's file.
func GithubWorkflowSubject(owner, repo, workflowFilename, action string) string {
	return contracts.GithubWorkflowSubject(owner, repo, workflowFilename, action)
}

// NotificationRetention is how long the notification stream keeps a message.
const NotificationRetention = contracts.DeliveryDuplicateWindow
