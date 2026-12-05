package delivery

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// windowIssuesQuery reads each issue of $1 as the window ranks it: its project, its own board
// rank, and the priority it resolves to (refs.IssuePriorityTerms).
var windowIssuesQuery = `
	with recursive subjects as (select unnest($1::text[]) as key), ` + refs.IssuePriorityTerms + `
	select i.key, i.project_key, i.rank, ` + refs.IssuePriorityResolved + `
	from issues i
	` + refs.IssuePriorityJoin + `
	where i.key = any($1)`

// LoadWindowSnapshot maps the facts read by ReadWindow into the verdict engine's types. The
// issue key, its checked time, whether a link's read of it is owed and the selected in-repository
// stack layer come from that read; this adapter neither rereads a head's issue link nor chooses a
// different stack branch. A queue stay comes from the same row as the pull request's queue facts.
//
// It attaches the merge order (LoadMergeOrderInputs) of every issue a head row names, which the
// rank of its pull request reads, and of every issue the relation reaches from them, with the
// completion of each predecessor. A failed read of the order is no failed load: it sets
// OrderUnread to mergewindow.MergeOrderNotRead and leaves both maps nil, and the window judges what
// it can. It leaves Coverage and Peers to the evaluator.
func LoadWindowSnapshot(ctx context.Context, q refs.Queryer, repo string, now time.Time) (mergewindow.Snapshot, error) {
	read, err := ReadWindow(ctx, q, repo)
	if err != nil {
		return mergewindow.Snapshot{}, err
	}
	in := mergewindow.SnapshotInput{Repo: repo, MergeGroups: read.MergeGroups, Issues: map[string]mergewindow.IssueFacts{}}
	if r := read.Repository; r != nil {
		in.ReadAt, in.DefaultBranch, in.BaseSHA, in.RequiredChecks = &r.ReadAt, r.DefaultBranch, r.BaseSHA, r.RequiredChecks
	}
	var keys []string
	for _, p := range read.PullRequests {
		pr := mergewindow.SnapshotPullRequest{PullRequest: windowPullRequest(p), CheckedAt: p.Head.CheckedAt, LinkReadOwed: p.LinkReadOwed}
		pr.QueueStay = read.Repository != nil && p.Facts != nil && p.Facts.queueStay
		if p.Head.IssueKey != nil {
			pr.IssueKey = *p.Head.IssueKey
			keys = append(keys, pr.IssueKey)
		}
		in.PullRequests = append(in.PullRequests, pr)
	}
	if len(keys) == 0 {
		return mergewindow.BuildSnapshot(in, now), nil
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	rows, err := q.Query(ctx, windowIssuesQuery, keys)
	if err != nil {
		return mergewindow.Snapshot{}, err
	}
	var key string
	var issue mergewindow.IssueFacts
	if _, err := pgx.ForEachRow(rows, []any{&key, &issue.Project, &issue.Rank, &issue.Priority}, func() error {
		in.Issues[key] = issue
		return nil
	}); err != nil {
		return mergewindow.Snapshot{}, err
	}
	s := mergewindow.BuildSnapshot(in, now)
	if s.MergeOrders, s.MergeCompletions, err = LoadMergeOrderInputs(ctx, q, keys); err != nil {
		slog.Warn("dispatch: merge window: read the merge order", "repository", repo, "error", err)
		s.OrderUnread = mergewindow.MergeOrderNotRead
	}
	return s, nil
}

// windowPullRequest is one pull request ReadWindow read, as the window judges it: its standing
// approvals, its facts at the head they were read at (none, and its state unread, where no facts
// row is), and its stack, known where it was read at its head and base. Only the layer selected
// by ReadWindow keeps a HeadRef, so forks and alternate candidates cannot define a second chain.
func windowPullRequest(p WindowPullRequest) mergewindow.PullRequest {
	pr := mergewindow.PullRequest{Number: p.Head.Number, Head: p.Head.HeadSHA, HeadRef: p.Head.HeadRef, BaseRef: p.Head.BaseRef}
	if !p.SelectedLayer {
		pr.HeadRef = ""
	}
	for _, r := range p.Reviews {
		if r.State == "APPROVED" {
			pr.Approvals = append(pr.Approvals, mergewindow.Approval{Reviewer: r.Reviewer, Commit: r.CommitSHA})
		}
	}
	f := p.Facts
	if f == nil {
		pr.Unread = []string{mergewindow.UnreadState}
		return pr
	}
	pr.FactsHead, pr.Queued, pr.QueueHead, pr.FailedChecks, pr.ChecksHead, pr.Unread = f.HeadSHA, f.Queued, f.QueueHead, f.FailedChecks, f.ChecksHead, f.Unread
	if f.Draft != nil {
		pr.Draft = *f.Draft
	}
	// A stack read at the head and base is known; one GitHub answered with a number and no trunk
	// is a stack the window cannot place, and so not known.
	pr.StackKnown = f.StackHead == p.Head.HeadSHA && f.StackBase == p.Head.BaseRef && (f.StackNumber == nil) == (f.StackBaseRef == nil)
	if pr.StackKnown && f.StackNumber != nil {
		pr.Stack = &mergewindow.StackPlace{Number: *f.StackNumber, Trunk: *f.StackBaseRef}
	}
	return pr
}
