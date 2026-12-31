package mergewindow

import "time"

// GitHubReadiness is GitHub's observation for one pull request, not an admission decision.
// BaseRef and Base name the immediate GitHub merge target; Rules.Ref names the trunk for a
// native stack. An empty Review is unread; NONE means GitHub explicitly returned null.
// UNKNOWN is not affirmative conflict evidence. Nil rules or check sets were not read whole.
// BasePushed marks a conflict that a push to BaseRef set to UNKNOWN; a read never sets it.
type GitHubReadiness struct {
	Head                string                 `json:"head"`
	BaseRef             string                 `json:"base_ref"`
	Base                string                 `json:"base"`
	Review              string                 `json:"review"`
	Conflict            string                 `json:"conflict"`
	RepositoryID        int64                  `json:"repository_id,omitempty"`
	PullID              int64                  `json:"pull_id,omitempty"`
	MergeabilityPending bool                   `json:"mergeability_pending,omitempty"`
	NonCandidate        bool                   `json:"non_candidate,omitempty"`
	BasePushed          bool                   `json:"base_pushed,omitempty"`
	Rules               *GitHubReadinessRules  `json:"rules"`
	HeadApprovals       int                    `json:"head_approvals,omitempty"`
	AllApprovalsCurrent bool                   `json:"all_approvals_current,omitempty"`
	OpenReviewRequests  *int                   `json:"open_review_requests,omitempty"`
	HeadChecks          *GitHubReadinessChecks `json:"head_checks"`
	MergeCommit         string                 `json:"merge_commit,omitempty"`
	MergeChecks         *GitHubReadinessChecks `json:"merge_checks"`
	ReadAt              time.Time              `json:"read_at"`
}

// GitHubReadinessRules is the effective branch rule read, including the producer's own check.
// The admission path, not the observation, decides which required check is its own.
type GitHubReadinessRules struct {
	Ref      string      `json:"ref"`
	Required []string    `json:"required"`
	Checks   BranchRules `json:"checks"`
	Reviews  ReviewRules `json:"reviews"`
	ReadAt   time.Time   `json:"read_at,omitzero"`
	PolicyAt time.Time   `json:"policy_at,omitzero"`
}

// GitHubReadinessChecks keeps the commit and every observed producer of a required context.
// An empty array is a complete read that found none of the required contexts at that commit.
type GitHubReadinessChecks struct {
	Commit   string                `json:"commit"`
	Contexts []GitHubCheckEvidence `json:"contexts"`
}

// GitHubCheckEvidence is either an App check run (Run nonzero) or a commit status (Run zero).
// The latter cannot prove an App-pinned requirement. State and Conclusion are GitHub's words.
type GitHubCheckEvidence struct {
	Name       string    `json:"name"`
	App        int64     `json:"app,omitempty"`
	Run        int64     `json:"run,omitempty"`
	State      string    `json:"state"`
	Conclusion string    `json:"conclusion,omitempty"`
	At         time.Time `json:"at,omitzero"`
}
