package delivery

import (
	"context"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func everyProject(string, bool) bool { return true }

var windowIssueFactsQuery = `
	with recursive subjects as (select unnest($2::text[]) as key), ` + refs.IssuePriorityTerms + `
	select i.key, i.status = 'backlog', ` + refs.IssuePriorityResolved + `
	from issues i
	` + refs.IssuePriorityJoin + `
	where i.key = any($1)`

const windowClaimedHeads = `select c.repo, c.number, c.head_sha, h.head_ref, c.checked_at, c.event_at, c.in_repo
	from merge_bot_claimed_heads($1, $2, $3::int[], $4) c
	join pull_request_heads h on h.repo = c.repo and h.number = c.number
	order by c.number`

// MergeBotClaimedHeads returns the open heads of issue in repo for the gate of pull request
// requested: each head explicitly claimed by issue, and each possible one whose claim is unread,
// since unread is not proof that its check is not due. A body claim does not win where a link
// names a different issue. An unlinked fork is a head of its own gate alone. Acceptance reads
// the stored branch; a fork's branch stays hidden from check placement by ApplicabilityBranch.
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
		if err := rows.Scan(&h.Repo, &h.Number, &h.HeadSHA, &h.HeadRef, &h.CheckedAt, &h.EventAt, &h.InRepo); err != nil {
			return nil, err
		}
		heads = append(heads, h)
	}
	return heads, rows.Err()
}

// LoadWindowSnapshot maps the facts read by readWindow into the verdict engine's types
// (WindowSnapshotInput), with the delivery rank of each issue the window ranks a pull request by
// (windowIssueKey), read by deliveryrank's loader (deliveryrank.LoadEach) over every project: each
// issue's own board place and the effective rank it inherits through every unfinished blocked_by
// link that waits on it. It reads each pull request's linking issue (windowLinkedFrom) in the one
// statement of the head rows. GitHub's observed readiness, with the required checks of the CI
// record (ReadRequiredChecks), is the only eligibility input.
// Each issue whose rank it reads carries the
// priority it resolves to (windowPrioritiesQuery), which ranks nothing. An issue whose rank the
// loader cannot read (its closure bound, a cycle) carries why; an issue Dispatch does not hold is
// left out, and BuildSnapshot names it. It reads in one read-only REPEATABLE READ transaction, so
// the facts, the queue record, the ranks and the priorities it reads are one snapshot of the
// database: a queue read writes both in one transaction, and one that commits between two of its
// statements changes neither, rather than leaving facts older than the record, which BuildSnapshot
// would take for a record a later queue fact contradicts. cmd/dispatch's main loads the evaluator's
// snapshots through the process's own Attributor.
func (a *Attributor) LoadWindowSnapshot(ctx context.Context, db store.Snapshots, repo string, now time.Time) (mergewindow.Snapshot, error) {
	return a.loadWindowSnapshot(ctx, db, repo, now, false)
}

// LoadEveryWindowSnapshot is LoadWindowSnapshot for a repository whose merge bot is on, which
// judges every open pull request, draft or not, approved or not (readWindow's every).
// The bot and its window use explicit claims for both rank and issue readiness
// (WindowSnapshotInput).
func (a *Attributor) LoadEveryWindowSnapshot(ctx context.Context, db store.Snapshots, repo string, now time.Time) (mergewindow.Snapshot, error) {
	return a.loadWindowSnapshot(ctx, db, repo, now, true)
}

func (a *Attributor) loadWindowSnapshot(ctx context.Context, db store.Snapshots, repo string, now time.Time, every bool) (mergewindow.Snapshot, error) {
	tx, err := db.Snapshot(ctx)
	if err != nil {
		return mergewindow.Snapshot{}, err
	}
	defer tx.Rollback(ctx)
	query := a.windowQuery
	if every {
		query = a.windowClaimsQuery
	}
	read, err := readWindow(ctx, tx, query, repo, every)
	if err != nil {
		return mergewindow.Snapshot{}, err
	}
	observations := make([]*mergewindow.GitHubReadiness, 0, len(read.PullRequests))
	for _, p := range read.PullRequests {
		if p.Facts != nil {
			observations = append(observations, p.Facts.GitHubReadiness)
		}
	}
	if err := ReadRequiredChecks(ctx, tx, repo, observations); err != nil {
		return mergewindow.Snapshot{}, err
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
	return mergewindow.BuildSnapshot(in, now), nil
}

// WindowSnapshotInput converts the head, observed readiness and queue records. It does
// not reread issue attribution or choose a different stack branch.
func WindowSnapshotInput(read WindowRead, repo string) mergewindow.SnapshotInput {
	in := mergewindow.SnapshotInput{Repo: repo, MergeGroups: read.MergeGroups, Queue: read.Queue, QueueReadAt: read.QueueReadAt,
		Issues: map[string]mergewindow.IssueFacts{}}
	if r := read.Repository; r != nil {
		in.ReadAt, in.DefaultBranch, in.BaseSHA, in.RequiredChecks, in.Rules = &r.ReadAt, r.DefaultBranch, r.BaseSHA, r.RequiredChecks, r.Rules
		in.Private = r.Private
		in.GitHubReadinessCompleteAt = r.GitHubReadinessCompleteAt
	}
	in.PullRequests = make([]mergewindow.SnapshotPullRequest, 0, len(read.PullRequests))
	for _, p := range read.PullRequests {
		pr := mergewindow.SnapshotPullRequest{PullRequest: windowPullRequest(p), CheckedAt: p.Head.CheckedAt, LinkReadOwed: p.LinkReadOwed, ReadOwedAt: p.readOwedAt}
		switch {
		case !read.claimsOnly:
			pr.IssueKey = windowIssueKey(p)
		case p.claimIssue == nil || pr.CheckedAt == nil:
			pr.CheckedAt = nil
		default:
			pr.IssueKey = *p.claimIssue
			pr.ClaimIssueMissing = pr.IssueKey == "" && p.claimDeclared && !p.LinkReadOwed
		}
		pr.QueueStay = read.Repository != nil && p.Facts != nil && p.Facts.queueStay
		in.PullRequests = append(in.PullRequests, pr)
	}
	return in
}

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
	return dispatchClaimKeyOf(strings.SplitSeq(body, "\n"))
}

func dispatchClaimKeyOf(lines iter.Seq[string]) string {
	for line := range lines {
		key, ok := strings.CutPrefix(strings.TrimSuffix(line, "\r"), "Dispatch: ")
		if ok && len(key) <= 21 && attributiontext.IsKey(key) {
			return key
		}
	}
	return ""
}

func windowPullRequest(p WindowPullRequest) mergewindow.PullRequest {
	pr := mergewindow.PullRequest{
		Number: p.Head.Number, Head: p.Head.HeadSHA, StoredHeadRef: p.Head.HeadRef, BaseRef: p.Head.BaseRef,
		CrossRepository: p.cross != nil && *p.cross,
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
	isOldVote := func(u string) bool { return u == "approval_check" || u == mergewindow.UnreadReviews }
	if slices.ContainsFunc(pr.Unread, isOldVote) {
		pr.Unread = slices.DeleteFunc(slices.Clone(pr.Unread), isOldVote)
	}
	pr.FailedChecks, pr.PassedChecks, pr.RunningChecks, pr.NotPassedChecks = f.FailedChecks, f.PassedChecks, f.RunningChecks, f.NotPassedChecks
	pr.SuccessfulChecks, pr.CheckRuns = f.SuccessfulChecks, f.CheckRuns
	pr.Labels = f.Labels
	pr.RequiredCheckStart = f.RequiredCheckStart
	pr.GitHubReadiness, pr.ReadinessBeforePush = f.GitHubReadiness, f.ReadinessBeforePush
	if f.Draft != nil {
		pr.Draft = *f.Draft
	}
	pr.StackKnown = f.StackHead == p.Head.HeadSHA && f.StackBase == p.Head.BaseRef && (f.StackNumber == nil) == (f.StackBaseRef == nil)
	if pr.StackKnown && f.StackNumber != nil {
		pr.Stack = &mergewindow.StackPlace{Number: *f.StackNumber, Trunk: *f.StackBaseRef}
	}
	return pr
}
