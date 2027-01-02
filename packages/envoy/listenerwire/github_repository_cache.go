package listenerwire

// GitHubRepositoryCacheSubject carries repository invalidations from the webhook listener.
const GitHubRepositoryCacheSubject = "notifications.github.repository_cache"

// GitHubRepositoryCacheChange names a pushed branch, or identifies a repository whose
// default-branch metadata should be read again after an edit, rename or transfer.
type GitHubRepositoryCacheChange struct {
	Repository   string `json:"repository"`
	Branch       string `json:"branch,omitempty"`
	RepositoryID string `json:"repository_id,omitempty"`
}

// GitHubInstallationSubjects are the subjects on which the webhook listener publishes GitHub's
// installation and installation_repositories deliveries, over every owner and repository token:
// such a delivery names no repository, so the listener writes its subject's owner and repository
// as "unknown". A daemon reads them to learn that an App was installed on a repository.
func GitHubInstallationSubjects() []string {
	return []string{"notifications.github.*.*.installation", "notifications.github.*.*.installation_repositories"}
}
