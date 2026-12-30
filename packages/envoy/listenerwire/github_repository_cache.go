package listenerwire

// GitHubRepositoryCacheSubject carries repository invalidations from the webhook listener.
const GitHubRepositoryCacheSubject = "notifications.github.repository_cache"

// GitHubRepositoryCacheChange names a pushed branch, or identifies a repository whose
// default-branch metadata should be read again after an edit, rename or transfer.
type GitHubRepositoryCacheChange struct {
	Repository    string `json:"repository"`
	Branch        string `json:"branch,omitempty"`
	RepositoryID  string `json:"repository_id,omitempty"`
	Before        string `json:"before,omitempty"`
	After         string `json:"after,omitempty"`
	DefaultBranch string `json:"default_branch,omitempty"`
}
