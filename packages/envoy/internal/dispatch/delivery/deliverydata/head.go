package deliverydata

import (
	"cmp"
	"time"
)

// AttributionSource identifies the source that chose a pull request's issue.
type AttributionSource string

const (
	AttributionSourceTitleBody       AttributionSource = "title_body"
	AttributionSourceExternalLink    AttributionSource = "external_link"
	AttributionSourceGitHubIssueLink AttributionSource = "github_issue_link"
	AttributionSourceBranch          AttributionSource = "branch"
	AttributionSourceCommitMessage   AttributionSource = "commit_message"
	AttributionSourceNone            AttributionSource = "none"
)

const (
	AttributionRankExternalLink = iota
	AttributionRankCitedIssue
	AttributionRankBranch
	AttributionRankSingleTitle
	AttributionRankBodyTrailer
	AttributionRankCommitTrailer
	AttributionRankTitleBodyMention
	AttributionRankCommitMention
)

const (
	HeadStateOpenCode int32 = iota + 1
	HeadStateClosedCode
	HeadStateMergedCode
)

// HeadStateCode returns the code used by the effective-head fold, or zero for an unknown state.
func HeadStateCode(state string) int32 {
	switch state {
	case "open":
		return HeadStateOpenCode
	case "closed":
		return HeadStateClosedCode
	case "merged":
		return HeadStateMergedCode
	default:
		return 0
	}
}

// HeadRecord contains the persisted facts of one pull request head without service context.
type HeadRecord struct {
	Repo                string
	Number              int
	HeadSHA             string
	HeadRef             string
	BaseRef             string
	State               string
	IssueKey            *string
	AttributionSource   string
	AttributionReason   string
	AttributionComplete bool
	Title               string
	URL                 string
	EventAt             *time.Time
	CheckedAt           *time.Time
	MergeCommitSHA      string
	MergedAt            *time.Time
	ReadVia             string
	FromEvent           bool
	Before              string
	Reopened            bool
}

// KeptAttribution is a complete read retained by an event with unchanged attribution inputs.
type KeptAttribution struct {
	IssueKey  *string
	Source    string
	Complete  bool
	CheckedAt *time.Time
}

// CommitKeys contains parsed issue keys from one head's commit messages.
type CommitKeys struct {
	Keys        []string
	TrailerKeys []string
}

// AttributedHead is a pull request head used as the basis of an issue's checks.
// Repo names the head commit's repository; a parent's pull request uses the fork it was read through.
// PullRepo names the pull request's own repository when that differs from Repo.
// LinkedRepo names an explicitly linked repository and is empty for direct attribution.
// CheckedAt is the last GitHub read time, EventAt the newest event's update time, and MergedAt the merge time.
// A nil time means that fact is not stored; AttributionRule identifies the rule that last judged it.
type AttributedHead struct {
	Repo            string
	Number          int
	HeadSHA         string
	HeadRef         string
	BaseRef         string
	MergeCommitSHA  string
	InRepo          bool
	Open            bool
	CheckedAt       *time.Time
	EventAt         *time.Time
	LinkedRepo      string
	PullRepo        string
	MergedAt        *time.Time
	AttributionRule int
	MergeRank       int
}

// ApplicabilityBranch returns the branch a check can name in the pull request repository.
func (head AttributedHead) ApplicabilityBranch() string {
	if !head.InRepo {
		return ""
	}
	return head.HeadRef
}

// RowRepo returns the repository under which the pull request row is stored.
func (head AttributedHead) RowRepo() string { return cmp.Or(head.PullRepo, head.Repo) }

// MergeTime contains the facts needed to order a merged pull request.
type MergeTime struct {
	Repo            string
	Number          int
	MergedAt        *time.Time
	AttributionRule int
}

// MergeTime returns the merge facts under the row's own repository key.
func (head AttributedHead) MergeTime() MergeTime {
	return MergeTime{Repo: head.RowRepo(), Number: head.Number, MergedAt: head.MergedAt, AttributionRule: head.AttributionRule}
}

// MergedPullRequest describes a stored pull request's merge.
// HeadSHA is its final head, MergeCommitSHA is empty when unknown, and MergedAt is nil when unknown.
type MergedPullRequest struct {
	Repo            string
	Number          int
	BaseRef         string
	HeadSHA         string
	MergeCommitSHA  string
	MergedAt        *time.Time
	AttributionRule int
}

// MergeTime returns the facts needed to order the merge.
func (pull MergedPullRequest) MergeTime() MergeTime {
	return MergeTime{Repo: pull.Repo, Number: pull.Number, MergedAt: pull.MergedAt, AttributionRule: pull.AttributionRule}
}

// NewestHead identifies the newest pull request head for an issue.
type NewestHead struct {
	Repo    string
	Number  int
	HeadSHA string
}

// PullRequestKey identifies a pull request under its stored repository spelling.
type PullRequestKey struct {
	Repo   string
	Number int
}

// ResolvedCandidate records an attribution candidate's resolved repository.
// An empty Project means no issue row holds Key; an empty Owned falls back to the project's default.
// OwnedHere compares the explicit repository with the pull request's, without applying that fallback.
// TooDeep means the repository walk exceeded its depth bound and must not be used.
type ResolvedCandidate struct {
	Key, Project, Owned string
	OwnedHere, TooDeep  bool
}

// BranchCommit is a persisted branch-membership answer and its observation time.
type BranchCommit struct {
	OnBranch  bool
	CheckedAt time.Time
}
