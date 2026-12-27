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

// AttributedHead is one pull request Dispatch holds for an issue, as the results read names it
// among the heads a `before_merge` check compares its results with: the repository of its head's
// commit, the pull request's number, whether it is open, the commit its head is, and the two times
// Dispatch may have learned that head by. Repo is the repository of the head's commit, the one to
// read the head's check runs from and the one a result's commit is placed in: the row's own, as
// NewestHead.Repo is, which for a pull request an issue links may be another than the issue's, and
// for a parent's pull request the fork it was learned through (read_via), whose commit its head
// is. PullRepo is the row's own repository where it is not Repo, a parent's pull request's, and ""
// otherwise: the repository the pull request is in, which a reader names beside the number, and
// the key a read of the row takes (MergeTime). CheckedAt is when Dispatch last read the pull
// request from GitHub and EventAt is the pull request's own update time as its newest webhook
// event carried it; each is nil where no writer has carried it. The reader shows the later of the
// two and names which it is (model.BasisLearnedReadAt, model.BasisLearnedUpdatedAt). LinkedRepo is
// the repository of a pull request the issue links in a repository it does not resolve to
// (linkedPullRequestTerms), as those terms read it, and "" for a pull request attributed to it:
// the reader names that repository beside the number, which alone would read as a pull request
// of the issue's own repository.
//
// MergedAt is when a merged pull request merged, as GitHub gave it (pull_request_heads.merged_at),
// and nil where Dispatch holds no time of its merge; AttributionRule is the rule that last judged
// the row (AttributionRuleVersion). The results read orders an issue's merged pull requests by the
// two (MergeTime): the newest is the one that merged last. CIReadWholeSHA is the commit the row's
// whole-read request names (pull_request_heads.ci_read_whole_sha, CIWholeRead), "" where it names
// none: a request names the head only where it equals HeadSHA.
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
	CIReadWholeSHA  string
}

// CIWholeRead is one whole-read request: pull request Number of Repo, named in any case, at the
// commit SHA.
type CIWholeRead struct {
	Repo   string
	Number int
	SHA    string
}

// ApplicabilityBranch is the branch a check can name in the pull request's repository.
func (head AttributedHead) ApplicabilityBranch() string {
	if !head.InRepo {
		return ""
	}
	return head.HeadRef
}

// RowRepo is the repository head's row is keyed under: PullRepo where it is set, a parent's pull
// request's, and else Repo.
func (head AttributedHead) RowRepo() string { return cmp.Or(head.PullRepo, head.Repo) }

// MergeTime is one merged pull request row as a read that orders merged pull requests by when
// each merged takes it: the row's repository and number, when it merged (nil where the row holds
// no time of its merge), and the rule that last judged the row (AttributionRuleVersion), which
// says whether a read of GitHub may still give it a time. An AttributedHead gives one (MergeTime).
type MergeTime struct {
	Repo            string
	Number          int
	MergedAt        *time.Time
	AttributionRule int
}

// MergeTime is head's row as a read orders merged pull requests by when each merged, keyed by the
// row's own repository (RowRepo), since a refresh of the merge time reads the row by its key.
func (head AttributedHead) MergeTime() MergeTime {
	return MergeTime{Repo: head.RowRepo(), Number: head.Number, MergedAt: head.MergedAt, AttributionRule: head.AttributionRule}
}

// MergedPullRequest is one merged pull request as pull_request_heads stores it: what a reader
// needs to name the merge it made and to order it among others. HeadSHA is its final head, the
// commit the merge commit merged. MergeCommitSHA is "" where no write has carried it yet, and
// MergedAt nil where no write has carried the time, which a reader that orders two or more such
// rows refreshes first (api's fillMergeTimes). AttributionRule is the rule that last judged the
// row: the reconcile offers a row an older rule judged once more, and also, whatever its rule, one
// that a write left unread (UpsertPullRequestHead, ListStalePullRequestHeads).
type MergedPullRequest struct {
	Repo            string
	Number          int
	BaseRef         string
	HeadSHA         string
	MergeCommitSHA  string
	MergedAt        *time.Time
	AttributionRule int
}

// MergeTime is pull's row as a read orders merged pull requests by when each merged
// (api's fillMergeTimes), as AttributedHead.MergeTime is a head's.
func (pull MergedPullRequest) MergeTime() MergeTime {
	return MergeTime{Repo: pull.Repo, Number: pull.Number, MergedAt: pull.MergedAt, AttributionRule: pull.AttributionRule}
}

// NewestHead is the one pull request head the results read derives a check CI proves at: the
// repository of its head commit (the row's own, or for a parent's pull request the fork it was
// learned through, read_via), the pull request's number and its head commit.
type NewestHead struct {
	Repo    string
	Number  int
	HeadSHA string
}

// PullRequestKey names one stored pull request: its repository and its number.
type PullRequestKey struct {
	Repo   string
	Number int
}

// ResolvedCandidate is one issue a stored pull request's sources name, as ResolvedCandidates
// answers it: the issue's key and its project ("" where no issue row holds the key); the
// repository the issue's own chain names (repo.owned of refs.IssueRepoTerms: itself or the
// nearest ancestor of its project that names one), as it is stored, "" where none does,
// so the issue resolves to its project's default repository; whether that repository is the pull
// request's, as deliverystore's attributionHeldHere compares them; and whether the chain's walk ran out of depth,
// which every reader of a resolved repository refuses.
type ResolvedCandidate struct {
	Key, Project, Owned string
	OwnedHere, TooDeep  bool
}

// BranchCommit is a persisted branch-membership answer and its observation time.
type BranchCommit struct {
	OnBranch  bool
	CheckedAt time.Time
}
