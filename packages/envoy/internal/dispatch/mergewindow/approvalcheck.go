package mergewindow

import (
	"slices"
	"time"
)

// ApprovalCheck is the deployment's approval check: the check run's name and the GitHub App
// whose run of it counts. Name "" means none is configured, and every repository is in review
// mode. A repository is in check mode while its required checks name Name (CheckMode).
type ApprovalCheck struct {
	Name  string
	AppID int64
}

// ApprovalCheckRun is GitHub's newest run of the approval check by the trusted App at a commit,
// as the reconcile read it from GitHub's check run and the loader holds it.
type ApprovalCheckRun struct {
	Head        string    // the commit GitHub's run is at
	AppID       int64     // the App GitHub's run names
	ID          int64     // GitHub's check run id
	Conclusion  string    // GitHub's conclusion word, "" while the run has not completed
	CompletedAt time.Time // zero while the run has not completed
}

// CheckMode is whether a repository whose rules require required takes its approval from c, the
// deployment's approval check: one is configured and the rules require it. Else it is in review
// mode, and approval is a standing approving review. Each caller reads the mode from its
// arguments, so a repository's cutover takes effect at the next evaluation.
func (c ApprovalCheck) CheckMode(required []string) bool {
	return c.Name != "" && slices.Contains(required, c.Name)
}
