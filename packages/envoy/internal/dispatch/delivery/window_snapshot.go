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

// windowPrioritiesQuery reads the priority each issue of $1 resolves to (refs.IssuePriorityTerms),
// which the snapshot carries for its readers and no rule of the window reads.
var windowPrioritiesQuery = `
	with recursive subjects as (select unnest($1::text[]) as key), ` + refs.IssuePriorityTerms + `
	select i.key, ` + refs.IssuePriorityResolved + `
	from issues i
	` + refs.IssuePriorityJoin + `
	where i.key = any($1)`

// windowClaimedHeads reads the open heads the gate places for an issue through the one rule the
// bot's issue revision also digests (merge_bot_claimed_heads, migration 20261221075338): $1 the
// repository, $2 the issue, $3 the broader attribution's open heads and $4 the requested pull
// request.
const windowClaimedHeads = `select repo, number, head_sha, head_ref, checked_at, event_at
	from merge_bot_claimed_heads($1, $2, $3::int[], $4) order by number`

// MergeBotClaimedHeads returns the open heads of issue in repo for the gate of pull request
// requested: each head explicitly claimed by issue, and each possible one whose claim is unread,
// since unread is not proof that its check is not due. A body claim does not win where a link
// names a different issue. A fork's head names no branch, and an unlinked fork is a head of its
// own gate alone.
func MergeBotClaimedHeads(ctx context.Context, q store.Queryer, repo, issue string, requested int, broadOpen []int) ([]AttributedHead, error) {
	if broadOpen == nil {
		broadOpen = []int{}
	}
	rows, err := q.Query(ctx, windowClaimedHeads, repo, issue, broadOpen, requested)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var heads []AttributedHead
	for rows.Next() {
		h := AttributedHead{Open: true}
		if err := rows.Scan(&h.Repo, &h.Number, &h.HeadSHA, &h.HeadRef, &h.CheckedAt, &h.EventAt); err != nil {
			return nil, err
		}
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
// statement of the head rows. GitHub's observed readiness is the only eligibility input.
// Each issue whose rank it reads carries the
// priority it resolves to (windowPrioritiesQuery), which ranks nothing. An issue whose rank the
// loader cannot read (its closure bound, a cycle) carries why; an issue Dispatch does not hold is
// left out, and BuildSnapshot names it. It reads in one read-only REPEATABLE READ transaction, so
// the facts, the queue record, the ranks and the priorities it reads are one snapshot of the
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
	read, err := readWindow(ctx, tx, query, repo, mergewindow.ApprovalCheck{}, every, true)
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
	if len(keys) > deliveryrank.MaxCandidates {
		bound := fmt.Sprintf("the pull requests name more than %d issues", deliveryrank.MaxCandidates)
		for _, key := range keys {
			in.Issues[key] = mergewindow.IssueFacts{Unread: bound}
		}
		return mergewindow.BuildSnapshot(in, now), nil
	}
	ranks, err := deliveryrank.LoadEach(ctx, tx, keys, everyProject)
	if err != nil {
		return mergewindow.Snapshot{}, err
	}
	rows, err := tx.Query(ctx, windowPrioritiesQuery, slices.Collect(maps.Keys(ranks.Ranked)))
	if err != nil {
		return mergewindow.Snapshot{}, err
	}
	var key string
	var priority *int
	if _, err := pgx.ForEachRow(rows, []any{&key, &priority}, func() error {
		in.Issues[key] = mergewindow.IssueFacts{Ranked: ranks.Ranked[key], Priority: priority}
		return nil
	}); err != nil {
		return mergewindow.Snapshot{}, err
	}
	for key, unread := range ranks.Unread {
		if unread.Code != deliveryrank.RankInputMissing {
			in.Issues[key] = mergewindow.IssueFacts{Unread: unread.Reason}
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

// WindowSnapshotInput converts the head, observed readiness and queue records. It does
// not reread issue attribution or choose a different stack branch.
func WindowSnapshotInput(read WindowRead, repo string) mergewindow.SnapshotInput {
	in := mergewindow.SnapshotInput{Repo: repo, MergeGroups: read.MergeGroups, Queue: read.Queue, QueueReadAt: read.QueueReadAt, Issues: map[string]mergewindow.IssueFacts{}}
	if r := read.Repository; r != nil {
		in.ReadAt, in.DefaultBranch, in.BaseSHA, in.RequiredChecks, in.Rules = &r.ReadAt, r.DefaultBranch, r.BaseSHA, r.RequiredChecks, r.Rules
		in.GitHubReadinessCompleteAt = r.GitHubReadinessCompleteAt
	}
	in.PullRequests = make([]mergewindow.SnapshotPullRequest, 0, len(read.PullRequests))
	for _, p := range read.PullRequests {
		pr := mergewindow.SnapshotPullRequest{PullRequest: windowPullRequest(p), CheckedAt: p.Head.CheckedAt, LinkReadOwed: p.LinkReadOwed}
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

// windowPullRequest binds the observed readiness to the row's head, queue and stack.
// StoredHeadRef is the original branch. Only the selected stack layer keeps HeadRef.
func windowPullRequest(p WindowPullRequest) mergewindow.PullRequest {
	pr := mergewindow.PullRequest{
		Number: p.Head.Number, Head: p.Head.HeadSHA, StoredHeadRef: p.Head.HeadRef, BaseRef: p.Head.BaseRef,
	}
	if p.SelectedLayer {
		pr.HeadRef = p.Head.HeadRef
	}
	f := p.Facts
	if f == nil {
		pr.Unread = []string{mergewindow.UnreadState}
		return pr
	}
	pr.FactsHead, pr.Queued, pr.QueueHead, pr.ChecksHead, pr.Unread, pr.UnreadCauses = f.HeadSHA, f.Queued, f.QueueHead, f.ChecksHead, f.Unread, f.UnreadCauses
	pr.Unread = slices.DeleteFunc(slices.Clone(pr.Unread), func(u string) bool {
		return u == mergewindow.UnreadApprovalCheck || u == mergewindow.UnreadReviews
	})
	pr.FailedChecks, pr.PassedChecks, pr.RunningChecks, pr.CheckRuns = f.FailedChecks, f.PassedChecks, f.RunningChecks, f.CheckRuns
	pr.Mergeable, pr.SuccessfulChecks, pr.StatusContexts = f.Mergeable, f.SuccessfulChecks, f.StatusContexts
	pr.GitHubReadiness = f.GitHubReadiness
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
