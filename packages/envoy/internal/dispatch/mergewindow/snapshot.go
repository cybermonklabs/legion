package mergewindow

import (
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
)

const GitHubReadBound = 15 * time.Minute

type IssueFacts struct {
	Ranked   deliveryrank.Ranked
	Unread   string
	Priority *int
	Backlog  bool
}

type SnapshotPullRequest struct {
	PullRequest
	IssueKey     string
	CheckedAt    *time.Time
	LinkReadOwed bool
}

type SnapshotInput struct {
	Repo                   string
	ReadAt                 *time.Time
	DefaultBranch, BaseSHA string
	RequiredChecks         []string
	Rules                  BranchRules
	Private                bool
	ApprovalCheck          ApprovalCheck
	MergeGroups            []string
	Queue                  []QueueEntry
	QueueReadAt            *time.Time
	PullRequests           []SnapshotPullRequest
	Issues                 map[string]IssueFacts
}

func BuildSnapshot(in SnapshotInput, now time.Time) Snapshot {
	s := Snapshot{
		Repo: in.Repo, DefaultBranch: in.DefaultBranch, BaseSHA: in.BaseSHA,
		RequiredChecks: in.RequiredChecks, Rules: in.Rules, Private: in.Private, ApprovalCheck: in.ApprovalCheck, MergeGroups: in.MergeGroups, Queue: in.Queue, readAt: in.ReadAt,
		PullRequests: make([]PullRequest, len(in.PullRequests)),
	}
	switch {
	case in.ReadAt == nil:
		s.Unread = notReadYet
	case now.Sub(*in.ReadAt) > GitHubReadBound:
		giveWay(&s, *in.ReadAt)
	}
	newer := false
	for i, p := range in.PullRequests {
		pr := p.PullRequest
		pr.Rank = rankOf(p, in.Issues)
		pr.IssueBacklog = !p.LinkReadOwed && in.Issues[p.IssueKey].Backlog
		s.PullRequests[i] = pr
		newer = newer || queuedAndRead(pr) && !slices.ContainsFunc(in.Queue, func(e QueueEntry) bool { return e.Number == pr.Number })
	}
	if in.QueueReadAt == nil || in.ReadAt != nil && in.QueueReadAt.Before(*in.ReadAt) || now.Sub(*in.QueueReadAt) > GitHubReadBound || newer || queueDisorder(in.Queue) != "" {
		s.QueueUnread = "the merge queue of " + in.Repo
	}
	return s
}

const notReadYet = "GitHub not read yet"

func GiveWayUnreadSince(s Snapshot, watched, now time.Time) Snapshot {
	if s.Unread == notReadYet && now.Sub(watched) > GitHubReadBound {
		giveWay(&s, watched)
	}
	return s
}

func giveWay(s *Snapshot, since time.Time) {
	s.Unread, s.GiveWay = "GitHub not read since "+since.UTC().Format(time.RFC3339), true
}

func giveWayAt(s Snapshot, watched time.Time) time.Time {
	switch {
	case s.GiveWay:
		return time.Time{}
	case s.readAt != nil:
		return s.readAt.Add(GitHubReadBound + time.Nanosecond)
	case s.Unread == notReadYet:
		return watched.Add(GitHubReadBound + time.Nanosecond)
	}
	return time.Time{}
}

func rankOf(p SnapshotPullRequest, issues map[string]IssueFacts) DeliveryRank {
	unread := DeliveryRank{Unread: fmt.Sprintf("the Dispatch issue of #%d", p.Number)}
	if p.LinkReadOwed {
		unread.LinkUnread = true
		return unread
	}
	if p.IssueKey == "" {
		if p.CheckedAt == nil {
			unread.LinkUnread = true
			return unread
		}
		return DeliveryRank{Known: true}
	}
	issue, ok := issues[p.IssueKey]
	switch {
	case !ok:
		return unread
	case issue.Unread != "":
		return DeliveryRank{Unread: fmt.Sprintf("the delivery rank of the Dispatch issue of #%d (%s)", p.Number, issue.Unread)}
	}
	return DeliveryRank{Known: true, HasIssue: true, IssueKey: p.IssueKey, Project: issue.Ranked.Own.Project, Ranked: issue.Ranked,
		Priority: issue.Priority, BoardRank: issue.Ranked.Own.Board}
}
