package mergewindow

import (
	"fmt"
	"time"
)

// GitHubReadBound is how long the facts the window reads from GitHub stand without a complete
// read of the repository (three reconcile passes): past it, every verdict that needs a GitHub
// fact is Not judged, and one lost pass holds no merge.
const GitHubReadBound = 15 * time.Minute

// IssueFacts is what the window reads of one Dispatch issue: its project, its own board rank
// and its resolved priority (its own, else its nearest ancestor's; nil for none).
type IssueFacts struct {
	Project, Rank string
	Priority      *int
}

// SnapshotPullRequest is one pull request as Dispatch read it, with the facts of its issue link:
// IssueKey is the issue its head row names ("" for none), and CheckedAt when a read of GitHub
// last decided that link (nil when none has).
type SnapshotPullRequest struct {
	PullRequest
	IssueKey  string
	CheckedAt *time.Time
}

// SnapshotInput is every fact the snapshot's rules read: the repository's last complete read
// (ReadAt, nil before the first), its default branch and that branch's head, the checks its
// rules require, the heads of its open merge groups, its pull requests, and the issues they name.
type SnapshotInput struct {
	Repo                   string
	ReadAt                 *time.Time
	DefaultBranch, BaseSHA string
	RequiredChecks         []string
	MergeGroups            []string
	PullRequests           []SnapshotPullRequest
	Issues                 map[string]IssueFacts
}

// BuildSnapshot applies the snapshot's two rules to in at now. A pull request's rank is known
// when its head row names an issue Dispatch holds, or when a read decided it names none; an
// issue link no read has decided, or an issue Dispatch does not hold, is the unread fact "the
// Dispatch issue of #<n>", never no issue (R8). A repository with no complete read within
// GitHubReadBound of now is unread as a whole.
func BuildSnapshot(in SnapshotInput, now time.Time) Snapshot {
	s := Snapshot{
		Repo: in.Repo, DefaultBranch: in.DefaultBranch, BaseSHA: in.BaseSHA,
		RequiredChecks: in.RequiredChecks, MergeGroups: in.MergeGroups,
		PullRequests: make([]PullRequest, len(in.PullRequests)),
	}
	switch {
	case in.ReadAt == nil:
		s.Unread = "GitHub not read yet"
	case now.Sub(*in.ReadAt) > GitHubReadBound:
		s.Unread = "GitHub not read since " + in.ReadAt.UTC().Format(time.RFC3339)
	}
	for i, p := range in.PullRequests {
		pr := p.PullRequest
		pr.Rank = rankOf(p, in.Issues)
		s.PullRequests[i] = pr
	}
	return s
}

// rankOf is p's delivery rank from the issues Dispatch holds.
func rankOf(p SnapshotPullRequest, issues map[string]IssueFacts) DeliveryRank {
	if p.IssueKey == "" {
		if p.CheckedAt == nil {
			return DeliveryRank{Unread: fmt.Sprintf("the Dispatch issue of #%d", p.Number)}
		}
		return DeliveryRank{Known: true}
	}
	issue, ok := issues[p.IssueKey]
	if !ok {
		return DeliveryRank{Unread: fmt.Sprintf("the Dispatch issue of #%d", p.Number)}
	}
	return DeliveryRank{Known: true, HasIssue: true, IssueKey: p.IssueKey, Project: issue.Project, Priority: issue.Priority, BoardRank: issue.Rank}
}
