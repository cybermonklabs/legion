package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/githubbody"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	pushListCap        = 2048
	landingDepth       = 8
	intakeWriter       = "intake"
	defaultBranchField = "default_branch"
)

var errResultsFactsNotStored = errors.New("the results facts an intake event carries were not stored")

func resultsFactsNotStored(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", errResultsFactsNotStored, err)
}

func (in *Intake) recordPushFacts(ctx context.Context, envelope *contracts.Envelope, payload map[string]string) error {
	branch, isBranch := strings.CutPrefix(payload["ref"], "refs/heads/")
	if !isBranch {
		return nil
	}
	repo := payload["repo"]
	body, bodied := pushBodyOf(envelope)
	observed := receivedAt(ctx)
	if at := envelopeEventTime(payload["pushed_at"], observed); at != nil {
		observed = *at
	}
	var failed error
	if name := cmp.Or(payload[defaultBranchField], body.Repository.DefaultBranch); name != "" {
		failed = recordObservedDefaultBranch(ctx, in.pool, in.events, repo, name, observed, "push")
	}
	after := payload["after"]
	if !commitid.Valid(after) || commitid.Zero(after) {
		return resultsFactsNotStored(failed)
	}
	before := payload["before"]
	if payload[contracts.GithubPushForcedField] != "false" || body.Forced {
		before = ""
	}
	current, accepted, err := recordResultsPushTip(ctx, in.pool, repo, branch, before, after, observed)
	if err != nil {
		return resultsFactsNotStored(errors.Join(failed, err))
	}
	listed, complete := pushedCommits(body, bodied)
	now := time.Now()
	if complete {
		failed = errors.Join(failed, recordListedOnDefaultBranch(ctx, in.pool, repo, branch, after, listed, now))
	}
	nos, err := staleBranchNos(ctx, in.pool, repo, branch, current)
	if err != nil {
		return resultsFactsNotStored(errors.Join(failed, err))
	}
	fromList := accepted && complete && payload[contracts.GithubPushForcedField] != "true" && !body.Forced
	inList := make(map[string]bool, len(listed)+1)
	for _, sha := range listed {
		inList[sha] = true
	}
	inList[after] = true
	reads := NewReadCap(WriterFactReads)
	delivery := deliveryIDOf(ctx)
	facts := &FactReads{Pool: in.pool, GitHub: in.github, Attributor: in.attributor, Events: in.events}
	var unread int
	for _, no := range nos {
		if fromList && no.comparedTip == payload["before"] {
			failed = errors.Join(failed, RecordCommitOnBranch(ctx, in.pool, repo, branch, no.sha, inList[no.sha], current, now))
			continue
		}
		fact := MissingFact{Kind: FactOnBranch, Repo: repo, Branch: branch, Commit: no.sha, Tip: current}
		reason, cause := UnreadReadBound, error(nil)
		if reads.Take() {
			cause = facts.Resolve(ctx, fact)
			if cause == nil || errors.Is(cause, ErrFactRefused) {
				continue
			}
			reason = UnreadReadFailed
		}
		if err := StoreUnread(ctx, in.pool, fact, reason, delivery, cause); err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		unread++
	}
	if reads.Reached() {
		logWriterBound(in.tuning.log, in.tuning.resultsBound, unread, "delivery_id", delivery, "repo", repo, "branch", branch)
	}
	return resultsFactsNotStored(failed)
}

func recordResultsPushTip(ctx context.Context, pool *store.Pool, repo, branch, before, after string, observed time.Time) (string, bool, error) {
	if !commitid.Valid(before) || commitid.Zero(before) || before == after {
		return RecordBranchTip(ctx, pool, repo, branch, after, observed)
	}
	tx, err := duty.BeginFenced(store.WithoutBeforeCommit(ctx), pool, pgx.TxOptions{})
	if err != nil {
		return "", false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	var previous string
	err = tx.QueryRow(ctx, `select tip from branch_tips
		where repo = lower($1) and branch = $2 for update`, repo, branch).Scan(&previous)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", false, fmt.Errorf("read the previous tip of %s on %s: %w", branch, repo, err)
	}
	current, accepted, err := RecordBranchTip(ctx, tx, repo, branch, after, observed)
	if err != nil {
		return "", false, err
	}
	if accepted && previous == before {
		// Only current supersessions need proof propagated on every push. Copying the
		// whole history would accumulate another immutable pair on every later tip.
		if _, err := tx.Exec(ctx, `
			with carried as (
				insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
				select h.repo, $3, h.merge_sha, true, $4 from commit_holds h
				where h.repo = lower($1) and h.commit_sha = $2 and h.holds and h.merge_sha <> $3
				  and exists (
				    select from check_result_supersessions s
				    join check_results later on later.id = s.later_result_id
				    join issues i on i.key = later.check_issue_key
				    where later.commit_sha = h.merge_sha and s.later_context->>'branch' = $5
				      and i.closed_at is null
				      and not exists (select from check_result_retractions r where r.result_id = later.id)
				  )
				order by h.merge_sha
				on conflict (repo, commit_sha, merge_sha) do nothing
				returning repo, commit_sha, merge_sha
			)
			delete from commit_holds_unread u using carried c
			where (u.repo, u.commit_sha, u.merge_sha) = (c.repo, c.commit_sha, c.merge_sha)
		`, repo, before, after, observed, branch); err != nil {
			return "", false, fmt.Errorf("carry the comparisons of %s at %s from %s to %s: %w", repo, branch, before, after, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return "", false, fmt.Errorf("record the push of %s to %s: %w", branch, repo, err)
	}
	return current, accepted, nil
}

func pushBodyOf(envelope *contracts.Envelope) (githubbody.PushEvent, bool) {
	body, err := githubbody.Of(*envelope)
	if err != nil {
		return githubbody.PushEvent{}, false
	}
	event, err := githubbody.PushOf(body)
	if err != nil {
		return githubbody.PushEvent{}, false
	}
	return event, true
}

func pushedCommits(event githubbody.PushEvent, bodied bool) ([]string, bool) {
	if !bodied || len(event.Commits) >= pushListCap {
		return nil, false
	}
	shas := make([]string, 0, len(event.Commits))
	for _, raw := range event.Commits {
		var commit struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(raw, &commit) != nil || !commitid.Valid(commit.ID) {
			return nil, false
		}
		shas = append(shas, commit.ID)
	}
	return shas, true
}

func recordListedOnDefaultBranch(ctx context.Context, pool *store.Pool, repo, branch, after string, listed []string, now time.Time) error {
	stored, found, err := StoredDefaultBranch(ctx, pool, repo)
	if err != nil || !found || stored.Branch != branch {
		return err
	}
	if _, err := pool.Exec(ctx, `
		insert into branch_commit_reads (repo, branch, sha, on_branch, compared_tip, read_at)
		select distinct lower($1::text), $2::text, listed.sha, true, $3::text, $4::timestamptz from unnest($5::text[]) as listed(sha)
		on conflict (repo, branch, sha) do update set on_branch = true, compared_tip = excluded.compared_tip,
			unread_reason = null, failure = null, failed_by = null, read_at = excluded.read_at
		where branch_commit_reads.on_branch is distinct from true
	`, repo, branch, after, now, append(slices.Clip(listed), after)); err != nil {
		return fmt.Errorf("record that %s of %s holds the %d commits its push listed: %w", branch, repo, len(listed)+1, err)
	}
	rows, err := pool.Query(ctx, `
		select distinct merge_commit_sha from pull_request_heads
		where lower(repo) = lower($1) and state = 'merged' and merge_commit_sha = any($2::text[]) and merge_commit_sha <> $3
	`, repo, listed, after)
	if err != nil {
		return fmt.Errorf("read which commits a push of %s to %s lists are merge commits: %w", repo, branch, err)
	}
	merges, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read which commits a push of %s to %s lists are merge commits: %w", repo, branch, err)
	}
	var failed error
	for _, merge := range merges {
		failed = errors.Join(failed, storeCommitHolds(ctx, pool, repo, after, merge, true, now))
	}
	return failed
}

type branchNo struct {
	sha, comparedTip string
}

func staleBranchNos(ctx context.Context, q store.Queryer, repo, branch, current string) ([]branchNo, error) {
	rows, err := q.Query(ctx, `
		select sha, compared_tip from branch_commit_reads
		where repo = lower($1) and branch = $2 and on_branch = false and compared_tip is distinct from $3
		order by read_at, sha
	`, repo, branch, current)
	if err != nil {
		return nil, fmt.Errorf("read the nos of %s on %s stored at another tip than %s: %w", branch, repo, current, err)
	}
	defer rows.Close()
	var nos []branchNo
	for rows.Next() {
		var no branchNo
		if err := rows.Scan(&no.sha, &no.comparedTip); err != nil {
			return nil, fmt.Errorf("read the nos of %s on %s stored at another tip than %s: %w", branch, repo, current, err)
		}
		nos = append(nos, no)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the nos of %s on %s stored at another tip than %s: %w", branch, repo, current, err)
	}
	return nos, nil
}

func (in *Intake) recordMergeGroupTip(ctx context.Context, payload map[string]string) error {
	if payload["action"] != "destroyed" || payload["reason"] != "merged" {
		return nil
	}
	branch, isBranch := strings.CutPrefix(payload["base_ref"], "refs/heads/")
	head := payload["head_sha"]
	if !isBranch || !commitid.Valid(head) || commitid.Zero(head) {
		return nil
	}
	_, _, err := RecordBranchTip(ctx, in.pool, payload["repo"], branch, head, receivedAt(ctx))
	return resultsFactsNotStored(err)
}

func withBodyDefaultBranch(envelope *contracts.Envelope, payload map[string]string) map[string]string {
	if payload[defaultBranchField] != "" {
		return payload
	}
	body, err := githubbody.Of(*envelope)
	if err != nil {
		return payload
	}
	event, err := githubbody.PullRequestOf(body)
	if err != nil || event.Repository.DefaultBranch == "" {
		return payload
	}
	payload = maps.Clone(payload)
	payload[defaultBranchField] = event.Repository.DefaultBranch
	return payload
}

func (w pullRequestWriter) recordDefaultBranch(ctx context.Context, payload map[string]string, repo string, number int) error {
	name := payload[defaultBranchField]
	if name == "" {
		return nil
	}
	observed := receivedAt(ctx)
	if at := envelopeEventTime(payload["updated_at"], observed); at != nil {
		observed = *at
	}
	if err := recordObservedDefaultBranch(ctx, w.pool, w.events, repo, name, observed, "pull_request"); err != nil {
		w.log.Warn("dispatch delivery: record a repository's default branch from a pull request event",
			"repo", repo, "number", number, "error", err)
		return resultsFactsNotStored(err)
	}
	return nil
}

// IssuesBehindALanding is every issue credited with a merged pull request of repo that leads to
// headRef: merged into headRef, or into a branch whose own merge leads to headRef, to a depth of 8
// merges, nearest first and by key within a depth. A walk stops at the repository's stored default
// branch: a pull request merged into it is on it already, so a branch it lands elsewhere changes
// no answer about it. It reads only the store, as the results read's walk from a merge to the
// default branch reads its landings (pull_request_heads' merged rows by base and head branch).
// repo is compared without case; headRef "" answers none.
func IssuesBehindALanding(ctx context.Context, q store.Queryer, repo, headRef string) ([]string, error) {
	if headRef == "" {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		with recursive behind (head_ref, issue_key, read_via, depth) as (
			select h.head_ref, h.issue_key, h.read_via, 1
			from pull_request_heads h
			where lower(h.repo) = lower($1) and h.base_ref = $2::text and h.state = 'merged'
				and $2::text is distinct from (select default_branch from repository_default_branches where repo = lower($1))
			union
			select h.head_ref, h.issue_key, h.read_via, b.depth + 1
			from behind b
			join pull_request_heads h on lower(h.repo) = lower($1) and h.base_ref = b.head_ref and h.state = 'merged'
			where b.depth < $3::int
				and b.head_ref is distinct from (select default_branch from repository_default_branches where repo = lower($1))
		)
		select issue_key from behind
		where issue_key is not null and read_via is null
		group by issue_key
		order by min(depth), issue_key
	`, repo, headRef, landingDepth)
	if err != nil {
		return nil, fmt.Errorf("read the issues behind a landing of %s on %s: %w", headRef, repo, err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the issues behind a landing of %s on %s: %w", headRef, repo, err)
	}
	return issues, nil
}

// SettleMerge settles, through settler, the results facts of the issues a merge of pull request
// number of repo, from its head branch headRef, changes: the issue credited with it, then each
// issue behind headRef (IssuesBehindALanding). Every settle shares one cap of WriterFactReads
// reads, stores a failed read unread under failedBy, the event's delivery id, and refuses nothing.
// An event that reaches the cap logs ResultsWriterBoundMessage and adds 1 to bound under
// writer="intake". A nil settler settles nothing. It answers the joined failures of the settles,
// each of which stores what the others read.
func SettleMerge(ctx context.Context, q store.Queryer, settler ResultsSettler, bound *metrics.Counter, repo string, number int, headRef, failedBy string) error {
	return settleMerge(ctx, slog.Default(), q, settler, bound, repo, number, headRef, failedBy)
}

func settleMerge(ctx context.Context, logger *slog.Logger, q store.Queryer, settler ResultsSettler, bound *metrics.Counter, repo string, number int, headRef, failedBy string) error {
	if settler == nil {
		return nil
	}
	issues, err := mergeSettledIssues(ctx, q, repo, number, headRef)
	if err != nil {
		return err
	}
	reads := NewReadCap(WriterFactReads)
	var unread int
	var failed error
	for _, issue := range issues {
		outcome, err := settler.Settle(ctx, issue, SettlePolicy{FailedBy: failedBy, Writer: intakeWriter}, reads)
		unread += outcome.Unread
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("settle the results facts of %s: %w", issue, err))
		}
	}
	if reads.Reached() {
		logWriterBound(logger, bound, unread, "delivery_id", failedBy, "repo", repo, "number", number, "issues", issues)
	}
	return failed
}

func mergeSettledIssues(ctx context.Context, q store.Queryer, repo string, number int, headRef string) ([]string, error) {
	rows, err := q.Query(ctx, `
		select distinct issue_key from pull_request_heads
		where lower(repo) = lower($1) and number = $2 and state = 'merged' and issue_key is not null and read_via is null
		order by issue_key
	`, repo, number)
	if err != nil {
		return nil, fmt.Errorf("read the issue credited with %s#%d: %w", repo, number, err)
	}
	credited, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the issue credited with %s#%d: %w", repo, number, err)
	}
	behind, err := IssuesBehindALanding(ctx, q, repo, headRef)
	if err != nil {
		return nil, err
	}
	issues := credited
	for _, issue := range behind {
		if !slices.Contains(issues, issue) {
			issues = append(issues, issue)
		}
	}
	return issues, nil
}

func logWriterBound(logger *slog.Logger, bound *metrics.Counter, unread int, attrs ...any) {
	logger.Info(ResultsWriterBoundMessage, append(append([]any{"writer", intakeWriter}, attrs...), "unread", unread)...)
	bound.Inc([2]string{"writer", intakeWriter})
}
