package delivery

import (
	"context"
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

// LoadWindowSnapshot reads repo's merge window at now: ReadWindow's pull requests and
// repository, when each head row's issue link was last read from GitHub, and each issue those
// rows name. It maps them into mergewindow's types and leaves the rules to
// mergewindow.BuildSnapshot: the issue link not read, and the 15-minute bound on GitHub's facts.
func LoadWindowSnapshot(ctx context.Context, q refs.Queryer, repo string, now time.Time) (mergewindow.Snapshot, error) {
	read, err := ReadWindow(ctx, q, repo)
	if err != nil {
		return mergewindow.Snapshot{}, err
	}
	in := mergewindow.SnapshotInput{Repo: repo, MergeGroups: read.MergeGroups, Issues: map[string]mergewindow.IssueFacts{}}
	if r := read.Repository; r != nil {
		in.ReadAt, in.DefaultBranch, in.BaseSHA, in.RequiredChecks = &r.ReadAt, r.DefaultBranch, r.BaseSHA, r.RequiredChecks
	}
	checked, err := windowCheckedAt(ctx, q, repo)
	if err != nil {
		return mergewindow.Snapshot{}, err
	}
	var keys []string
	for _, p := range read.PullRequests {
		pr := mergewindow.SnapshotPullRequest{PullRequest: windowPullRequest(p), CheckedAt: checked[p.Head.Number]}
		if p.Head.IssueKey != nil {
			pr.IssueKey = *p.Head.IssueKey
			keys = append(keys, pr.IssueKey)
		}
		in.PullRequests = append(in.PullRequests, pr)
	}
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
	return mergewindow.BuildSnapshot(in, now), nil
}

// windowCheckedAt is when a read of GitHub last decided each open head row of repo, by number;
// a row no read has decided has none.
func windowCheckedAt(ctx context.Context, q refs.Queryer, repo string) (map[int]*time.Time, error) {
	rows, err := q.Query(ctx, `
		select number, checked_at from pull_request_heads
		where lower(repo) = lower($1) and state = 'open' and checked_at is not null`, repo)
	if err != nil {
		return nil, err
	}
	checked := map[int]*time.Time{}
	var number int
	var at time.Time
	_, err = pgx.ForEachRow(rows, []any{&number, &at}, func() error {
		read := at
		checked[number] = &read
		return nil
	})
	return checked, err
}

// windowPullRequest is one pull request ReadWindow read, as the window judges it: its standing
// approvals, its facts at the head they were read at (none, and its state unread, where no facts
// row is), and its stack, known where it was read at its head and base. A fork's head branch is
// no branch of the repository, however it is named, so a fork's pull request keeps no HeadRef and
// no chain of base branches steps onto it.
func windowPullRequest(p WindowPullRequest) mergewindow.PullRequest {
	pr := mergewindow.PullRequest{Number: p.Head.Number, Head: p.Head.HeadSHA, HeadRef: p.Head.HeadRef, BaseRef: p.Head.BaseRef}
	if p.cross != nil && *p.cross {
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
	pr.FactsHead, pr.Queued, pr.FailedChecks, pr.ChecksHead, pr.Unread = f.HeadSHA, f.Queued, f.FailedChecks, f.ChecksHead, f.Unread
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
