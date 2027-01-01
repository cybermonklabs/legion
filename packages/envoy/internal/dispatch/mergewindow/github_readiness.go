package mergewindow

import (
	"bytes"
	"encoding/json"
	"time"
)

// GitHubReadiness is GitHub's observation for one pull request, not an admission decision.
// BaseRef and Base name the immediate GitHub merge target; Rules.Ref names the trunk for a
// native stack. Review is GitHub's review decision, the whole review fact: Dispatch reads no
// review. An empty Review is unread; NONE means GitHub explicitly returned null.
// Nil rules or check sets were not read whole. Required checks count at the head alone: the
// observation keeps no checks of GitHub's test merge. Conflict is GitHub's own conflict result,
// kept for the decision journal and the task workflow; it decides no admission, since the git
// worker answers the conflict with main (GitConflict), so it moves no landing's evidence
// (SameGitHubEvidence). It moves the window's input fingerprint (inputEvidence): the journal
// records it with each decision, and a pass that skips an unchanged input fills new events from
// the decisions it recorded.
type GitHubReadiness struct {
	Head               string                 `json:"head"`
	BaseRef            string                 `json:"base_ref"`
	Base               string                 `json:"base"`
	Review             string                 `json:"review"`
	Conflict           string                 `json:"conflict"`
	RepositoryID       int64                  `json:"repository_id,omitempty"`
	PullID             int64                  `json:"pull_id,omitempty"`
	NonCandidate       bool                   `json:"non_candidate,omitempty"`
	Rules              *GitHubReadinessRules  `json:"rules"`
	OpenReviewRequests *int                   `json:"open_review_requests,omitempty"`
	HeadChecks         *GitHubReadinessChecks `json:"head_checks"`
	ReadAt             time.Time              `json:"read_at"`
}

// inputEvidence is o as the window's input: without the times of its reads.
func (o GitHubReadiness) inputEvidence() GitHubReadiness {
	o.ReadAt = time.Time{}
	if o.Rules != nil {
		rules := *o.Rules
		rules.ReadAt = time.Time{}
		o.Rules = &rules
	}
	return o
}

// evidence is o as admission evidence: its input (inputEvidence) without GitHub's own conflict
// result, which decides nothing.
func (o GitHubReadiness) evidence() GitHubReadiness {
	o = o.inputEvidence()
	o.Conflict = ""
	return o
}

// SameGitHubEvidence is whether a and b are the same GitHub evidence, apart from the times of
// their reads and GitHub's own conflict result: a difference here moves the window's input
// fingerprint.
func SameGitHubEvidence(a, b *GitHubReadiness) bool {
	if a == nil || b == nil {
		return a == b
	}
	x, err := json.Marshal(a.evidence())
	if err != nil {
		return false
	}
	y, err := json.Marshal(b.evidence())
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
