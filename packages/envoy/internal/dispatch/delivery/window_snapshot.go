package delivery

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// everyProject is the visibility rule of the window's rank read: Dispatch's own process judges
// the window and reads the issues of every project.
func everyProject(string, bool) bool { return true }

// windowIssueFactsQuery reads the status of every linked issue in $1. Only issues whose ranks
// were read ($2) need their resolved priority, which the window carries for its readers.
var windowIssueFactsQuery = `
	with recursive subjects as (select unnest($2::text[]) as key), ` + refs.IssuePriorityTerms + `
	select i.key, i.status = 'backlog', ` + refs.IssuePriorityResolved + `
	from issues i
	` + refs.IssuePriorityJoin + `
	where i.key = any($1)`

// windowClaimedHeadsQuery is MergeBotClaimedHeads' statement after its WITH list: $1 the issue,
// $2 the repository, $3 the broader attribution's open heads and $4 the requested pull request.
// merge_bot_claimed_heads, the rule the bot's issue revision also digests (migration
// 20261221220000), names the heads and whether each is a branch of the repository (in_repo). Each
// is read from the relation pull_request_heads as headsAttributedQuery reads a head: its rule, its
// proof, its refusal and its stamp, and, for a pull request the issue links in a repository it
// does not resolve to (linked_pulls), that repository and proof by the link. A head whose row the
// request's answers lay as no longer open is left out.
var windowClaimedHeadsQuery = `
	select h.repo, h.number, h.head_sha, case when c.in_repo then h.head_ref else '' end, h.checked_at, h.event_at, c.in_repo,
		coalesce(linked.repo, ''), h.attribution_rule, ` + headProven("h") + ` or linked.repo is not null, ` + headRefused("h") + `,
		h.attribution_incomplete_by, h.attribution_incomplete_cause, h.attribution_incomplete_at
	from merge_bot_claimed_heads($2, $1, $3::int[], $4) c
	join pull_request_heads h on h.repo = c.repo and h.number = c.number
	left join lateral (
		select l.repo from linked_pulls l where lower(l.repo) = lower(h.repo) and l.number = h.number limit 1
	) linked on true
	where h.state = 'open'
	order by c.number`

// windowClaimedHeadsRead is windowClaimedHeadsQuery whole, in the two forms of a read of the
// results path (headsStatement), its linked pull requests read by linkedPullRequestTerms.
var windowClaimedHeadsRead = newHeadsStatement(linkedPullRequestTerms(), windowClaimedHeadsQuery, 4, "")

// MergeBotClaimedHeads returns the open heads of issue in repo for the gate of pull request
// requested (windowClaimedHeadsQuery), over the stored rows with answers, the caller's request's,
// laid on (HeadAnswers).
func MergeBotClaimedHeads(ctx context.Context, q store.Queryer, repo, issue string, requested int, broadOpen []int, answers HeadAnswers) ([]AttributedHead, error) {
	if broadOpen == nil {
		broadOpen = []int{}
	}
	query, args := windowClaimedHeadsRead.query(answers, issue, repo, broadOpen, requested)
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var heads []AttributedHead
	for rows.Next() {
		h := AttributedHead{Open: true}
		var by, cause *string
		var at *time.Time
		if err := rows.Scan(&h.Repo, &h.Number, &h.HeadSHA, &h.HeadRef, &h.CheckedAt, &h.EventAt, &h.InRepo,
			&h.LinkedRepo, &h.AttributionRule, &h.Proven, &h.Refused, &by, &cause, &at); err != nil {
			return nil, err
		}
		h.Incomplete = earlierReadOf(by, cause, at)
		heads = append(heads, h)
	}
	return heads, rows.Err()
}

// windowStore is what LoadWindowSnapshot and ReadWindowTail read from: anything that opens
// transactions, a pool or a connection.
type windowStore interface {
	BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
}

// windowSnapshotTx is LoadWindowSnapshot's and ReadWindowTail's transaction: read-only, REPEATABLE READ.
var windowSnapshotTx = pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}

// LoadWindowSnapshot maps the facts read by ReadWindow into the verdict engine's types
// (WindowSnapshotInput), with the delivery rank of each issue the window ranks a pull request by
// (windowIssueKey), read by deliveryrank's loader (deliveryrank.LoadEach) over every project: each
// issue's own board place and the effective rank it inherits through every unfinished blocked_by
// link that waits on it. It reads each pull request's linking issue (windowLinkedFrom) in the one
// statement of the head rows, and with a's approval check (WithApprovalCheck), so that in a
// repository in check mode it holds each pull request with that mode's approval evidence and that
// evidence (windowCheckEvidence, windowPullRequest). It reads Backlog status independently of
// rank, and resolves the priority of issues whose rank was read (windowIssueFactsQuery).
// An issue whose rank the loader cannot read (its closure bound, a cycle) carries why; an issue
// Dispatch does not hold is left out, and BuildSnapshot names it. It reads in one read-only
// REPEATABLE READ transaction, so the facts, the queue record and the issue facts are one snapshot of the
// database: a queue read writes both in one transaction, and one that commits between two of its
// statements changes neither, rather than leaving facts older than the record, which BuildSnapshot
// would take for a record a later queue fact contradicts. cmd/dispatch's main loads the evaluator's
// snapshots through the process's own Attributor.
func (a *Attributor) LoadWindowSnapshot(ctx context.Context, db windowStore, repo string, now time.Time) (mergewindow.Snapshot, error) {
	return a.loadWindowSnapshot(ctx, db, repo, now, false)
}

// LoadEveryWindowSnapshot is LoadWindowSnapshot for a repository whose merge bot is on, which
// judges every open pull request that is not a draft, approved or not (readWindow's every).
// The bot and its window use explicit claims for both rank and issue readiness.
func (a *Attributor) LoadEveryWindowSnapshot(ctx context.Context, db windowStore, repo string, now time.Time) (mergewindow.Snapshot, error) {
	return a.loadWindowSnapshot(ctx, db, repo, now, true)
}

func (a *Attributor) loadWindowSnapshot(ctx context.Context, db windowStore, repo string, now time.Time, every bool) (mergewindow.Snapshot, error) {
	tx, err := db.BeginTx(ctx, windowSnapshotTx)
	if err != nil {
		return mergewindow.Snapshot{}, err
	}
	defer tx.Rollback(ctx)
	query := a.windowQuery
	if every {
		query = a.windowClaimsQuery
	}
	read, err := readWindow(ctx, tx, query, repo, a.approvalCheck, every)
	if err != nil {
		return mergewindow.Snapshot{}, err
	}
	if !a.mergeableReadSince.IsZero() {
		for _, p := range read.PullRequests {
			if f := p.Facts; f != nil && f.Mergeable == mergewindow.MergeableYes && f.MergeableReadAt.Before(a.mergeableReadSince) {
				f.Mergeable = mergewindow.MergeableUnknown
			}
		}
	}
	in := WindowSnapshotInput(read, repo)
	var keys []string
	for _, p := range in.PullRequests {
		if p.IssueKey != "" {
			keys = append(keys, p.IssueKey)
		}
	}
	if len(keys) == 0 {
		return mergewindow.BuildSnapshot(in, now), nil
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	var ranks deliveryrank.Each
	if len(keys) > deliveryrank.MaxCandidates {
		bound := fmt.Sprintf("the pull requests name more than %d issues", deliveryrank.MaxCandidates)
		for _, key := range keys {
			in.Issues[key] = mergewindow.IssueFacts{Unread: bound}
		}
	} else {
		ranks, err = deliveryrank.LoadEach(ctx, tx, keys, everyProject)
		if err != nil {
			return mergewindow.Snapshot{}, err
		}
	}
	rows, err := tx.Query(ctx, windowIssueFactsQuery, keys, slices.Collect(maps.Keys(ranks.Ranked)))
	if err != nil {
		return mergewindow.Snapshot{}, err
	}
	var key string
	var backlog bool
	var priority *int
	if _, err := pgx.ForEachRow(rows, []any{&key, &backlog, &priority}, func() error {
		facts := in.Issues[key]
		facts.Backlog, facts.Ranked, facts.Priority = backlog, ranks.Ranked[key], priority
		in.Issues[key] = facts
		return nil
	}); err != nil {
		return mergewindow.Snapshot{}, err
	}
	for key, unread := range ranks.Unread {
		if unread.Code != deliveryrank.RankInputMissing {
			facts := in.Issues[key]
			facts.Unread = unread.Reason
			in.Issues[key] = facts
		}
	}
	if every {
		for i := range in.PullRequests {
			p := &in.PullRequests[i]
			if !p.LinkReadOwed && ranks.Unread[p.IssueKey].Code == deliveryrank.RankInputMissing {
				p.ClaimIssueMissing, p.IssueKey = true, ""
			}
		}
	}
	return mergewindow.BuildSnapshot(in, now), nil
}

// WindowSnapshotInput is read, ReadWindow's answer for repo, as the snapshot's rules take it,
// with no issue ranked yet (SnapshotInput.Issues empty). The issue key (windowIssueKey), its
// checked time, whether a link's read of it is owed and the selected in-repository stack layer
// come from that read; this adapter neither rereads a head's issue link nor chooses a different
// stack branch. A queue stay comes from the same row as the pull request's queue facts, and the
// merge queue from the last read of it recorded. The approval check is the read's, and each pull
// request's approval check is read only where the repository is in check mode for it
// (mergewindow.ApprovalCheck.CheckMode): in review mode, and with no approval check, no approval
// check is read, and a pull request holds none and no mark of one unread (windowPullRequest). Each
// pull request holds what its base requires of its reviews, and its code owners where that is a
// code owner's review (windowReviewsOf).
func WindowSnapshotInput(read WindowRead, repo string) mergewindow.SnapshotInput {
	in := mergewindow.SnapshotInput{Repo: repo, MergeGroups: read.MergeGroups, Queue: read.Queue, QueueReadAt: read.QueueReadAt, ApprovalCheck: read.ApprovalCheck, Issues: map[string]mergewindow.IssueFacts{}}
	var check mergewindow.ApprovalCheck
	if r := read.Repository; r != nil {
		in.ReadAt, in.DefaultBranch, in.BaseSHA, in.RequiredChecks, in.Rules = &r.ReadAt, r.DefaultBranch, r.BaseSHA, r.RequiredChecks, r.Rules
		if read.ApprovalCheck.CheckMode(r.RequiredChecks) {
			check = read.ApprovalCheck
		}
	}
	reviews := windowReviewsOf(read)
	for _, p := range read.PullRequests {
		pull := reviews(windowPullRequest(p), p)
		if check.Name != "" {
			pull = withWindowApprovalCheck(pull, p, check)
		}
		pr := mergewindow.SnapshotPullRequest{PullRequest: pull, CheckedAt: p.Head.CheckedAt, LinkReadOwed: p.LinkReadOwed}
		switch {
		case !read.claimsOnly:
			pr.IssueKey = windowIssueKey(p)
		case p.claimIssue == nil || pr.CheckedAt == nil:
			pr.CheckedAt = nil
		default:
			pr.IssueKey = *p.claimIssue
		}
		pr.QueueStay = read.Repository != nil && p.Facts != nil && p.Facts.queueStay
		in.PullRequests = append(in.PullRequests, pr)
	}
	return in
}

// withWindowApprovalCheck is pr, windowPullRequest's answer for p, in a repository in check mode
// for check: with its approval check as that mode reads it (windowApprovalCheck), GitHub's run of
// check at its head, or the check unread (mergewindow.UnreadApprovalCheck).
func withWindowApprovalCheck(pr mergewindow.PullRequest, p WindowPullRequest, check mergewindow.ApprovalCheck) mergewindow.PullRequest {
	run, unread := windowApprovalCheck(p, check)
	if unread {
		pr.Unread = append(slices.Clone(pr.Unread), mergewindow.UnreadApprovalCheck)
		slices.Sort(pr.Unread)
	}
	pr.ApprovalCheck = run
	return pr
}

// windowIssueKey is the issue the window ranks p by: the issue its head row names, else, once a
// read decided the row names none and no link's read is owed, the issue whose external link is its
// own URL (linkedFrom). That issue stands in only where the attribution named none, as for a pull
// request in a repository its issue does not resolve to, which the attribution never gives that
// issue (attributionHeld): it never displaces the issue the attribution named. "" is none: the
// snapshot takes it as no issue once a read decided the row (mergewindow.BuildSnapshot), and as
// not read where no read has or where a link's read is owed, never as the linking issue.
func windowIssueKey(p WindowPullRequest) string {
	switch {
	case p.Head.IssueKey != nil:
		return *p.Head.IssueKey
	case p.Head.CheckedAt == nil || p.LinkReadOwed || p.linkedFrom == nil:
		return ""
	}
	return *p.linkedFrom
}

func dispatchClaimKey(body string) string {
	for line := range strings.SplitSeq(body, "\n") {
		key, ok := strings.CutPrefix(strings.TrimSuffix(line, "\r"), "Dispatch: ")
		// A project key is at most ten bytes and an issue number is a PostgreSQL integer.
		if ok && key != "" && len(key) <= 21 && issueKeyCandidate.FindString(key) == key {
			return key
		}
	}
	return ""
}

// windowPullRequest is one pull request ReadWindow read, as the window judges it: its standing
// approvals, each with the time it was given, each writer whose latest opinion asks for changes,
// its facts at the head they were read at (none, and its state unread, where no facts row is),
// GitHub's mergeable answer and review decision at its head, its check results, and its stack as
// selected by ReadWindow. Only the selected layer keeps a HeadRef. Review mode holds no
// approval-check unread mark; withWindowApprovalCheck adds the check-mode evidence separately.
func windowPullRequest(p WindowPullRequest) mergewindow.PullRequest {
	pr := mergewindow.PullRequest{Number: p.Head.Number, Head: p.Head.HeadSHA, HeadRef: p.Head.HeadRef, BaseRef: p.Head.BaseRef}
	if !p.SelectedLayer {
		pr.HeadRef = ""
	}
	for _, r := range p.Reviews {
		switch r.State {
		case "APPROVED":
			pr.Approvals = append(pr.Approvals, mergewindow.Approval{Reviewer: r.Reviewer, Commit: r.CommitSHA, ReviewID: r.ReviewID, At: r.SubmittedAt})
		case "CHANGES_REQUESTED":
			pr.ChangesRequested = append(pr.ChangesRequested, strings.ToLower(r.Reviewer))
		}
	}
	f := p.Facts
	if f == nil {
		pr.Unread = []string{mergewindow.UnreadState}
		return pr
	}
	pr.FactsHead, pr.Queued, pr.QueueHead, pr.ChecksHead, pr.Unread, pr.UnreadCauses = f.HeadSHA, f.Queued, f.QueueHead, f.ChecksHead, f.Unread, f.UnreadCauses
	if slices.Contains(pr.Unread, mergewindow.UnreadApprovalCheck) {
		pr.Unread = slices.DeleteFunc(slices.Clone(pr.Unread), func(u string) bool { return u == mergewindow.UnreadApprovalCheck })
	}
	pr.FailedChecks, pr.PassedChecks, pr.RunningChecks, pr.CheckRuns = f.FailedChecks, f.PassedChecks, f.RunningChecks, f.CheckRuns
	pr.Mergeable, pr.SuccessfulChecks, pr.ReviewDecision, pr.StatusContexts = f.Mergeable, f.SuccessfulChecks, f.ReviewDecision, f.StatusContexts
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
