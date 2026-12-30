package mergewindow

import "time"

// GitHubReadiness is GitHub's observation for one pull request, not an admission decision.
// BaseRef names the immediate GitHub merge target; Rules.Ref names the trunk for a native stack.
// An empty Review is unread; NONE means GitHub explicitly returned null. Nil rules or check sets
// were not read whole.
//
// Conflict is GitHub's answer for Head and BaseRef. It counts until a newer answer comes, or until
// the head, the base branch or the history of the base branch changes: an ordinary push to the
// base does not end it. Base is the commit of the base branch that the answer was given for, and
// ConflictReadAt is when the read that gave it began. Both can be older than ReadAt. An observation
// without ConflictReadAt comes from an earlier release, and its answer counts only while Base is the
// tip. UNKNOWN is no answer. ConflictSeen is an answer that does not count yet, because it can belong
// to the former head or base branch: it counts once a read a minute after ConflictSeenAt repeats it.
// GitHub's test merge names a commit of the base, but not its branch, so after a change of the base
// branch only a merge made later than that change, or one onto the tip, can be for the new one.
// MergeabilityPending says that GitHub still computes an answer. ConflictPull identifies the pull
// request of a CONFLICTING answer. RepositoryID and PullID repeat it only where GitHub's own base
// commit was the tip.
type GitHubReadiness struct {
	Head                string                 `json:"head"`
	BaseRef             string                 `json:"base_ref"`
	Base                string                 `json:"base"`
	Review              string                 `json:"review"`
	Conflict            string                 `json:"conflict"`
	ConflictReadAt      time.Time              `json:"conflict_read_at,omitzero"`
	ConflictSeen        string                 `json:"conflict_seen,omitempty"`
	ConflictSeenAt      time.Time              `json:"conflict_seen_at,omitzero"`
	ConflictPull        *GitHubPull            `json:"conflict_pull,omitempty"`
	RepositoryID        int64                  `json:"repository_id,omitempty"`
	PullID              int64                  `json:"pull_id,omitempty"`
	MergeabilityPending bool                   `json:"mergeability_pending,omitempty"`
	NonCandidate        bool                   `json:"non_candidate,omitempty"`
	Rules               *GitHubReadinessRules  `json:"rules"`
	HeadApprovals       int                    `json:"head_approvals,omitempty"`
	AllApprovalsCurrent bool                   `json:"all_approvals_current,omitempty"`
	OpenReviewRequests  *int                   `json:"open_review_requests,omitempty"`
	HeadChecks          *GitHubReadinessChecks `json:"head_checks"`
	MergeCommit         string                 `json:"merge_commit,omitempty"`
	MergeChecks         *GitHubReadinessChecks `json:"merge_checks"`
	ReadAt              time.Time              `json:"read_at"`
}

// GitHubPull is GitHub's immutable identity of a pull request.
type GitHubPull struct {
	RepositoryID int64 `json:"repository_id"`
	PullID       int64 `json:"pull_id"`
}

// EndConflict forgets the answer about the conflict and every mark that belongs to it.
func (o *GitHubReadiness) EndConflict() {
	o.Conflict, o.ConflictReadAt = "UNKNOWN", time.Time{}
	o.ConflictSeen, o.ConflictSeenAt = "", time.Time{}
	o.ConflictPull, o.RepositoryID, o.PullID = nil, 0, 0
	o.MergeabilityPending, o.MergeChecks = false, nil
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
