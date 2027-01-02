package mergewindow

import (
	"bytes"
	"encoding/json"
	"time"
)

// GitHubReadiness is GitHub's observation for one pull request, not an admission decision.
// BaseRef and Base name the immediate GitHub merge target; Rules.Ref names the trunk for a
// native stack. An empty Review is unread; NONE means GitHub explicitly returned null.
// UNKNOWN is not affirmative conflict evidence. Nil rules or check sets were not read whole.
// BasePushed marks a conflict that a push to BaseRef set to UNKNOWN; a read never sets it.
// BaseBehindRead marks a Base that is the first parent of GitHub's test merge, a commit in the
// history of the default branch older than the tip that the read saw: such a result counts only
// where a result read before a push counts (PullRequest.ReadinessBeforePush), never for a landing.
// CensusOwedFrom is the earliest invalidation that a read of this observation, or of one before it
// with answers it keeps, answered less than five minutes after: the readiness census lists the
// repository again at least five minutes after it. An invalidation that erases those answers
// clears it, and a read five minutes or more after it drops it.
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
	BaseBehindRead      bool                   `json:"base_behind_read,omitempty"`
	MergeChecks         *GitHubReadinessChecks `json:"merge_checks"`
	ReadAt              time.Time              `json:"read_at"`
	CensusOwedFrom      *time.Time             `json:"census_owed_from,omitempty"`
}

func (o GitHubReadiness) withoutReadTimes() GitHubReadiness {
	o.ReadAt = time.Time{}
	o.CensusOwedFrom = nil
	if o.Rules != nil {
		rules := *o.Rules
		rules.ReadAt = time.Time{}
		o.Rules = &rules
	}
	return o
}

// SameGitHubEvidence is whether a and b are the same GitHub evidence, apart from the times of
// their reads: a difference here moves the window's input fingerprint.
func SameGitHubEvidence(a, b *GitHubReadiness) bool {
	if a == nil || b == nil {
		return a == b
	}
	x, err := json.Marshal(a.withoutReadTimes())
	if err != nil {
		return false
	}
	y, err := json.Marshal(b.withoutReadTimes())
	return err == nil && bytes.Equal(x, y)
}

// GitHubReadinessRules is the effective branch rule read, including the producer's own check.
// The admission path, not the observation, decides which required check is its own. Checks.Version
// names the rules this read found (BranchRules): the window and the merge bot read the rules again
// when they decide, and an observation whose rules are not the ones they read then is not current.
type GitHubReadinessRules struct {
	Ref      string      `json:"ref"`
	Required []string    `json:"required"`
	Checks   BranchRules `json:"checks"`
	Reviews  ReviewRules `json:"reviews"`
	ReadAt   time.Time   `json:"read_at,omitzero"`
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
