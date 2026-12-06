package mergewindow

import (
	"fmt"
	"time"
)

// GitHubReadBound limits the age of a completed repository read's start time.
// The reconciler stores that start time as read_at only after the read completes.
// Partial reads do not renew it. A read_at older than this bound makes the repository unread
// as a whole (Snapshot.Unread), and the window gives way (Snapshot.GiveWay, GivesWay).
// Before any complete read, GiveWayUnreadSince uses persistent merge_window_passes.watched_at.
// The first evaluator pass sets it. Pre-existing rows use the migration's time.
// Each head the window would hold gets a success saying it could not judge and why.
// Posting it requires a running evaluator with database and GitHub access. Existing checks stay
// while all Dispatch processes are down. Holds can apply again after a fresh complete read.
// Within the bound, a repository never read completely is Not judged.
// Startup then posts no success to withdraw at its first complete read.
const GitHubReadBound = 15 * time.Minute

// IssueFacts is what the window reads of one Dispatch issue: its project, its own board rank
// and its resolved priority (its own, else its nearest ancestor's; nil for none).
type IssueFacts struct {
	Project, Rank string
	Priority      *int
}

// SnapshotPullRequest is one pull request as Dispatch read it, with the facts of its issue link:
// IssueKey is the issue its head row names ("" for none), CheckedAt when a read of GitHub last
// decided that link (nil when none has), and LinkReadOwed whether an issue link changed since and
// the read that change owes the window has not answered it (delivery's pull_request_link_reads), so
// IssueKey is the answer of a read the links have overtaken.
type SnapshotPullRequest struct {
	PullRequest
	IssueKey     string
	CheckedAt    *time.Time
	LinkReadOwed bool
}

// SnapshotInput is every fact the snapshot's rules read: the start time of the repository's
// last completed read (ReadAt, nil before the first), its default branch and that branch's head,
// the checks its rules require, the heads of its open merge groups, its pull requests, and the
// issues they name.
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
// when its head row names an issue Dispatch holds, or when a read decided it names none, and no
// read an issue link asked for is owed; an issue link no read has decided, a read a link change
// still owes, or an issue Dispatch does not hold, is the unread fact "the Dispatch issue of #<n>",
// never no issue and never the issue of the overtaken read. A repository gives way when its
// ReadAt, the last completed read's start time, is older than GitHubReadBound at now.
// Partial reads do not renew ReadAt. With no complete read, the repository is unread as a whole,
// "GitHub not read yet". GiveWayUnreadSince applies the bound to persistent watched_at instead.
func BuildSnapshot(in SnapshotInput, now time.Time) Snapshot {
	s := Snapshot{
		Repo: in.Repo, DefaultBranch: in.DefaultBranch, BaseSHA: in.BaseSHA,
		RequiredChecks: in.RequiredChecks, MergeGroups: in.MergeGroups, ReadAt: in.ReadAt,
		PullRequests: make([]PullRequest, len(in.PullRequests)),
	}
	switch {
	case in.ReadAt == nil:
		s.Unread = notReadYet
	case now.Sub(*in.ReadAt) > GitHubReadBound:
		s.Unread, s.GiveWay = "GitHub not read since "+in.ReadAt.UTC().Format(time.RFC3339), true
	}
	for i, p := range in.PullRequests {
		pr := p.PullRequest
		pr.Rank = rankOf(p, in.Issues)
		s.PullRequests[i] = pr
	}
	return s
}

// notReadYet is Snapshot.Unread for a repository with no complete read.
const notReadYet = "GitHub not read yet"

// GiveWayUnreadSince applies the give-way bound before a repository's first complete read
// (Unread notReadYet). It gives way only when now is more than GitHubReadBound after watched.
// The watched parameter is persistent merge_window_passes.watched_at, set by the first evaluator pass.
// Pre-existing rows use the migration's time. Partial reads do not reset this time.
// The unread reason names watched. Otherwise, s is unchanged.
func GiveWayUnreadSince(s Snapshot, watched, now time.Time) Snapshot {
	if s.Unread == notReadYet && now.Sub(watched) > GitHubReadBound {
		s.Unread, s.GiveWay = "GitHub not read since "+watched.UTC().Format(time.RFC3339), true
	}
	return s
}

// giveWayAt is the first moment s gives way (GiveWay) unless a complete read comes first: the
// first moment more than GitHubReadBound after the start of its last complete read (ReadAt), or,
// before any complete read (Unread notReadYet), after watched (GiveWayUnreadSince); the zero time
// where s gives way already, or where it is a snapshot BuildSnapshot did not judge, which never
// gives way. No event marks that moment, since nothing is written at it, so the evaluator's pass
// is due then (Evaluator.repository); a complete read before it notifies the evaluator itself,
// and the snapshot that pass reads has a later bound.
func giveWayAt(s Snapshot, watched time.Time) time.Time {
	switch {
	case s.GiveWay:
		return time.Time{}
	case s.ReadAt != nil:
		return s.ReadAt.Add(GitHubReadBound + time.Nanosecond)
	case s.Unread == notReadYet:
		return watched.Add(GitHubReadBound + time.Nanosecond)
	}
	return time.Time{}
}

// rankOf is p's delivery rank from the issues Dispatch holds.
func rankOf(p SnapshotPullRequest, issues map[string]IssueFacts) DeliveryRank {
	unread := DeliveryRank{Unread: fmt.Sprintf("the Dispatch issue of #%d", p.Number)}
	if p.LinkReadOwed {
		return unread
	}
	if p.IssueKey == "" {
		if p.CheckedAt == nil {
			return unread
		}
		return DeliveryRank{Known: true}
	}
	issue, ok := issues[p.IssueKey]
	if !ok {
		return unread
	}
	return DeliveryRank{Known: true, HasIssue: true, IssueKey: p.IssueKey, Project: issue.Project, Priority: issue.Priority, BoardRank: issue.Rank}
}
