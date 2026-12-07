package mergewindow

import (
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
)

// GitHubReadBound is how long the facts the window reads from GitHub stand without a complete
// read of the repository (three reconcile passes): past it, every verdict that needs a GitHub
// fact is Not judged, and one lost pass holds no merge.
const GitHubReadBound = 15 * time.Minute

// IssueFacts is what the window reads of one Dispatch issue: its delivery rank as deliveryrank's
// loader reads it (Ranked), or, where the loader could not read that rank, why (Unread, "" where
// it was read), and the priority it resolves to (its own, else its nearest ancestor's; nil for
// none), which no rule of the window reads (DeliveryRank.Priority).
type IssueFacts struct {
	Ranked   deliveryrank.Ranked
	Unread   string
	Priority *int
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

// SnapshotInput is every fact the snapshot's rules read: the repository's last complete read
// (ReadAt, nil before the first), its default branch and that branch's head, the checks its
// rules require, the heads of its open merge groups, its merge queue as the last recorded read of
// it found it, front first, and when that read began (QueueReadAt, nil before the first), its pull
// requests, and the issues they name.
type SnapshotInput struct {
	Repo                   string
	ReadAt                 *time.Time
	DefaultBranch, BaseSHA string
	RequiredChecks         []string
	MergeGroups            []string
	Queue                  []QueueEntry
	QueueReadAt            *time.Time
	PullRequests           []SnapshotPullRequest
	Issues                 map[string]IssueFacts
}

// BuildSnapshot applies the snapshot's rules to in at now. A pull request's rank is known
// when its head row names an issue Dispatch holds and whose rank was read, or when a read decided
// it names none, and no read an issue link asked for is owed; an issue link no read has decided, a
// read a link change still owes, or an issue Dispatch does not hold, is the unread fact "the
// Dispatch issue of #<n>", never no issue and never the issue of the overtaken read, and an issue
// whose rank the loader could not read is the unread fact of that rank, naming why. A repository
// with no complete read within GitHubReadBound of now is unread as a whole. A merge queue is the
// unread fact "the merge queue of <repo>", never an empty queue, where no read of it is recorded,
// where the recorded read is older than the repository's last complete read (a replica of an
// older release completes reads that record no queue), where it is older than GitHubReadBound,
// where it is older than a queue fact written after it: a pull request queued by a read of its
// queue place that the recorded queue does not name, which a replica of an older release leaves
// when it refreshes the queue alone (a read of this release writes both in one transaction, so
// they agree), and where its order and GitHub's positions disagree (queueDisorder), the check the
// tail removal makes too.
func BuildSnapshot(in SnapshotInput, now time.Time) Snapshot {
	s := Snapshot{
		Repo: in.Repo, DefaultBranch: in.DefaultBranch, BaseSHA: in.BaseSHA,
		RequiredChecks: in.RequiredChecks, MergeGroups: in.MergeGroups, Queue: in.Queue,
		PullRequests: make([]PullRequest, len(in.PullRequests)),
	}
	switch {
	case in.ReadAt == nil:
		s.Unread = "GitHub not read yet"
	case now.Sub(*in.ReadAt) > GitHubReadBound:
		s.Unread = "GitHub not read since " + in.ReadAt.UTC().Format(time.RFC3339)
	}
	newer := false
	for i, p := range in.PullRequests {
		pr := p.PullRequest
		pr.Rank = rankOf(p, in.Issues)
		s.PullRequests[i] = pr
		newer = newer || queuedAndRead(pr) && !slices.ContainsFunc(in.Queue, func(e QueueEntry) bool { return e.Number == pr.Number })
	}
	if in.QueueReadAt == nil || in.ReadAt != nil && in.QueueReadAt.Before(*in.ReadAt) || now.Sub(*in.QueueReadAt) > GitHubReadBound || newer || queueDisorder(in.Queue) != "" {
		s.QueueUnread = "the merge queue of " + in.Repo
	}
	return s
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
	switch {
	case !ok:
		return unread
	case issue.Unread != "":
		return DeliveryRank{Unread: fmt.Sprintf("the delivery rank of %s, the Dispatch issue of #%d (%s)", p.IssueKey, p.Number, issue.Unread)}
	}
	return DeliveryRank{Known: true, HasIssue: true, IssueKey: p.IssueKey, Project: issue.Ranked.Own.Project, Ranked: issue.Ranked,
		Priority: issue.Priority, BoardRank: issue.Ranked.Own.Board}
}
