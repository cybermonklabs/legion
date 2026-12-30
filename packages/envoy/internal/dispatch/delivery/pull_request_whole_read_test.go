package delivery

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	releaseBeforeUpsertHead = `
	with written as (insert into pull_request_heads as stored (
		repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
		title, url, event_at, checked_at, attribution_rule, merge_commit_sha, merged_at, head_before_sha,
		attribution_complete, read_via, facts_at
	)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $14, $15, $16, nullif($18::text, ''), $13, nullif($19::text, ''), $12)
	on conflict (repo, number) do update set
		(head_sha, base_ref, state, issue_key, event_at, checked_at, head_ref, merge_commit_sha, merged_at, attribution_rule, attribution_complete, read_via) = (
			case when ($17::boolean and not coalesce(excluded.event_at > stored.event_at, false) and coalesce(excluded.head_sha = stored.head_before_sha, false)) then stored.head_sha else excluded.head_sha end,
			case when ($17::boolean and not coalesce(excluded.event_at > stored.event_at, false) and coalesce(excluded.head_sha = stored.head_before_sha, false)) then stored.base_ref else excluded.base_ref end,
			case when (($17::boolean and not coalesce(excluded.event_at > stored.event_at, false)) and excluded.state <> stored.state and excluded.state <> 'merged') then 'open' else excluded.state end,
			case when $13::boolean then excluded.issue_key else stored.issue_key end,
			coalesce(excluded.event_at, stored.event_at),
			case when (($17::boolean and not coalesce(excluded.event_at > stored.event_at, false)) and excluded.state <> stored.state and excluded.state <> 'merged')
				or (($17::boolean and not coalesce(excluded.event_at > stored.event_at, false)) and excluded.head_sha <> stored.head_sha)
				or (not $17::boolean and excluded.event_at = stored.event_at and not excluded.state = 'merged' and (excluded.head_sha <> stored.head_sha or excluded.state <> stored.state))
				then null when ($17::boolean and not coalesce(excluded.event_at > stored.event_at, false)) then stored.checked_at else excluded.checked_at end,
			case when ($17::boolean and not coalesce(excluded.event_at > stored.event_at, false) and coalesce(excluded.head_sha = stored.head_before_sha, false)) then stored.head_ref else excluded.head_ref end,
			case when excluded.merge_commit_sha <> '' then excluded.merge_commit_sha else stored.merge_commit_sha end,
			coalesce(excluded.merged_at, stored.merged_at),
			case when ($17::boolean and not coalesce(excluded.event_at > stored.event_at, false)) or excluded.checked_at is null then stored.attribution_rule else excluded.attribution_rule end,
			$13::boolean,
			case when $17::boolean then null when excluded.read_via is not null then excluded.read_via else stored.read_via end),
		facts_at = case when (($17::boolean and not coalesce(excluded.event_at > stored.event_at, false)) and excluded.state <> stored.state and excluded.state <> 'merged')
			or (($17::boolean and not coalesce(excluded.event_at > stored.event_at, false)) and excluded.head_sha <> stored.head_sha)
			or (not $17::boolean and excluded.event_at = stored.event_at and not excluded.state = 'merged' and (excluded.head_sha <> stored.head_sha or excluded.state <> stored.state))
			then stored.facts_at when ($17::boolean and not coalesce(excluded.event_at > stored.event_at, false)) then stored.facts_at else excluded.checked_at end,
		ci_head_version = case when ($17::boolean and excluded.head_before_sha is not null)
			then coalesce(stored.ci_head_version, 0) + 1 else stored.ci_head_version end,
		ci_read_sha = case when ($17::boolean and excluded.head_before_sha is not null) then null else stored.ci_read_sha end,
		ci_read_version = case when ($17::boolean and excluded.head_before_sha is not null) then null else stored.ci_read_version end,
		attribution_source = case when $13::boolean
			then excluded.attribution_source else stored.attribution_source end,
		title = excluded.title,
		url = excluded.url,
		head_before_sha = case when ($17::boolean and not coalesce(excluded.event_at > stored.event_at, false) and coalesce(excluded.head_sha = stored.head_before_sha, false)) then stored.head_before_sha
			when excluded.head_before_sha is not null or excluded.head_sha <> stored.head_sha then excluded.head_before_sha
			else stored.head_before_sha end
	where (excluded.event_at is null or stored.event_at is null or excluded.event_at >= stored.event_at) and not (stored.state = 'merged' and not excluded.state = 'merged')
	returning 1)
	select exists (select from written)`
	releaseBeforeFactsAtUpsertHead = `
	with written as (insert into pull_request_heads as stored (
		repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
		title, url, event_at, checked_at, attribution_rule, merge_commit_sha, merged_at, head_before_sha,
		attribution_complete, read_via
	)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $14, $15, $16, nullif($18::text, ''), $13, nullif($19::text, ''))
	on conflict (repo, number) do update set
		(head_sha, base_ref, state, issue_key, event_at, checked_at, head_ref, merge_commit_sha, merged_at, attribution_rule, attribution_complete, read_via) = (
			case when ($17::boolean and not coalesce(excluded.event_at > stored.event_at, false) and coalesce(excluded.head_sha = stored.head_before_sha, false)) then stored.head_sha else excluded.head_sha end,
			case when ($17::boolean and not coalesce(excluded.event_at > stored.event_at, false) and coalesce(excluded.head_sha = stored.head_before_sha, false)) then stored.base_ref else excluded.base_ref end,
			case when (($17::boolean and not coalesce(excluded.event_at > stored.event_at, false)) and excluded.state <> stored.state and excluded.state <> 'merged') then 'open' else excluded.state end,
			case when $13::boolean then excluded.issue_key else stored.issue_key end,
			coalesce(excluded.event_at, stored.event_at),
			case when (($17::boolean and not coalesce(excluded.event_at > stored.event_at, false)) and excluded.state <> stored.state and excluded.state <> 'merged')
				or (($17::boolean and not coalesce(excluded.event_at > stored.event_at, false)) and excluded.head_sha <> stored.head_sha)
				or (not $17::boolean and excluded.event_at = stored.event_at and not excluded.state = 'merged' and (excluded.head_sha <> stored.head_sha or excluded.state <> stored.state))
				then null when ($17::boolean and not coalesce(excluded.event_at > stored.event_at, false)) then stored.checked_at else excluded.checked_at end,
			case when ($17::boolean and not coalesce(excluded.event_at > stored.event_at, false) and coalesce(excluded.head_sha = stored.head_before_sha, false)) then stored.head_ref else excluded.head_ref end,
			case when excluded.merge_commit_sha <> '' then excluded.merge_commit_sha else stored.merge_commit_sha end,
			coalesce(excluded.merged_at, stored.merged_at),
			case when ($17::boolean and not coalesce(excluded.event_at > stored.event_at, false)) or excluded.checked_at is null then stored.attribution_rule else excluded.attribution_rule end,
			$13::boolean,
			case when $17::boolean then null when excluded.read_via is not null then excluded.read_via else stored.read_via end),
		ci_head_version = case when ($17::boolean and excluded.head_before_sha is not null)
			then coalesce(stored.ci_head_version, 0) + 1 else stored.ci_head_version end,
		ci_read_sha = case when ($17::boolean and excluded.head_before_sha is not null) then null else stored.ci_read_sha end,
		ci_read_version = case when ($17::boolean and excluded.head_before_sha is not null) then null else stored.ci_read_version end,
		attribution_source = case when $13::boolean
			then excluded.attribution_source else stored.attribution_source end,
		title = excluded.title,
		url = excluded.url,
		head_before_sha = case when ($17::boolean and not coalesce(excluded.event_at > stored.event_at, false) and coalesce(excluded.head_sha = stored.head_before_sha, false)) then stored.head_before_sha
			when excluded.head_before_sha is not null or excluded.head_sha <> stored.head_sha then excluded.head_before_sha
			else stored.head_before_sha end
	where (excluded.event_at is null or stored.event_at is null or excluded.event_at >= stored.event_at) and not (stored.state = 'merged' and not excluded.state = 'merged')
	returning 1)
	select exists (select from written)`
	releaseBeforeWalkMove        = `update pull_request_heads set issue_key = $3, attribution_source = $4 where repo = $1 and number = $2`
	releaseBeforeFollowHeadIssue = `
	update delivery_pull_requests pr
	set issue_key = $3::text, attribution_inputs_stale = true, attribution_gone_since = null, attribution_retry_after = null,
		updated_at = greatest(clock_timestamp(), pr.updated_at + interval '1 microsecond')
	from (
		select stored.repo, stored.number, h.repo as head_repo
		from delivery_pull_requests stored
		left join lateral (
				select h.repo, h.issue_key, h.attribution_source, h.state, h.head_ref, h.attribution_complete, h.reopen_event_at
				from pull_request_heads h
				where lower(h.repo) = lower(stored.repo) and h.number = stored.number
				order by h.repo = stored.repo desc, h.repo collate "C" limit 1
			) h on true
		where lower(stored.repo) = lower($1) and stored.number = $2
	) followed
	where pr.repo = followed.repo and pr.number = followed.number and followed.head_repo = $1
		and pr.issue_key is distinct from $3::text`
	releaseBeforeStoreInputs = `
		update delivery_pull_requests
		set attribution_title_keys = $3, attribution_cited_issues = $4, attribution_branch_keys = $5,
			attribution_commit_keys = $6, sessions = $7, attribution_checked_at = null,
			attribution_body_trailer_keys = $8, attribution_commit_trailer_keys = $9,
			attribution_head_repo = coalesce($11, attribution_head_repo),
			attribution_title_only_keys = $12,
			attribution_inputs_stale = false, attribution_gone_since = null, attribution_retry_after = null, updated_at = now()
		where repo = $1 and number = $2 and updated_at = $10`
	releaseBeforeGoneInputs   = releaseBeforeStoreInputs + " and not attribution_inputs_stale and attribution_title_only_keys is not null"
	releaseBeforeUpsertInputs = `
		insert into delivery_pull_requests (
			repo, number, title, url, author, created_at, merged_at, first_commit_at,
			merge_commit_sha, additions, deletions, rework, issue_key, sessions, partial,
			attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
			attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_head_repo, attribution_inputs_stale,
			attribution_title_only_keys, merge_event_at
		)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25)
		on conflict (repo, number) do update set
			title = excluded.title,
			url = excluded.url,
			author = excluded.author,
			created_at = excluded.created_at,
			merged_at = excluded.merged_at,
			merge_event_at = greatest(excluded.merge_event_at, delivery_pull_requests.merge_event_at),
			first_commit_at = excluded.first_commit_at,
			merge_commit_sha = excluded.merge_commit_sha,
			additions = excluded.additions,
			deletions = excluded.deletions,
			rework = excluded.rework,
			issue_key = excluded.issue_key,
			sessions = excluded.sessions,
			partial = excluded.partial,
			attribution_title_keys = coalesce(excluded.attribution_title_keys, delivery_pull_requests.attribution_title_keys),
			attribution_cited_issues = coalesce(excluded.attribution_cited_issues, delivery_pull_requests.attribution_cited_issues),
			attribution_branch_keys = coalesce(excluded.attribution_branch_keys, delivery_pull_requests.attribution_branch_keys),
			attribution_commit_keys = coalesce(excluded.attribution_commit_keys, delivery_pull_requests.attribution_commit_keys),
			attribution_body_trailer_keys = coalesce(excluded.attribution_body_trailer_keys, delivery_pull_requests.attribution_body_trailer_keys),
			attribution_commit_trailer_keys = coalesce(excluded.attribution_commit_trailer_keys, delivery_pull_requests.attribution_commit_trailer_keys),
			attribution_head_repo = coalesce(excluded.attribution_head_repo, delivery_pull_requests.attribution_head_repo),
			attribution_title_only_keys = coalesce(excluded.attribution_title_only_keys, delivery_pull_requests.attribution_title_only_keys),
			attribution_inputs_stale = delivery_pull_requests.attribution_inputs_stale or excluded.attribution_inputs_stale,
			attribution_gone_since = case when excluded.attribution_title_keys is null then delivery_pull_requests.attribution_gone_since end,
			attribution_retry_after = case when excluded.attribution_title_keys is null then delivery_pull_requests.attribution_retry_after end,
			unfetchable_at = null,
			unfetchable_reason = null,
			updated_at = now()
		where delivery_pull_requests.partial or not excluded.partial
	`
	releaseBeforeStamp = `
	update pull_request_heads set checked_at = $3, attribution_rule = $4
	where repo = $1 and number = $2`
	releaseBeforeRule      = 20
	releaseBeforeUnreadArm = `
		select repo, number from pull_request_heads
		where read_via is null
		  and ((state = 'open' and checked_at is null)
		    or (state = 'merged' and checked_at is null))
		order by repo, number
		limit $1
	`
	releaseBeforeRuleArm = `
		select repo, number from pull_request_heads
		where read_via is null
		  and ((state = 'open' and attribution_rule < $1 and checked_at is not null)
		    or (state = 'merged' and attribution_rule < $1 and checked_at is not null))
		order by state <> 'open', checked_at, repo, number
		limit $2
	`
	releaseBeforeDueParents = `
	select repo, number, head_sha, state from pull_request_heads
	where read_via is not null
	  and ((state = 'open' and (checked_at is null or checked_at <= $1))
	    or (state = 'merged' and checked_at is null))
	order by checked_at nulls first, repo, number
	limit $2`
	releaseBeforeRecordAnswered = `
		insert into commit_pull_reads (repo, sha, not_before, answered) values ($1, $2, $3, true)
		on conflict (repo, sha) do update
			set not_before = case
				when $4 and commit_pull_reads.not_before > $5 then excluded.not_before
				else greatest(commit_pull_reads.not_before, excluded.not_before)
			end, answered = true`
)

type wholeHistoryReadRow struct {
	head, base, issue, source string
	complete, marked, checked bool
	rule                      int
	keysHead                  *string
	trailers, mentions        []string
	decided                   *bool
}

func readWholeReadRow(t *testing.T, ctx context.Context, pool *store.Pool, number int) wholeHistoryReadRow {
	t.Helper()
	var row wholeHistoryReadRow
	if err := pool.QueryRow(ctx, `
		select head_sha, base_ref, coalesce(issue_key, ''), attribution_source, attribution_complete,
			attribution_whole_read_at is not null, checked_at is not null, attribution_rule,
			attribution_commit_keys_head, attribution_commit_trailer_keys, attribution_commit_keys, attribution_history_decided
		from pull_request_heads where repo = 'acme/widgets' and number = $1
	`, number).Scan(&row.head, &row.base, &row.issue, &row.source, &row.complete, &row.marked, &row.checked, &row.rule,
		&row.keysHead, &row.trailers, &row.mentions, &row.decided); err != nil {
		t.Fatalf("read the head of #%d: %v", number, err)
	}
	return row
}

func (r wholeHistoryReadRow) keysAt(head string) bool {
	return r.keysHead != nil && *r.keysHead == head && r.trailers != nil && r.mentions != nil
}

func (r wholeHistoryReadRow) historyDecided() bool { return r.decided != nil && *r.decided }

func historyWrite(number int, issue *string, source attributionSource, head, base string, at time.Time, keys *commitKeys, decided bool) PullRequestHead {
	write := attributedHeadRow(number, issue, source)
	write.HeadSHA, write.BaseRef = head, base
	write.EventAt, write.CheckedAt = &at, &at
	write.historyKeys, write.historyDecided = keys, decided
	write.historyBase = fmt.Sprintf("%08x%032x", number, 0)
	write.readInputs = &standsForNoInputs
	return write
}

func incompleteWrite(number int, head, base string, at time.Time, checked *time.Time) PullRequestHead {
	write := attributedHeadRow(number, nil, sourceNone)
	write.AttributionComplete = false
	write.HeadSHA, write.BaseRef, write.EventAt, write.CheckedAt = head, base, &at, checked
	return write
}

func offered(t *testing.T, ctx context.Context, pool *store.Pool, number int) bool {
	t.Helper()
	return offeredIn(t, ctx, pool, "acme/widgets", number)
}

func offeredIn(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) bool {
	t.Helper()
	heads, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
	if err != nil {
		t.Fatalf("list the stale heads: %v", err)
	}
	return slices.ContainsFunc(heads, func(head PullRequestHead) bool { return head.Repo == repo && head.Number == number })
}

func writeHeadAsTheReleaseBefore(t *testing.T, ctx context.Context, pool *store.Pool, why string, head PullRequestHead) {
	t.Helper()
	writeHeadWithUpsert(t, ctx, pool, releaseBeforeUpsertHead, why, head)
}

func writeHeadWithUpsert(t *testing.T, ctx context.Context, pool *store.Pool, upsert, why string, head PullRequestHead) {
	t.Helper()
	var applied bool
	if err := pool.QueryRow(ctx, upsert,
		head.Repo, head.Number, head.HeadSHA, head.HeadRef, head.BaseRef, head.State,
		head.IssueKey, head.AttributionSource, head.Title, head.URL, head.EventAt, head.CheckedAt,
		head.AttributionComplete, releaseBeforeRule, head.MergeCommitSHA, head.MergedAt, head.FromEvent, head.Before, head.ReadVia,
	).Scan(&applied); err != nil || !applied {
		t.Fatalf("%s: applied %v, %v", why, applied, err)
	}
}

// TestAWriteOfTheReleaseBeforeLeavesAnAtRiskRowUntrusted: each writer of an attribution, in the
// release before's SQL form, which names no marker, leaves the row as follows. A complete row of
// an at-risk source reads incomplete at the release before's own rule, 20, which this build's
// reconcile offers; one of a safe source stays complete; an upsert of the facts a proven row holds
// takes its marker, since the row holds no body the read behind that write met, and keeps its keys;
// a stamp alone, of the release before or of this build, a mark that leaves the row unread
// (LeaveClosedHeadsUnread, LeaveLinkedHeadsUnread) or the time of a failed read keeps the marker;
// the walk's move takes it away; a stamp at rule 20 is offered once more; an edit that moves the
// issue key from the title to the body, which keeps the issue and the source title_body a cut list
// gives, takes the head row's marker and leaves its delivery row unread; an edit of the body alone
// that turns its trailer into a plain mention of the same issue, which keeps the title, the issue
// and the source title_body while a commit trailer past the listed commits now decides the credit,
// takes the head row's marker too, written by the release before or by a release before
// 20261224040000, whose upsert names no facts_at (releaseBeforeFactsAtUpsertHead); and the
// delivery row's copies of the inputs go unread.
func TestAWriteOfTheReleaseBeforeLeavesAnAtRiskRowUntrusted(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 901)
	other := seedHeadIssue(t, ctx, pool, 902)
	start := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	keys := &commitKeys{trailers: []string{issue}, mentions: []string{issue}}
	write := func(why string, head PullRequestHead) {
		t.Helper()
		if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
			t.Fatalf("%s: %v", why, err)
		}
	}
	releaseBefore := func(why string, head PullRequestHead) {
		t.Helper()
		writeHeadAsTheReleaseBefore(t, ctx, pool, why, head)
	}
	exec := func(why, statement string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", why, err)
		}
	}

	t.Run("upsertHeadQuery, complete, at-risk source", func(t *testing.T) {
		write("this build proves #911", historyWrite(911, &issue, sourceCommitMessage, "h911", "main", start, keys, true))
		releaseBefore("the release before credits #911 from a cut list", historyWrite(911, &other, sourceCommitMessage, "h911", "main", start.Add(time.Minute), nil, false))
		releaseBefore("the release before writes #912 first", historyWrite(912, &other, sourceTitleBody, "h912", "main", start, nil, false))
		for _, number := range []int{911, 912} {
			got := readWholeReadRow(t, ctx, pool, number)
			if got.complete || got.marked || got.rule != releaseBeforeRule {
				t.Errorf("#%d after the release before's complete write = %+v, want incomplete with no marker at rule %d", number, got, releaseBeforeRule)
			}
			if !offered(t, ctx, pool, number) {
				t.Errorf("#%d after the release before's complete write is not offered to the reconcile", number)
			}
		}
	})
	t.Run("upsertHeadQuery, complete, safe source", func(t *testing.T) {
		releaseBefore("the release before credits #913 by its branch", historyWrite(913, &issue, sourceBranch, "h913", "main", start, nil, false))
		if got := readWholeReadRow(t, ctx, pool, 913); !got.complete || got.source != string(sourceBranch) {
			t.Errorf("#913 after the release before's branch credit = %+v, want it complete: no history could change it", got)
		}
	})
	t.Run("an upsert of the facts the row holds", func(t *testing.T) {
		write("this build proves #914", historyWrite(914, &issue, sourceCommitMessage, "h914", "main", start, keys, true))
		releaseBefore("the release before writes the facts #914 holds", historyWrite(914, &issue, sourceCommitMessage, "h914", "main", start.Add(time.Minute), nil, false))
		if got := readWholeReadRow(t, ctx, pool, 914); got.complete || got.marked || got.rule != releaseBeforeRule || !got.keysAt("h914") {
			t.Errorf("#914 after the release before wrote the facts it holds = %+v, want incomplete with no marker at rule %d and its keys kept: "+
				"the row holds no body the read behind that write met", got, releaseBeforeRule)
		}
		if !offered(t, ctx, pool, 914) {
			t.Error("#914 after the release before wrote the facts it holds is not offered to the reconcile")
		}
	})
	t.Run("a stamp alone", func(t *testing.T) {
		write("this build proves #919", historyWrite(919, &issue, sourceCommitMessage, "h919", "main", start, keys, true))
		kept := func(after string, checked bool) {
			t.Helper()
			if got := readWholeReadRow(t, ctx, pool, 919); !got.complete || !got.marked || !got.keysAt("h919") || got.checked != checked {
				t.Errorf("#919 after %s = %+v, want it complete with its marker and keys, read %t", after, got, checked)
			}
		}
		exec("the release before stamps #919 read", releaseBeforeStamp, "acme/widgets", 919, start.Add(time.Minute), releaseBeforeRule)
		kept("the release before's stamp", true)
		if err := MarkPullRequestHeadChecked(ctx, pool, "acme/widgets", 919, 0, start.Add(2*time.Minute)); err != nil {
			t.Fatal(err)
		}
		kept("this build's stamp", true)
		if left, err := (&Attributor{}).LeaveClosedHeadsUnread(ctx, pool, "acme/widgets", "main", "9191919191919191919191919191919191919191",
			"Merge pull request #919 from acme/work"); err != nil || left != 1 {
			t.Fatalf("leave #919 unread on a push of its merge: %d rows, %v; want 1", left, err)
		}
		kept("a push of its merge left it unread", false)
		marks, err := unreadMarksMade(ctx, pool)
		if err != nil {
			t.Fatal(err)
		}
		if err := MarkPullRequestHeadChecked(ctx, pool, "acme/widgets", 919, marks, start.Add(3*time.Minute)); err != nil {
			t.Fatal(err)
		}
		if err := (&Attributor{}).LeaveLinkedHeadsUnread(ctx, pool, []string{"https://github.com/acme/widgets/pull/919"}); err != nil {
			t.Fatal(err)
		}
		kept("a link's change left it unread", false)
		exec("this build records a failed read of #919", `update pull_request_heads set read_failed_at = $3 where repo = $1 and number = $2`,
			"acme/widgets", 919, start.Add(4*time.Minute))
		kept("the time of a failed read", false)
	})
	t.Run("the walk's move", func(t *testing.T) {
		merged := historyWrite(915, &issue, sourceCommitMessage, "h915", "main", start, keys, true)
		merged.State, merged.MergeCommitSHA, merged.MergedAt = "merged", "m915", &start
		write("this build proves merged #915", merged)
		exec("the release before's walk moves #915", releaseBeforeWalkMove, "acme/widgets", 915, other, string(sourceTitleBody))
		got := readWholeReadRow(t, ctx, pool, 915)
		if got.complete || got.marked || got.rule != releaseBeforeRule {
			t.Errorf("#915 after the release before's walk moved it = %+v, want incomplete with no marker at rule %d", got, releaseBeforeRule)
		}
		if !offered(t, ctx, pool, 915) {
			t.Error("#915 after the release before's walk moved it is not offered to the reconcile")
		}
	})
	t.Run("MarkPullRequestHeadChecked", func(t *testing.T) {
		releaseBefore("the release before writes #916", historyWrite(916, &issue, sourceTitleBody, "h916", "main", start, nil, false))
		if err := MarkPullRequestHeadChecked(ctx, pool, "acme/widgets", 916, 0, start.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		exec("the release before stamps #916", releaseBeforeStamp, "acme/widgets", 916, start.Add(2*time.Minute), releaseBeforeRule)
		if got := readWholeReadRow(t, ctx, pool, 916); got.rule != releaseBeforeRule || !offered(t, ctx, pool, 916) {
			t.Errorf("#916 after the release before's stamp = %+v, want it at rule %d and offered once more", got, releaseBeforeRule)
		}
	})
	t.Run("an edit that moves the issue key from the title to the body", func(t *testing.T) {
		write("this build proves #917, credited by the key its title holds alone", historyWrite(917, &issue, sourceTitleBody, "h917", "main", start, keys, false))
		merged := start
		if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
			Repo: "acme/widgets", Number: 917, Title: issue + ": the work", Author: "octocat", MergedAt: &merged,
			Attribution: &AttributionInputs{TitleKeys: []string{issue}, TitleOnlyKeys: []string{issue}, CommitKeys: []string{issue},
				CommitTrailerKeys: []string{issue}, HeadRepo: ownWidgets()},
		}); err != nil {
			t.Fatalf("store the delivery row of #917: %v", err)
		}
		if premise := readWholeReadRow(t, ctx, pool, 917); !premise.complete || !premise.marked || unread(t, ctx, pool, 917) {
			t.Fatalf("premise: #917 = %+v, delivery row unread %v; want it complete with its marker and its delivery row read",
				premise, unread(t, ctx, pool, 917))
		}
		edited := historyWrite(917, &issue, sourceTitleBody, "h917", "main", start.Add(time.Minute), nil, false)
		edited.Title = "the work"
		releaseBefore("the release before writes #917's edit, crediting the body's mention from a cut list", edited)
		got := readWholeReadRow(t, ctx, pool, 917)
		if got.complete || got.marked || got.rule != releaseBeforeRule || got.issue != issue || got.source != string(sourceTitleBody) {
			t.Errorf("#917 after the release before wrote the edit = %+v, want %s by title_body, incomplete with no marker at rule %d",
				got, issue, releaseBeforeRule)
		}
		if !offered(t, ctx, pool, 917) {
			t.Error("#917 after the release before wrote the edit is not offered to the reconcile")
		}
		row := deliveryRowOf(t, ctx, pool, 917)
		exec("the release before stores the edit's inputs", releaseBeforeStoreInputs, "acme/widgets", 917,
			[]string{issue}, []string{}, []string{}, []string{issue}, []string{}, []string{}, []string{issue}, row.UpdatedAt, nil, []string{})
		if !unread(t, ctx, pool, 917) {
			t.Error("#917's delivery row after the release before stored the edit's inputs is not read again whole")
		}
	})
	for _, earlier := range []struct {
		number       int
		name, upsert string
	}{
		{918, "the release before", releaseBeforeUpsertHead},
		{920, "a release before 20261224040000, which names no facts_at", releaseBeforeFactsAtUpsertHead},
	} {
		t.Run("an edit of the body alone that turns its trailer into a mention, by "+earlier.name, func(t *testing.T) {
			number, head := earlier.number, "h"+strconv.Itoa(earlier.number)
			proved := historyWrite(number, &issue, sourceTitleBody, head, "main", start, &commitKeys{trailers: []string{other}, mentions: []string{}}, false)
			proved.Title = "the work"
			write(fmt.Sprintf("this build proves #%d, credited by its body's trailer over a commit trailer past the listed commits", number), proved)
			if premise := readWholeReadRow(t, ctx, pool, number); !premise.complete || !premise.marked {
				t.Fatalf("premise: #%d = %+v, want it complete with its marker", number, premise)
			}
			edited := historyWrite(number, &issue, sourceTitleBody, head, "main", start.Add(time.Minute), nil, false)
			edited.Title = proved.Title
			writeHeadWithUpsert(t, ctx, pool, earlier.upsert,
				fmt.Sprintf("%s writes #%d's edit, crediting the body's mention from a cut list", earlier.name, number), edited)
			got := readWholeReadRow(t, ctx, pool, number)
			if got.complete || got.marked || got.rule != releaseBeforeRule || got.issue != issue || got.source != string(sourceTitleBody) {
				t.Errorf("#%d after %s wrote the edit = %+v, want %s by title_body, incomplete with no marker at rule %d: "+
					"the commit trailer naming %s now outranks the body's mention", number, earlier.name, got, issue, releaseBeforeRule, other)
			}
			if !offered(t, ctx, pool, number) {
				t.Errorf("#%d after %s wrote the edit is not offered to the reconcile", number, earlier.name)
			}
		})
	}

	storedDelivery := func(number int) DeliveryPullRequest {
		t.Helper()
		merged := start
		if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
			Repo: "acme/widgets", Number: number, Title: "the work", Author: "octocat", MergedAt: &merged,
			Attribution: &AttributionInputs{CommitKeys: []string{issue}, CommitTrailerKeys: []string{issue}, HeadRepo: ownWidgets()},
		}); err != nil {
			t.Fatalf("store the delivery row of #%d: %v", number, err)
		}
		row := deliveryRowOf(t, ctx, pool, number)
		if unread(t, ctx, pool, number) {
			t.Fatalf("#%d's delivery row this build stored with its inputs is unread", number)
		}
		return row
	}
	t.Run("followHeadIssue", func(t *testing.T) {
		storedDelivery(921)
		write("this build proves #921", historyWrite(921, &issue, sourceCommitMessage, "h921", "main", start, keys, true))
		exec("the release before follows another issue", releaseBeforeFollowHeadIssue, "acme/widgets", 921, other)
		if !unread(t, ctx, pool, 921) {
			t.Error("#921's delivery row after the release before's follow is not read again")
		}
	})
	t.Run("StoreAttributionInputs", func(t *testing.T) {
		row := storedDelivery(922)
		exec("the release before stores cut keys", releaseBeforeStoreInputs, "acme/widgets", 922,
			[]string{}, []string{}, []string{}, []string{other}, []string{}, []string{}, []string{other}, row.UpdatedAt, nil, []string{})
		if !unread(t, ctx, pool, 922) {
			t.Error("#922's delivery row after the release before stored cut keys is not read again whole")
		}
	})
	t.Run("upsertPullRequestRow", func(t *testing.T) {
		storedDelivery(923)
		exec("the release before completes with cut keys", releaseBeforeUpsertInputs, "acme/widgets", 923, "the work", "", "octocat",
			nil, start, nil, nil, nil, nil, false, nil, []string{}, false,
			[]string{}, []string{}, []string{}, []string{other}, []string{}, []string{other}, "acme/widgets", false, []string{}, nil)
		if !unread(t, ctx, pool, 923) {
			t.Error("#923's delivery row after the release before's completion with cut keys is not read again whole")
		}
	})
	t.Run("StoreGoneAttributionInputs", func(t *testing.T) {
		row := storedDelivery(924)
		exec("the release before stores cut keys", releaseBeforeStoreInputs, "acme/widgets", 924,
			[]string{}, []string{}, []string{}, []string{other}, []string{}, []string{}, []string{other}, row.UpdatedAt, nil, []string{})
		row = deliveryRowOf(t, ctx, pool, 924)
		exec("the release before stores them back on a gone answer", releaseBeforeGoneInputs, "acme/widgets", 924,
			[]string{}, []string{}, []string{}, []string{other}, []string{}, []string{}, []string{other}, row.UpdatedAt, nil, []string{})
		if !unread(t, ctx, pool, 924) {
			t.Fatal("#924's delivery row after the release before stored its inputs back is not read again whole")
		}
		row = deliveryRowOf(t, ctx, pool, 924)
		if err := StoreGoneAttributionInputs(ctx, pool, "acme/widgets", 924, row.UpdatedAt, AttributionInputs{CommitKeys: []string{issue}}, nil); err != nil {
			t.Fatal(err)
		}
		after := deliveryRowOf(t, ctx, pool, 924)
		if !slices.Equal(after.Attribution.CommitKeys, []string{other}) || unread(t, ctx, pool, 924) {
			t.Errorf("#924 after this build's gone answer holds commit keys %v and is listed %v, want the row's own keys kept and the row backed off",
				after.Attribution.CommitKeys, unread(t, ctx, pool, 924))
		}
	})
	t.Run("a legacy commit read is not stored coverage", func(t *testing.T) {
		const repo = "acme/widgets"
		commit := sha("c")
		now := time.Now()
		exec("the release before records an answered commit read", releaseBeforeRecordAnswered, repo, commit, now.Add(time.Hour), false, now)
		if coverage, err := StoredCommitPullCoverage(ctx, pool, repo, []string{commit}); err != nil || len(coverage) != 0 {
			t.Fatalf("coverage after the release before's answer = %v, %v; want no coverage", coverage, err)
		}
		fake := newFakeGitHub(t)
		var reads atomic.Int32
		fake.handle("GET /repos/acme/widgets/commits/"+commit+"/pulls", func(w http.ResponseWriter, _ *http.Request) {
			reads.Add(1)
			fmt.Fprint(w, `[]`)
		})
		writer := &FactReads{Pool: pool, GitHub: fake.newTestClient(), Attributor: NewAttributor()}
		if err := writer.Resolve(ctx, MissingFact{Kind: FactCommitPulls, Repo: repo, Commit: commit}); err != nil {
			t.Fatalf("resolve the commit's pull requests: %v", err)
		}
		if coverage, err := StoredCommitPullCoverage(ctx, pool, repo, []string{commit}); err != nil || !coverage[commit].Read {
			t.Fatalf("coverage after GitHub answered = %v, %v; want read coverage", coverage, err)
		}
		exec("the release before records the same commit again", releaseBeforeRecordAnswered, repo, commit, now.Add(2*time.Hour), false, now)
		if coverage, err := StoredCommitPullCoverage(ctx, pool, repo, []string{commit}); err != nil || !coverage[commit].Read {
			t.Fatalf("coverage after the release before wrote again = %v, %v; want this build's read coverage", coverage, err)
		}
		if got := reads.Load(); got != 1 {
			t.Fatalf("the writer made %d reads of the commit's pull requests, want one", got)
		}
	})
}

func ownWidgets() *string {
	own := "acme/widgets"
	return &own
}

func deliveryRowOf(t *testing.T, ctx context.Context, pool *store.Pool, number int) DeliveryPullRequest {
	t.Helper()
	rows, err := listPullRequests(ctx, pool, `select `+PullRequestColumns+` from delivery_pull_requests where repo = 'acme/widgets' and number = $1`, number)
	if err != nil || len(rows) != 1 {
		t.Fatalf("read the delivery row of #%d: %v, %d rows", number, err, len(rows))
	}
	return rows[0]
}

func unread(t *testing.T, ctx context.Context, pool *store.Pool, number int) bool {
	t.Helper()
	listed, err := ListUnreadAttributionPullRequests(ctx, pool, 1000)
	if err != nil {
		t.Fatalf("list the unread attribution inputs: %v", err)
	}
	return slices.ContainsFunc(listed, func(pr DeliveryPullRequest) bool { return pr.Repo == "acme/widgets" && pr.Number == number })
}

// TestTheCommitKeysFollowTheHeadAndBaseTheRowEndsWith: a row keeps the commit keys of a whole
// history read only while it holds the head and base they were read at (upsertHeadKeys). An
// incomplete write over a row a whole history read proved leaves the row incomplete, with no
// marker, not history decided and stamped with the write's read, keeping its issue, and keeps the
// keys at the same head and base and drops them at a moved head or base. A write in the row's own
// second at another head, and a complete copy of the head a push replaced, keep the keys to the
// head the row ends with, so the check constraint refuses neither.
func TestTheCommitKeysFollowTheHeadAndBaseTheRowEndsWith(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 941)
	other := seedHeadIssue(t, ctx, pool, 942)
	start := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	keys := &commitKeys{trailers: []string{issue}, mentions: []string{issue}}
	write := func(t *testing.T, why string, head PullRequestHead) {
		t.Helper()
		if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
			t.Fatalf("%s: %v", why, err)
		}
	}
	for _, row := range []struct {
		name       string
		number     int
		head, base string
		keysKept   bool
	}{
		{"an incomplete write at the same head and base", 951, "h1", "main", true},
		{"an incomplete write at a moved head", 952, "h2", "main", false},
		{"an incomplete write at the same head with a moved base", 953, "h1", "release", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			write(t, "the whole history read", historyWrite(row.number, &issue, sourceCommitMessage, "h1", "main", start, keys, true))
			if got := readWholeReadRow(t, ctx, pool, row.number); !got.complete || !got.marked || !got.keysAt("h1") || !got.historyDecided() {
				t.Fatalf("#%d after its whole history read = %+v, want it proven with its keys at h1", row.number, got)
			}
			failed := incompleteWrite(row.number, row.head, row.base, start.Add(time.Minute), nil)
			failed.incomplete = EarlierRead{By: fmt.Sprintf("read-%d", row.number), At: start.Add(time.Minute), Cause: "status 502 for the comparison"}
			write(t, "the incomplete write", failed)
			got := readWholeReadRow(t, ctx, pool, row.number)
			if got.complete || got.marked || got.historyDecided() || (got.keysHead != nil) != row.keysKept || got.issue != issue ||
				got.rule != AttributionRuleVersion {
				t.Errorf("#%d after %s = %+v, want it incomplete, credited to %s still, with no marker, not history decided, keys kept %v, at rule %d",
					row.number, row.name, got, issue, row.keysKept, AttributionRuleVersion)
			}
			if stamp := readIncompleteStamp(t, ctx, pool, row.number); !sameRead(stamp, failed.incomplete) {
				t.Errorf("#%d after %s names the read %+v, want the write's, %+v", row.number, row.name, stamp, failed.incomplete)
			}
		})
	}
	t.Run("a stored-keys write at one head over a same-second whole read at another", func(t *testing.T) {
		write(t, "the whole read at h2", historyWrite(954, &issue, sourceCommitMessage, "h2", "main", start, keys, true))
		standIn := historyWrite(954, &issue, sourceTitleBody, "h1", "main", start, nil, true)
		write(t, "the stand-in's write at h1", standIn)
		got := readWholeReadRow(t, ctx, pool, 954)
		if got.head != "h1" || got.keysHead != nil || got.historyDecided() {
			t.Errorf("#954 after a same-second stand-in write at another head = %+v, want it at h1 with no keys and not history decided", got)
		}
	})
	t.Run("a complete copy of the head a push replaced", func(t *testing.T) {
		push := historyWrite(962, &issue, sourceCommitMessage, "h2", "main", start, keys, true)
		push.FromEvent, push.Before = true, "h1"
		write(t, "the push", push)
		replaced := historyWrite(962, &other, sourceCommitMessage, "h1", "main", start, &commitKeys{trailers: []string{other}, mentions: []string{other}}, true)
		replaced.FromEvent = true
		write(t, "the copy of the replaced head", replaced)
		got := readWholeReadRow(t, ctx, pool, 962)
		if got.head != "h2" || !got.keysAt("h2") || !slices.Equal(got.trailers, []string{issue}) || got.historyDecided() {
			t.Errorf("#962 after a complete copy of the replaced head = %+v, want it at h2 with h2's keys and not history decided", got)
		}
		if got.issue != issue || got.source != string(sourceCommitMessage) || !got.complete || !got.marked {
			t.Errorf("#962 kept h2 with attribution %+v, want h2's proven credit %s, never the replaced head's credit %s", got, issue, other)
		}
	})
}

func TestAStoredForkHistoryDoesNotProveAnInstalledParent(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	forkIssue := seedHeadIssue(t, ctx, pool, 943)
	parentIssue := seedHeadIssue(t, ctx, pool, 944)
	const sha = "31313131313131313131313131313131313131a2"
	at := time.Now().UTC().Add(-time.Hour)
	stored := historyWrite(31, &forkIssue, sourceCommitMessage, sha, "main", at,
		&commitKeys{trailers: []string{forkIssue}, mentions: []string{forkIssue}}, true)
	if err := UpsertPullRequestHead(ctx, pool, nil, stored); err != nil {
		t.Fatal(err)
	}
	fake := newFakeGitHub(t)
	serveForkOf(t, fake, forkRepo, parentRepo)
	pull := parentPullJSON(31, "Tidy the popup", "work", sha, "open")
	pull["commits"] = 1
	pull["base"].(map[string]any)["sha"] = "parent-base"
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{pull})
	})
	var parentReads atomic.Int32
	fake.handle("GET /repos/upstream/widgets/pulls/31/commits", func(w http.ResponseWriter, _ *http.Request) {
		parentReads.Add(1)
		mustEncode(t, w, commitsJSON([]githubapp.Commit{{SHA: sha, Message: "fix: the popup\n\nDispatch: " + parentIssue}}))
	})
	read, err := NewAttributor().ReadCommitPullsWithAnswers(ctx, pool, fake.newTestClient(), &CommitMessageReads{}, HeadAnswers{}, forkRepo, sha, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(read.Heads) != 1 {
		t.Fatalf("read %d heads, want the installed parent's pull request", len(read.Heads))
	}
	head := read.Heads[0]
	if head.Repo != forkRepo || creditedTo(head.IssueKey) != parentIssue || !head.AttributionComplete {
		t.Errorf("installed parent's attribution = %+v, want its own history's proven credit %s, not the fork history's %s", head, parentIssue, forkIssue)
	}
	if got := parentReads.Load(); got != 1 {
		t.Errorf("read the parent's history %d times, want once: the fork's stored keys prove no parent history", got)
	}
}

func historyWhoseComparisonFails(number int, title string, fail func(w http.ResponseWriter)) *servedHistory {
	return &servedHistory{repo: deliveryRepo, number: number, base: fmt.Sprintf("%08x%032x", number, 0), title: title, branch: "topic",
		history: historyOfLength(number, 300, func(i int) string { return fmt.Sprintf("step %d", i) }),
		fail: func(w http.ResponseWriter, _ *http.Request, what string, _ int) bool {
			if what != "compare" {
				return false
			}
			fail(w)
			return true
		}}
}

func answerServerError(w http.ResponseWriter) {
	w.WriteHeader(http.StatusInternalServerError)
	fmt.Fprint(w, `{"message":"Server Error"}`)
}

func answerValidationFailed(w http.ResponseWriter) {
	w.WriteHeader(http.StatusUnprocessableEntity)
	fmt.Fprint(w, `{"message":"Validation Failed"}`)
}

func answerTokenRateLimited(w http.ResponseWriter) {
	w.Header().Set("X-RateLimit-Remaining", "0")
	w.Header().Set("Retry-After", "60")
	w.WriteHeader(http.StatusForbidden)
	fmt.Fprint(w, `{"message":"API rate limit exceeded"}`)
}

// TestAFailedHistoryReadIsJudgedFromTheStoredKeys: a writer whose history read fails at the
// comparison judges the pull request from the commit keys of its stored whole read at its head and
// base under this build's rule, ranked with the write's own title. The intake's edit after a 500
// or a rate limit, and a results read's refresh (RefreshPullRequestHead) after a 500 or a 422,
// store the row complete, with a fresh marker, and read, owing the merge window no read; a title
// that now names another issue wins over the commit mention that decided the stored credit. A
// refresh that meets a rate limit returns it and writes nothing. Where no keys stand in (a whole
// read under an older rule), the edit leaves the row incomplete, stamped and unread, and a refresh
// GitHub refused for good leaves it incomplete, stamped and read. An edit whose recheck under the
// row's lock a link overtook leaves the row incomplete and unread, and owes the merge window its
// read.
func TestAFailedHistoryReadIsJudgedFromTheStoredKeys(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 943)
	other := seedHeadIssue(t, ctx, pool, 944)
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	trailerKeys := &commitKeys{trailers: []string{issue}, mentions: []string{issue}}
	mentionKeys := &commitKeys{trailers: []string{}, mentions: []string{issue}}
	attributor := func() *Attributor { return NewAttributor().WithMergeWindow([]string{deliveryRepo}) }
	served := func(t *testing.T, h *servedHistory, keys *commitKeys) *githubapp.Client {
		t.Helper()
		fake := newFakeGitHub(t)
		serveHistory(t, fake, h)
		if err := UpsertPullRequestHead(ctx, pool, nil, historyWrite(h.number, &issue, sourceCommitMessage, h.headSHA(), "main", start, keys, true)); err != nil {
			t.Fatalf("the whole history read of #%d: %v", h.number, err)
		}
		if got := readWholeReadRow(t, ctx, pool, h.number); !got.complete || !got.marked || !got.keysAt(h.headSHA()) || !got.historyDecided() ||
			got.rule != AttributionRuleVersion {
			t.Fatalf("#%d after its whole history read = %+v, want it proven with its keys at its head at rule %d", h.number, got, AttributionRuleVersion)
		}
		return fake.newTestClient()
	}
	olderRule := func(t *testing.T, number int) {
		t.Helper()
		if _, err := pool.Exec(ctx, `update pull_request_heads set attribution_rule = 14 where repo = 'acme/widgets' and number = $1`, number); err != nil {
			t.Fatalf("judge #%d by rule 14: %v", number, err)
		}
	}
	envelope := func(h *servedHistory, title string) map[string]string {
		return map[string]string{
			"kind": "pr", "action": "edited", "merged": "false", "state": "open", "repo": deliveryRepo,
			"number": strconv.Itoa(h.number), "title": title, "body": "The work, described at length.",
			"head_ref": "topic", "head_repo": deliveryRepo, "head_sha": h.headSHA(), "base_ref": "main",
			"url": h.url(), "updated_at": start.Add(time.Minute).Format(time.RFC3339),
		}
	}
	edit := func(t *testing.T, client *githubapp.Client, h *servedHistory, title string) (delivery string, from time.Time) {
		t.Helper()
		intake := newIntake(tuningFor(t), nil, pool, nil, client, nil, nil, attributor())
		delivery, from = fmt.Sprintf("the edit of #%d", h.number), time.Now()
		if _, err := intake.recordPullRequestHead(withDeliveryID(ctx, delivery), envelope(h, title), h.number); err != nil {
			t.Fatalf("record the edit of #%d: %v", h.number, err)
		}
		return delivery, from
	}
	refresh := func(t *testing.T, client *githubapp.Client, h *servedHistory, now time.Time) error {
		t.Helper()
		err := attributor().RefreshPullRequestHead(WithReadID(ctx, "the refresh"), pool, client, nil, nil, deliveryRepo, h.number, now)
		return err
	}
	judged := func(t *testing.T, h *servedHistory, credited string, source attributionSource) {
		t.Helper()
		got := readWholeReadRow(t, ctx, pool, h.number)
		if !got.complete || !got.marked || !got.checked || got.issue != credited || got.source != string(source) || !got.keysAt(h.headSHA()) ||
			got.rule != AttributionRuleVersion {
			t.Errorf("#%d = %+v, want it complete, with a fresh marker and its keys, read at rule %d, credited to %s from %s",
				h.number, got, AttributionRuleVersion, credited, source)
		}
		if stamp := readIncompleteStamp(t, ctx, pool, h.number); stamp != (EarlierRead{}) {
			t.Errorf("#%d names the read %+v, want none: the row is complete", h.number, stamp)
		}
		if offered(t, ctx, pool, h.number) {
			t.Errorf("#%d, which its stored keys judged, is offered to the reconcile", h.number)
		}
		if linkReadOwed(t, ctx, pool, deliveryRepo, h.number) {
			t.Errorf("#%d, which its stored keys judged, owes the merge window a read", h.number)
		}
	}
	incomplete := func(t *testing.T, number int, checked bool) {
		t.Helper()
		if got := readWholeReadRow(t, ctx, pool, number); got.complete || got.marked || got.historyDecided() || got.checked != checked || got.issue != issue {
			t.Errorf("#%d = %+v, want it incomplete, credited to %s still, with no marker, not history decided, read %v", number, got, issue, checked)
		}
	}
	stamped := func(t *testing.T, number int, by string, from, to time.Time, cause string) {
		t.Helper()
		stamp := readIncompleteStamp(t, ctx, pool, number)
		if stamp.By != by || stamp.At.Before(from.Truncate(time.Microsecond)) || stamp.At.After(to) || !strings.Contains(stamp.Cause, cause) {
			t.Errorf("#%d names the read %+v, want %q, made from %v to %v, its cause holding %q", number, stamp, by, from, to, cause)
		}
	}

	t.Run("an edit with stored keys of a commit trailer", func(t *testing.T) {
		h := historyWhoseComparisonFails(981, "The work", answerServerError)
		edit(t, served(t, h, trailerKeys), h, "The work")
		judged(t, h, issue, sourceCommitMessage)
	})
	t.Run("a refresh with stored keys of a commit mention, under a title that now names another issue", func(t *testing.T) {
		h := historyWhoseComparisonFails(982, other+" the work", answerServerError)
		if err := refresh(t, served(t, h, mentionKeys), h, time.Now()); err != nil {
			t.Fatalf("refresh #982: %v", err)
		}
		judged(t, h, other, sourceTitleBody)
	})
	t.Run("a refresh GitHub refused for good, with stored keys of a commit trailer", func(t *testing.T) {
		h := historyWhoseComparisonFails(991, "The work", answerValidationFailed)
		if err := refresh(t, served(t, h, trailerKeys), h, time.Now()); err != nil {
			t.Fatalf("refresh #991: %v", err)
		}
		judged(t, h, issue, sourceCommitMessage)
	})
	t.Run("an edit with stored keys of a commit trailer, after a rate limit", func(t *testing.T) {
		h := historyWhoseComparisonFails(983, "The work", answerTokenRateLimited)
		edit(t, served(t, h, trailerKeys), h, "The work")
		judged(t, h, issue, sourceCommitMessage)
	})
	t.Run("a refresh that meets a rate limit returns it and writes nothing", func(t *testing.T) {
		h := historyWhoseComparisonFails(984, "The work", answerTokenRateLimited)
		err := refresh(t, served(t, h, trailerKeys), h, time.Now())
		if _, limited := githubapp.AsRateLimit(err); !limited {
			t.Errorf("the refresh of #984 answered %v, want the rate limit", err)
		}
		if got := readWholeReadRow(t, ctx, pool, 984); !got.complete || !got.marked || !got.keysAt(h.headSHA()) || got.issue != issue {
			t.Errorf("#984 after a rate-limited refresh = %+v, want it as its whole history read left it", got)
		}
	})
	t.Run("no stored keys: an edit over a whole read under an older rule", func(t *testing.T) {
		h := historyWhoseComparisonFails(985, "The work", answerServerError)
		client := served(t, h, trailerKeys)
		olderRule(t, 985)
		delivery, from := edit(t, client, h, "The work")
		incomplete(t, 985, false)
		stamped(t, 985, delivery, from, time.Now(), "500")
		if !offered(t, ctx, pool, 985) {
			t.Error("#985 is not offered to the reconcile, which must read it whole")
		}
	})
	t.Run("no stored keys: a refresh GitHub refused for good", func(t *testing.T) {
		h := historyWhoseComparisonFails(986, "The work", answerValidationFailed)
		client := served(t, h, trailerKeys)
		olderRule(t, 986)
		now := time.Now().UTC().Truncate(time.Microsecond)
		if err := refresh(t, client, h, now); err != nil {
			t.Fatalf("refresh #986: %v", err)
		}
		incomplete(t, 986, true)
		stamped(t, 986, "the refresh", now, now, "422")
		if offered(t, ctx, pool, 986) {
			t.Error("#986, whose history GitHub refused for good, is offered to the reconcile again")
		}
	})
	whileLinked := func(t *testing.T, h *servedHistory, write func() error) {
		t.Helper()
		holder, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		release := sync.OnceFunc(func() { _ = holder.Rollback(context.Background()) })
		t.Cleanup(release)
		if _, err := holder.Exec(ctx, `select from pull_request_heads where repo = 'acme/widgets' and number = $1 for no key update`, h.number); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- write() }()
		storetest.WaitForLockWaiters(t, holder, 1)
		if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, other, h.url()); err != nil {
			t.Fatalf("link %s to #%d while the write waits for the row's lock: %v", other, h.number, err)
		}
		release()
		if err := testwait.Receive(t, "the write once the row's lock is released", done); err != nil {
			t.Fatalf("write #%d: %v", h.number, err)
		}
	}
	editWhileLinked := func(t *testing.T, client *githubapp.Client, h *servedHistory) {
		t.Helper()
		intake := newIntake(tuningFor(t), nil, pool, nil, client, nil, nil, attributor())
		whileLinked(t, h, func() error {
			_, err := intake.recordPullRequestHead(withDeliveryID(ctx, fmt.Sprintf("the edit of #%d", h.number)), envelope(h, "The work"), h.number)
			return err
		})
	}
	t.Run("an edit whose stand-in's recheck a link overtook", func(t *testing.T) {
		h := historyWhoseComparisonFails(987, "The work", answerServerError)
		editWhileLinked(t, served(t, h, trailerKeys), h)
		incomplete(t, 987, false)
		if !linkReadOwed(t, ctx, pool, deliveryRepo, 987) {
			t.Error("#987, whose recheck a link overtook, owes the merge window no read")
		}
	})
	t.Run("an edit whose recheck a link overtook", func(t *testing.T) {
		h := &servedHistory{repo: deliveryRepo, number: 989, base: fmt.Sprintf("%08x%032x", 989, 0), title: "The work", branch: "topic",
			history: historyOfLength(989, 300, func(i int) string { return fmt.Sprintf("step %d", i) })}
		editWhileLinked(t, served(t, h, trailerKeys), h)
		incomplete(t, 989, false)
		if !offered(t, ctx, pool, 989) {
			t.Error("#989 is not offered to the reconcile, which must read it again")
		}
		if !linkReadOwed(t, ctx, pool, deliveryRepo, 989) {
			t.Error("#989, whose recheck a link overtook, owes the merge window no read")
		}
	})
	t.Run("a refresh whose stand-in's recheck a link overtook", func(t *testing.T) {
		h := historyWhoseComparisonFails(990, "The work", answerServerError)
		client := served(t, h, trailerKeys)
		whileLinked(t, h, func() error { return refresh(t, client, h, time.Now()) })
		if got := readWholeReadRow(t, ctx, pool, 990); !got.complete || !got.marked || got.checked || got.issue != issue ||
			got.source != string(sourceCommitMessage) {
			t.Errorf("#990 = %+v, want it as the write stored it, complete with a fresh marker, credited to %s from its stored keys, and unread", got, issue)
		}
		if !offered(t, ctx, pool, 990) {
			t.Error("#990 is not offered to the reconcile, which must read it again")
		}
		if !linkReadOwed(t, ctx, pool, deliveryRepo, 990) {
			t.Error("#990, whose recheck a link overtook, owes the merge window no read")
		}
	})
}

// Both refreshes keep the stored whole history's credit when GitHub fails to compare it again.
// The standalone read and the stored writer's answer agree. Only the writer updates the row.
func TestAWriterRefreshStoresTheProofFromTheStoredKeys(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 945)
	h := historyWhoseComparisonFails(988, "The work", answerServerError)
	fake := newFakeGitHub(t)
	serveHistory(t, fake, h)
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	keys := &commitKeys{trailers: []string{issue}, mentions: []string{issue}}
	if err := UpsertPullRequestHead(ctx, pool, nil, historyWrite(988, &issue, sourceCommitMessage, h.headSHA(), "main", start, keys, true)); err != nil {
		t.Fatalf("store the whole history read of #988: %v", err)
	}
	client := fake.newTestClient()
	attributor := NewAttributor().WithMergeWindow([]string{deliveryRepo})
	now := time.Now().UTC().Truncate(time.Microsecond)
	read, err := attributor.ReadPullRequestHead(ctx, pool, client, &CommitMessageReads{}, deliveryRepo, 988, now, HeadAnswers{})
	if err != nil || len(read.Heads) != 1 {
		t.Fatalf("the read-only refresh of #988 = %+v, %v; want its one head", read, err)
	}
	if answer := read.Heads[0]; !answer.AttributionComplete || answer.CheckedAt == nil || creditedTo(answer.IssueKey) != issue ||
		answer.AttributionSource != string(sourceCommitMessage) {
		t.Errorf("the read-only refresh answers #988 as %+v, want it complete and read, credited to %s from its stored keys' trailer", answer, issue)
	}
	var answers HeadAnswers
	answers.Add(read)
	laid, err := attributor.HeadsAttributedTo(ctx, pool, issue, answers, nil, nil)
	if err != nil {
		t.Fatalf("the read-only read of %s's heads: %v", issue, err)
	}
	refreshed, err := attributor.RefreshPullRequestHeadFact(ctx, pool, client, nil, nil, deliveryRepo, 988, now)
	if err != nil {
		t.Fatalf("the writer's refresh of #988: %v", err)
	}
	var failed *githubapp.StatusError
	if outcome := refreshed.HistoryRead(); outcome.Repo != deliveryRepo || !errors.As(outcome.Err, &failed) || failed.Status != http.StatusInternalServerError {
		t.Errorf("the writer's refresh records history from %q with error %v, want %s and HTTP 500 even though stored keys proved the attribution", outcome.Repo, outcome.Err, deliveryRepo)
	}
	if got := readWholeReadRow(t, ctx, pool, 988); !got.complete || !got.marked || !got.checked || got.issue != issue ||
		got.source != string(sourceCommitMessage) {
		t.Errorf("the writer's refresh stores #988 as %+v, want it complete, with a marker, read and credited to %s from its stored keys' trailer", got, issue)
	}
	if linkReadOwed(t, ctx, pool, deliveryRepo, 988) {
		t.Error("the writer's refresh of #988, which its stored keys judged, owes the merge window a read")
	}
	stored, err := attributor.HeadsAttributedTo(ctx, pool, issue, HeadAnswers{}, nil, nil)
	if err != nil || len(stored) != 1 || stored[0].Number != 988 || !stored[0].Proven || stored[0].Refused ||
		stored[0].CheckedAt == nil || !stored[0].CheckedAt.Equal(now) {
		t.Fatalf("read the stored heads of %s: %+v, %v; want #988 proven and checked at %s", issue, stored, err, now)
	}
	if got, want := describeAttributedHeads(laid), describeAttributedHeads(stored); got != want {
		t.Errorf("the read-only read lays %s's heads as %s, want the writer's %s", issue, got, want)
	}
}

// TestACutBodyOverAHistoryDecidedRowLeavesItIncomplete: an `edited` envelope of a head in the pull
// request's own repository, at the head and base a whole history read decided a row's credit at,
// whose body the listener cut, leaves the row incomplete, with no marker, not history decided,
// stamped with the cut and unread: a body trailer past the cut
// outranks the commit trailer that decided the stored credit (a fork's cut body stays complete:
// TestACutEnvelopeOfAForksPullRequestIsComplete). So does an envelope that names no head repository.
// The control is GitHub's answer that names none, a deleted fork's, which every source of the pull
// request decides: the refresh stores it complete and read.
func TestACutBodyOverAHistoryDecidedRowLeavesItIncomplete(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 963)
	const head = "9710000000000000000000000000000000000000"
	start := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	edited := start.Add(time.Minute)
	keys := &commitKeys{trailers: []string{issue}, mentions: []string{issue}}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("#%s's commit messages were paged; it reads none", r.PathValue("number"))
		mustEncode(t, w, []any{})
	})
	fake.handle("GET /repos/acme/widgets/pulls/973", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{
			"number": 973, "title": "The work", "body": "The work, described at length.", "html_url": "https://github.com/acme/widgets/pull/973",
			"state": "open", "merged": false, "updated_at": edited.Format(time.RFC3339), "commits": 3,
			"head": map[string]any{"ref": "topic", "sha": head, "repo": nil},
			"base": map[string]any{"ref": "main", "sha": fmt.Sprintf("%040x", 973), "repo": map[string]any{"full_name": "acme/widgets"}},
		})
	})
	client := fake.newTestClient()
	intake := newIntake(tuningFor(t), nil, pool, nil, client, nil, nil, NewAttributor())
	proven := func(t *testing.T, number int) {
		t.Helper()
		if err := UpsertPullRequestHead(ctx, pool, nil, historyWrite(number, &issue, sourceCommitMessage, head, "main", start, keys, true)); err != nil {
			t.Fatalf("the whole history read of #%d: %v", number, err)
		}
		if got := readWholeReadRow(t, ctx, pool, number); !got.complete || !got.marked || !got.keysAt(head) || !got.historyDecided() {
			t.Fatalf("#%d after its whole history read = %+v, want it proven, with its keys at its head", number, got)
		}
	}
	for _, row := range []struct {
		name   string
		number int
		edit   map[string]string
		cause  error
	}{
		{"a cut body", 971, map[string]string{"body_truncated": "true"}, errEnvelopeBodyCut},
		{"an envelope that names no head repository", 972, map[string]string{"head_repo": ""}, errNoHeadRepository},
	} {
		t.Run(row.name, func(t *testing.T) {
			proven(t, row.number)
			payload := map[string]string{
				"kind": "pr", "action": "edited", "merged": "false", "state": "open", "repo": "acme/widgets",
				"number": strconv.Itoa(row.number), "title": "The work", "body": "The work, described at length.",
				"head_ref": "topic", "head_repo": "acme/widgets", "head_sha": head, "base_ref": "main",
				"url": "https://github.com/acme/widgets/pull/" + strconv.Itoa(row.number), "updated_at": edited.Format(time.RFC3339),
			}
			for field, value := range row.edit {
				payload[field] = value
			}
			delivery := fmt.Sprintf("the edit of #%d", row.number)
			from := time.Now()
			if _, err := intake.recordPullRequestHead(withDeliveryID(ctx, delivery), payload, row.number); err != nil {
				t.Fatalf("record the edit of #%d: %v", row.number, err)
			}
			got := readWholeReadRow(t, ctx, pool, row.number)
			if got.complete || got.marked || got.historyDecided() || got.checked || got.issue != issue {
				t.Errorf("#%d after the edit = %+v, want it incomplete, credited to %s still, with no marker, not history decided and unread",
					row.number, got, issue)
			}
			stamp := readIncompleteStamp(t, ctx, pool, row.number)
			if stamp.By != delivery || stamp.Cause != row.cause.Error() ||
				stamp.At.Before(from.Truncate(time.Microsecond)) || stamp.At.After(time.Now()) {
				t.Errorf("#%d names the read %+v, want %q, made from %v, for %q", row.number, stamp, delivery, from, row.cause)
			}
			if !offered(t, ctx, pool, row.number) {
				t.Errorf("#%d after the edit is not offered to the reconcile, which must read it whole", row.number)
			}
		})
	}
	t.Run("control: GitHub's answer that names no head repository, a deleted fork's", func(t *testing.T) {
		proven(t, 973)
		if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, nil, nil, deliveryRepo, 973, time.Now()); err != nil {
			t.Fatalf("refresh #973: %v", err)
		}
		if got := readWholeReadRow(t, ctx, pool, 973); !got.complete || !got.marked || !got.checked || got.issue != "" || got.source != string(sourceNone) {
			t.Errorf("#973 after the refresh = %+v, want it complete, with a fresh marker, read and credited to nobody", got)
		}
		if stamp := readIncompleteStamp(t, ctx, pool, 973); stamp != (EarlierRead{}) {
			t.Errorf("#973 names the read %+v, want none: the row is complete", stamp)
		}
	})
}

// TestAnEnvelopesFirstCompleteWriteIsNotOfferedAgain: an envelope that completes the attribution of
// a pull request Dispatch holds no row of, by a source a history could outrank (a body trailer,
// read with no history), stores it complete and proven at this build's rule, so the reconcile does
// not read the pull request again: with the event time an envelope carries, and with none, as a
// publisher before that field sends. The row the write locks before it judges the attribution again
// (insertHeadForAttribution) is no complete write of the release before for the whole-read trigger
// to take trust from, and the event's write, no newer than that row, keeps its rule.
func TestAnEnvelopesFirstCompleteWriteIsNotOfferedAgain(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 761)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		t.Error("an envelope whose body trailer names a held issue paged its commits; no history outranks that trailer")
		mustEncode(t, w, []any{})
	})
	intake := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), nil, nil, NewAttributor())
	for number, updated := range map[int]string{761: "2026-02-04T00:00:00Z", 762: ""} {
		if _, err := intake.recordPullRequestHead(ctx, map[string]string{
			"kind": "pr", "action": "opened", "merged": "false", "repo": "acme/widgets", "number": strconv.Itoa(number),
			"title": "The work", "body": "Dispatch: " + issue, "head_ref": "topic", "head_repo": "acme/widgets",
			"head_sha": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "base_ref": "main",
			"base_sha": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			"url":      "https://github.com/acme/widgets/pull/" + strconv.Itoa(number), "updated_at": updated,
		}, number); err != nil {
			t.Fatalf("record #%d's head: %v", number, err)
		}
		row := readWholeReadRow(t, ctx, pool, number)
		if row.issue != issue || !row.complete || !row.marked || !row.checked || row.rule != AttributionRuleVersion {
			t.Errorf("#%d (updated_at %q) = %+v, want %s complete, with the marker, read at rule %d", number, updated, row, issue, AttributionRuleVersion)
		}
		if offered(t, ctx, pool, number) {
			t.Errorf("the reconcile offers #%d (updated_at %q) again, whose envelope proved its credit", number, updated)
		}
	}
}

// TestTheReconcileReachesEveryUnprovenRow: every open or merged row 20261230052446 leaves unproven,
// an at-risk source and no marker, complete before it or not, a merged parent row read and stamped
// before it among them, is listed by ListStalePullRequestHeads, by its unread arm or its rule arm,
// over as many passes as RejudgedHeadsPerPass takes, and each pass's head refresh reads each listed
// row. The rule arm offers the incomplete rows first; it offers no row of a safe source that rule
// 16, 18 or 20 judged, and no closed row. GitHub answers each pull request of acme/widgets not found,
// so the refresh stamps it read; it answers the parent's pull request only to the fork's installation
// token, and with its whole history, so the refresh proves the parent row and keeps its read_via.
func TestTheReconcileReachesEveryUnprovenRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openBeforeTheWholeCommitList(t, ctx)
	pool := database.Pool
	seedProjectRepository(t, ctx, pool, "ACME", "Acme", forkRepo)
	if _, err := pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('ACME-1', 'ACME', 1, 'One', '{"kind":"user","id":"alice"}', 'U1');
	`); err != nil {
		t.Fatalf("seed the issue: %v", err)
	}
	type seeded struct {
		state, source     string
		complete, checked bool
		rule, count       int
		unproven          bool
	}
	number := 1000
	unproven, kept := map[int]bool{}, map[int]bool{}
	for _, rows := range []seeded{
		{"open", "title_body", true, true, 14, 30, true},
		{"merged", "commit_message", true, true, 14, 30, true},
		{"open", "title_body", false, true, 14, 5, true},
		{"merged", "none", false, true, 12, 5, true},
		{"open", "title_body", true, false, 14, 5, true},
		{"merged", "commit_message", false, false, 14, 5, true},
		{"open", "branch", true, true, 16, 5, false},
		{"merged", "external_link", true, true, 18, 5, false},
		{"merged", "external_link", true, true, releaseBeforeRule, 5, false},
		{"closed", "title_body", true, true, 14, 5, false},
	} {
		for range rows.count {
			number++
			var checked *time.Time
			if rows.checked {
				at := time.Now().Add(-time.Duration(number) * time.Second)
				checked = &at
			}
			if _, err := pool.Exec(ctx, `
				insert into pull_request_heads (repo, number, head_sha, base_ref, state, issue_key, attribution_source,
					event_at, checked_at, attribution_rule, attribution_complete, pull_repository_id, pull_request_id)
				values ('acme/widgets', $1, $2, 'main', $3, 'ACME-1', $4, now(), $5, $6, $7, 31, $1::integer)
			`, number, fmt.Sprintf("h%d", number), rows.state, rows.source, checked, rows.rule, rows.complete); err != nil {
				t.Fatalf("seed #%d: %v", number, err)
			}
			if rows.unproven {
				unproven[number] = true
			} else {
				kept[number] = true
			}
		}
	}
	older := map[int]bool{}
	for range 5 {
		number++
		if _, err := pool.Exec(ctx, `
			insert into pull_request_heads (repo, number, head_sha, base_ref, state, issue_key, attribution_source,
				event_at, checked_at, attribution_rule)
			values ('acme/widgets', $1, $2, 'main', 'open', 'ACME-1', 'branch', now(), now() - interval '2 days', 12)
		`, number, fmt.Sprintf("h%d", number)); err != nil {
			t.Fatalf("seed #%d: %v", number, err)
		}
		older[number] = true
	}
	const (
		parentNumber = 77
		parentHead   = "7777777777777777777777777777777777777701"
		parentMerge  = "7777777777777777777777777777777777777702"
	)
	if _, err := pool.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
			title, url, read_via, event_at, checked_at, attribution_rule, attribution_complete, merge_commit_sha, merged_at)
		values ($1, $2, $3, 'fix', 'main', 'merged', 'ACME-1', 'commit_message', 'Tidy the popup', $4, $5,
			'2026-12-11T08:00:00Z', now() - interval '3 days', 16, true, $6, '2026-12-11T08:00:00Z')
	`, parentRepo, parentNumber, parentHead, parentURL(parentNumber), forkRepo, parentMerge); err != nil {
		t.Fatalf("seed (%s, %d): %v", parentRepo, parentNumber, err)
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		update pull_request_heads set read_inputs_digest = '', base_sha_head = head_sha,
			base_sha_ref = base_ref, base_sha_event_at = event_at
		where attribution_source = 'branch' and attribution_rule = $1
	`, AttributionRuleVersion); err != nil {
		t.Fatalf("record the safe branch rows' prior input and base observation: %v", err)
	}

	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	serveForkOf(t, fake, forkRepo, parentRepo)
	merged := parentPullJSON(parentNumber, "Tidy the popup", "fix", parentHead, "closed")
	merged["merged"], merged["merged_at"], merged["merge_commit_sha"] = true, "2026-12-11T09:00:00Z", parentMerge
	merged["updated_at"] = "2026-12-11T09:00:00Z"
	reads := &parentReads{}
	servePulls(t, fake, reads, map[string]map[string]any{fmt.Sprintf("%s#%d", parentRepo, parentNumber): merged})
	fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d/commits", parentRepo, parentNumber), func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, commitsJSON([]githubapp.Commit{{SHA: parentHead, Message: "fix: the popup\n\nDispatch: ACME-1"}}))
	})
	fake.handle("GET /repos/acme/widgets/pulls/{number}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	reconcile := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
	reconcile.log = silentLog

	listed, parentListed := map[int]bool{}, false
	now := time.Now()
	for pass := 1; ; pass++ {
		if pass > 10 {
			t.Fatalf("the reconcile still lists rows after %d passes", pass-1)
		}
		heads, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
		if err != nil {
			t.Fatal(err)
		}
		if len(heads) == 0 {
			break
		}
		for index, head := range heads {
			if head.Repo == parentRepo && head.Number == parentNumber {
				parentListed = true
				continue
			}
			if pass == 1 && older[head.Number] {
				t.Errorf("the first pass offers #%d, a complete row of a safe source, at place %d, before an incomplete row", head.Number, index)
			}
			listed[head.Number] = true
		}
		if err := reconcile.reconcilePullRequestHeads(ctx, now); err != nil {
			t.Fatalf("pass %d's head refresh: %v", pass, err)
		}
	}
	if !parentListed {
		t.Errorf("(%s, %d), a merged parent row unproven after the migration, is never listed for the reconcile's refresh", parentRepo, parentNumber)
	}
	if got := reads.of(fmt.Sprintf("%s#%d", parentRepo, parentNumber)); len(got) != 1 || got[0] != fake.installID {
		t.Errorf("the head refresh read %s#%d with the installations %v, want once with the fork's, %d", parentRepo, parentNumber, got, fake.installID)
	}
	var parent struct {
		readVia                   *string
		issue, source             string
		complete, marked, checked bool
		rule                      int
	}
	if err := pool.QueryRow(ctx, `
		select read_via, coalesce(issue_key, ''), attribution_source,
			attribution_complete, attribution_whole_read_at is not null, checked_at is not null, attribution_rule
		from pull_request_heads where repo = $1 and number = $2
	`, parentRepo, parentNumber).Scan(&parent.readVia, &parent.issue, &parent.source, &parent.complete, &parent.marked, &parent.checked, &parent.rule); err != nil {
		t.Fatalf("read (%s, %d): %v", parentRepo, parentNumber, err)
	}
	if parent.readVia == nil || *parent.readVia != forkRepo || parent.issue != "ACME-1" || parent.source != string(sourceCommitMessage) ||
		!parent.complete || !parent.marked || !parent.checked || parent.rule != AttributionRuleVersion {
		t.Errorf("(%s, %d) after the passes = %+v, want ACME-1 credited by the commit trailer, read via %s, complete with its marker, read at rule %d",
			parentRepo, parentNumber, parent, forkRepo, AttributionRuleVersion)
	}
	for number := range unproven {
		if !listed[number] {
			t.Errorf("#%d, unproven after the migration, is never listed for the reconcile's refresh", number)
		}
	}
	for number := range kept {
		if listed[number] {
			t.Errorf("#%d, a row the migration leaves proven or closed, is listed for the reconcile's refresh", number)
		}
	}
	for number := range older {
		if !listed[number] {
			t.Errorf("#%d, a safe row an older rule judged, is never listed", number)
		}
	}
}

// TestTheReleaseBeforesRuleArmOffersNoRowThisBuildsTriggerCapped: the release before must not feed
// the trigger its own incomplete writes every pass, so its rule arm, its SQL frozen here
// (releaseBeforeRuleArm) so a change to this build's query cannot hide that loop, offers no row
// this build's whole-read trigger left unproven, and this build's ListStalePullRequestHeads offers
// each. The control stores the same rows on a database whose trigger caps the rule at 18, below the
// release before's rule: that release's rule arm then offers each row the trigger capped.
func TestTheReleaseBeforesRuleArmOffersNoRowThisBuildsTriggerCapped(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	offeredBefore := storeRowsTheWholeReadTriggerCaps(t, ctx, pool)
	for _, number := range []int{933, 934, 935, 936} {
		if offeredBefore[number] {
			t.Errorf("the release before's rule arm at rule %d offers #%d (%+v), which this build's trigger left unproven",
				releaseBeforeRule, number, readWholeReadRow(t, ctx, pool, number))
		}
		if !offered(t, ctx, pool, number) {
			t.Errorf("this build's ListStalePullRequestHeads does not offer #%d, which its trigger left unproven", number)
		}
	}

	const lowerCap = 18
	lowered, ctx := deliveryTestPool(t)
	capTheWholeReadRule(t, ctx, lowered, lowerCap)
	offeredBefore = storeRowsTheWholeReadTriggerCaps(t, ctx, lowered)
	for _, number := range []int{933, 934, 936} {
		if got := readWholeReadRow(t, ctx, lowered, number); got.rule != lowerCap || !offeredBefore[number] {
			t.Errorf("control: under a trigger that caps the rule at %d, #%d = %+v and the release before's rule arm offers it %v; "+
				"want it at rule %d and offered", lowerCap, number, got, offeredBefore[number], lowerCap)
		}
	}
}

// TestTheCandidateProvesCheckedLegacyHeads covers the candidate's rule arm. A complete
// GitHub answer proves each open or merged rule-20 head and ends its offer.
func TestTheCandidateProvesCheckedLegacyHeads(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"open", "merged"} {
		t.Run(state, func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			const number = 73
			issue := seedGadgetsIssue(t, ctx, pool, 48)
			if _, err := pool.Exec(ctx, `
				insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key,
					attribution_source, checked_at, attribution_rule, attribution_complete, pull_repository_id, pull_request_id)
				values ($1, $2, $3, 'topic', 'main', $4, $5, 'commit_message', now(), $6, false, $7, $8)
			`, gadgetsRepo, number, firstSourceHead(number), state, issue, releaseBeforeRule,
				testRepositoryID(gadgetsRepo), testPullRequestID(gadgetsRepo, number)); err != nil {
				t.Fatalf("seed a checked rule-%d %s head: %v", releaseBeforeRule, state, err)
			}
			if !offeredIn(t, ctx, pool, gadgetsRepo, number) {
				t.Fatalf("the candidate did not offer the checked rule-%d %s head", releaseBeforeRule, state)
			}

			pull := firstSourcePull{title: "Work", branch: "topic", commits: []string{"A real change\n\nDispatch: " + issue}, merged: state == "merged"}
			answer := firstSourcePullJSON(number, pull)
			answer["base"].(map[string]any)["sha"] = fmt.Sprintf("%040x", number)
			var historyReads atomic.Int32
			fake := newFakeGitHub(t)
			path := fmt.Sprintf("GET /repos/%s/pulls/%d", gadgetsRepo, number)
			fake.handle(path, func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, answer)
			})
			fake.handle(path+"/commits", func(w http.ResponseWriter, _ *http.Request) {
				historyReads.Add(1)
				mustEncode(t, w, firstSourceCommitsJSON(number, pull))
			})
			if err := NewAttributor().RefreshPullRequestHead(ctx, pool, fake.newTestClient(), nil, nil, gadgetsRepo, number, time.Now()); err != nil {
				t.Fatalf("refresh the checked legacy head: %v", err)
			}
			var rule int
			var complete, marked, checked bool
			var credit, source string
			if err := pool.QueryRow(ctx, `
				select attribution_rule, attribution_complete, attribution_whole_read_at is not null,
					checked_at is not null, coalesce(issue_key, ''), attribution_source
				from pull_request_heads where repo = $1 and number = $2`, gadgetsRepo, number).
				Scan(&rule, &complete, &marked, &checked, &credit, &source); err != nil {
				t.Fatal(err)
			}
			if rule != AttributionRuleVersion || !complete || !marked || !checked || credit != issue || source != string(sourceCommitMessage) || historyReads.Load() != 1 {
				t.Errorf("rule %d, complete %t, marked %t, checked %t, credit %q, source %q, history reads %d; want a checked rule-%d proof of %s from one commit-list read",
					rule, complete, marked, checked, credit, source, historyReads.Load(), AttributionRuleVersion, issue)
			}
			if offeredIn(t, ctx, pool, gadgetsRepo, number) {
				t.Error("the candidate offered the same head after proving its credit")
			}
		})
	}
}

func storeRowsTheWholeReadTriggerCaps(t *testing.T, ctx context.Context, pool *store.Pool) map[int]bool {
	t.Helper()
	issue := seedHeadIssue(t, ctx, pool, 931)
	other := seedHeadIssue(t, ctx, pool, 932)
	start := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	keys := &commitKeys{trailers: []string{issue}, mentions: []string{issue}}
	write := func(why string, head PullRequestHead) {
		t.Helper()
		if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
			t.Fatalf("%s: %v", why, err)
		}
	}
	exec := func(why, statement string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", why, err)
		}
	}

	writeHeadAsTheReleaseBefore(t, ctx, pool, "the release before writes #933", historyWrite(933, &issue, sourceTitleBody, "h933", "main", start, nil, false))
	write("this build proves #934", historyWrite(934, &issue, sourceCommitMessage, "h934", "main", start, keys, true))
	writeHeadAsTheReleaseBefore(t, ctx, pool, "the release before credits #934 from a cut list",
		historyWrite(934, &other, sourceCommitMessage, "h934", "main", start.Add(time.Minute), nil, false))
	writeHeadAsTheReleaseBefore(t, ctx, pool, "the release before writes #935", historyWrite(935, &issue, sourceTitleBody, "h935", "main", start, nil, false))
	exec("the release before stamps #935", releaseBeforeStamp, "acme/widgets", 935, start.Add(2*time.Minute), releaseBeforeRule)
	write("this build proves #936", historyWrite(936, &issue, sourceCommitMessage, "h936", "main", start, keys, true))
	exec("take #936's marker with the trigger off", `alter table pull_request_heads disable trigger pull_request_heads_whole_read`)
	exec("take #936's marker with the trigger off", `update pull_request_heads set attribution_whole_read_at = null where repo = 'acme/widgets' and number = 936`)
	exec("take #936's marker with the trigger off", `alter table pull_request_heads enable trigger pull_request_heads_whole_read`)
	if err := MarkPullRequestHeadChecked(ctx, pool, "acme/widgets", 936, 0, start.Add(2*time.Minute)); err != nil {
		t.Fatalf("this build stamps #936: %v", err)
	}
	write("this build credits #937 by its branch", historyWrite(937, &issue, sourceBranch, "h937", "main", start, nil, false))
	exec("judge #937 by rule 12", `update pull_request_heads set attribution_rule = 12 where repo = 'acme/widgets' and number = 937`)
	for _, number := range []int{933, 934, 935, 936} {
		if got := readWholeReadRow(t, ctx, pool, number); got.complete || got.marked || !got.checked {
			t.Fatalf("premise: #%d = %+v, want it incomplete with no marker and read", number, got)
		}
	}

	rows, err := pool.Query(ctx, releaseBeforeRuleArm, releaseBeforeRule, RejudgedHeadsPerPass)
	if err != nil {
		t.Fatalf("the release before's rule arm: %v", err)
	}
	offeredBefore := map[int]bool{}
	var repo string
	var number int
	if _, err := pgx.ForEachRow(rows, []any{&repo, &number}, func() error {
		offeredBefore[number] = repo == "acme/widgets"
		return nil
	}); err != nil {
		t.Fatalf("the release before's rule arm: %v", err)
	}
	if !offeredBefore[937] {
		t.Fatalf("control: the release before's rule arm offers %v, not #937, which rule 12 judged", offeredBefore)
	}
	return offeredBefore
}

func capTheWholeReadRule(t *testing.T, ctx context.Context, pool *store.Pool, rule int) {
	t.Helper()
	var definition string
	if err := pool.QueryRow(ctx, `select pg_get_functiondef('pull_request_heads_whole_read()'::regprocedure)`).Scan(&definition); err != nil {
		t.Fatalf("read the whole-read trigger function: %v", err)
	}
	capped := regexp.MustCompile(`least\(new\.attribution_rule, \d+\)`)
	if n := len(capped.FindAllStringIndex(definition, -1)); n != 1 {
		t.Fatalf("the whole-read trigger function caps the rule %d times, want once:\n%s", n, definition)
	}
	if _, err := pool.Exec(ctx, capped.ReplaceAllLiteralString(definition, fmt.Sprintf("least(new.attribution_rule, %d)", rule))); err != nil {
		t.Fatalf("replace the whole-read trigger function with one that caps the rule at %d: %v", rule, err)
	}
}

// A stamped merged parent starts in the head pass, then transient history failure transfers
// its retries to the parent's unread pass. Neither transition may strand it or read it twice.
func TestAReadThatLeavesAMergedParentRowUnprovenLeavesItOffered(t *testing.T) {
	t.Parallel()
	const (
		number     = 68
		head       = "6868686868686868686868686868686868686801"
		merge      = "6868686868686868686868686868686868686802"
		theHistory = "its history"
		thePull    = "its pull request"
	)
	for _, tc := range []struct {
		name       string
		state      string
		stamped    bool
		failing    string
		wantUnread bool
	}{
		{"a merged row a read stamped, its history unanswered", "merged", true, theHistory, true},
		{"a merged row a read stamped, its pull request unread", "merged", true, thePull, false},
		{"a merged row no read stamped, its history unanswered", "merged", false, theHistory, true},
		{"a merged row no read stamped, its pull request unread", "merged", false, thePull, true},
		{"an open row due its read, its history unanswered", "open", true, theHistory, false},
		{"an open row due its read, its pull request unread", "open", true, thePull, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, number)
			var checked *time.Time
			if tc.stamped {
				at := time.Now().Add(-3 * time.Hour).Truncate(time.Microsecond)
				checked = &at
			}
			mergeCommit, mergedAt := "", (*string)(nil)
			if tc.state == "merged" {
				at := "2026-12-11T08:00:00Z"
				mergeCommit, mergedAt = merge, &at
			}
			if _, err := pool.Exec(ctx, `
				insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
					title, url, read_via, event_at, checked_at, attribution_rule, attribution_complete, merge_commit_sha, merged_at)
				values ($1, $2, $3, 'fix', 'main', $4, $5, 'commit_message', 'Tidy the popup', $6, $7,
					'2026-12-11T08:00:00Z', $8, 16, true, $9, $10::timestamptz)
			`, parentRepo, number, head, tc.state, issue, parentURL(number), forkRepo, checked, mergeCommit, mergedAt); err != nil {
				t.Fatalf("store (%s, %d): %v", parentRepo, number, err)
			}
			if row, _ := readParentRow(t, ctx, pool, parentRepo, number); row.complete {
				t.Fatalf("premise: (%s, %d) = %+v, want the trigger to store it incomplete", parentRepo, number, row)
			}

			fake := newFakeGitHub(t)
			fake.answerInstallation(parentRepo, http.StatusNotFound)
			serveForkOf(t, fake, forkRepo, parentRepo)
			pull := parentPullJSON(number, "Tidy the popup", "fix", head, tc.state)
			if tc.state == "merged" {
				pull["state"], pull["merged"], pull["merged_at"], pull["merge_commit_sha"] = "closed", true, "2026-12-11T09:00:00Z", merge
			}
			pull["updated_at"] = "2026-12-11T09:00:00Z"
			var answered atomic.Bool
			reads := &parentReads{}
			fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d", parentRepo, number), func(w http.ResponseWriter, r *http.Request) {
				reads.add(parentRepo, installationIDFromToken(r))
				if tc.failing == thePull && !answered.Load() {
					w.WriteHeader(http.StatusInternalServerError)
					fmt.Fprint(w, `{"message":"Server Error"}`)
					return
				}
				mustEncode(t, w, pull)
			})
			fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d/commits", parentRepo, number), func(w http.ResponseWriter, _ *http.Request) {
				if tc.failing == theHistory && !answered.Load() {
					w.WriteHeader(http.StatusBadGateway)
					fmt.Fprint(w, `{"message":"Server Error"}`)
					return
				}
				mustEncode(t, w, commitsJSON([]githubapp.Commit{{SHA: head, Message: "fix: the popup\n\nDispatch: " + issue}}))
			})
			reconcile := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
			reconcile.log = silentLog

			before := time.Now().Truncate(time.Microsecond)
			reconcile.runOnce(ctx)
			after := time.Now()
			if got := reads.of(parentRepo); len(got) != 1 || got[0] != fake.installID {
				t.Fatalf("the pass read the pull request with the installations %v, want once with the fork's, %d", got, fake.installID)
			}
			row, _ := readParentRow(t, ctx, pool, parentRepo, number)
			if row.complete || row.readViaText() != forkRepo {
				t.Fatalf("(%s, %d) after the pass = %+v, want it incomplete, read via %s", parentRepo, number, row, forkRepo)
			}
			due := func(at time.Time) bool {
				t.Helper()
				heads, err := listDueParentPullRequests(ctx, pool, at.Add(-ParentPullRequestReadEvery), ParentPullRequestBatch)
				if err != nil {
					t.Fatalf("list the parent pull requests due a read: %v", err)
				}
				return slices.ContainsFunc(heads, func(listed PullRequestHead) bool { return listed.Number == number })
			}
			switch {
			case tc.state == "open":
				if row.checkedAt == nil || row.checkedAt.Before(before) || row.checkedAt.After(after) {
					t.Errorf("(%s, %d) after the pass = %+v, want it stamped read by the pass, between %s and %s", parentRepo, number, row, before, after)
				}
				if due(after) || !due(after.Add(ParentPullRequestReadEvery+time.Minute)) {
					t.Errorf("(%s, %d) is due at once %v and an hour on %v, want only an hour on",
						parentRepo, number, due(after), due(after.Add(ParentPullRequestReadEvery+time.Minute)))
				}
				return
			case tc.wantUnread:
				if row.checkedAt != nil || !due(after) {
					t.Errorf("(%s, %d) after the pass = %+v, due %v, want it unread and due the parent pull requests step", parentRepo, number, row, due(after))
				}
			default:
				if row.checkedAt == nil || !row.checkedAt.Equal(*checked) {
					t.Errorf("(%s, %d) after the pass = %+v, want it read at %s still", parentRepo, number, row, checked)
				}
				stale, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
				if err != nil {
					t.Fatalf("list the stale heads: %v", err)
				}
				if !slices.ContainsFunc(stale, func(offer PullRequestHead) bool { return offer.Repo == parentRepo && offer.Number == number }) {
					t.Errorf("(%s, %d) after the pass = %+v, want the head refresh offered it again", parentRepo, number, row)
				}
			}

			answered.Store(true)
			reconcile.runOnce(ctx)
			if got := reads.of(parentRepo); len(got) != 2 || got[1] != fake.installID {
				t.Errorf("after a later pass the pull request was read with the installations %v, want twice with the fork's, %d", got, fake.installID)
			}
			if row, _ := readParentRow(t, ctx, pool, parentRepo, number); !row.complete || row.checkedAt == nil ||
				creditedTo(row.issueKey) != issue || row.readViaText() != forkRepo {
				t.Errorf("(%s, %d) after a later pass = %+v, want it complete, read and credited to %s, read via %s",
					parentRepo, number, row, issue, forkRepo)
			}
		})
	}
}

func TestAnOpenParentsTransientHistoryMarkerSurvivesFailureNotesAndClearsOnAnswers(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"whole history", "history refused", "pull request refused"} {
		t.Run(outcome, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 69)
			const number = 69
			const headSHA = "6969696969696969696969696969696969696901"
			now := time.Now().UTC().Truncate(time.Microsecond)
			checked := now.Add(-2 * ParentPullRequestReadEvery)
			if _, err := pool.Exec(ctx, `
				insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
					title, url, read_via, event_at, checked_at, attribution_rule, attribution_complete)
				values ($1, $2, $3, 'fix', 'main', 'open', $4, 'commit_message', 'Tidy the popup', $5, $6,
					'2026-12-10T05:13:17Z', $7, $8, false)`,
				parentRepo, number, headSHA, issue, parentURL(number), forkRepo, checked, AttributionRuleVersion); err != nil {
				t.Fatalf("store the incomplete parent: %v", err)
			}
			fake := newFakeGitHub(t)
			var stage atomic.Int32
			fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d", parentRepo, number), func(w http.ResponseWriter, _ *http.Request) {
				if stage.Load() > 0 && outcome == "pull request refused" {
					w.WriteHeader(http.StatusNotFound)
					fmt.Fprint(w, `{"message":"Not Found"}`)
					return
				}
				mustEncode(t, w, parentPullJSON(number, "Tidy the popup", "fix", headSHA, "open"))
			})
			fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d/commits", parentRepo, number), func(w http.ResponseWriter, _ *http.Request) {
				switch {
				case stage.Load() == 0:
					w.WriteHeader(http.StatusBadGateway)
					fmt.Fprint(w, `{"message":"Bad Gateway"}`)
				case outcome == "history refused":
					w.WriteHeader(http.StatusNotFound)
					fmt.Fprint(w, `{"message":"Not Found"}`)
				default:
					mustEncode(t, w, commitsJSON([]githubapp.Commit{{SHA: headSHA, Message: "fix: the popup\n\nDispatch: " + issue}}))
				}
			})
			client := fake.newTestClient()
			attributor := NewAttributor()
			check := func(why string, answers HeadAnswers, refused, proven bool) {
				t.Helper()
				heads, err := attributor.HeadsAttributedTo(ctx, pool, issue, answers, nil, nil)
				if err != nil || len(heads) != 1 || heads[0].Refused != refused || heads[0].Proven != proven {
					t.Fatalf("%s: heads %+v, %v; want one head refused %t, proven %t", why, heads, err, refused, proven)
				}
			}
			readCtx := WithReadID(ctx, "the transient history read")
			pulls, err := attributor.ReadPullRequestHead(readCtx, pool, client, nil, parentRepo, number, now, HeadAnswers{})
			if err != nil || len(pulls.Heads) != 1 {
				t.Fatalf("read the parent's transient history: %+v, %v", pulls, err)
			}
			var answers HeadAnswers
			answers.Add(pulls)
			check("the read-only transient answer", answers, false, false)
			if err := attributor.RefreshPullRequestHead(readCtx, pool, client, nil, nil, parentRepo, number, now); err != nil {
				t.Fatalf("write the parent's transient history: %v", err)
			}
			check("the stored transient answer", HeadAnswers{}, false, false)
			failedAt, checkedAt := readFailedAt(t, ctx, pool, parentRepo, number)
			if failedAt == nil || checkedAt == nil || !failedAt.Equal(now) || !checkedAt.Equal(now) {
				t.Fatalf("failure/read times %v/%v; want both %s", failedAt, checkedAt, now)
			}
			due, err := listDueParentPullRequests(ctx, pool, now.Add(-ParentPullRequestReadEvery), ParentPullRequestBatch)
			if err != nil || len(due) != 0 {
				t.Fatalf("parent rows due before the cadence: %+v, %v; want none", due, err)
			}
			row, _ := readParentRow(t, ctx, pool, parentRepo, number)
			if err := noteReadFailed(ctx, pool, PullRequestHead{Repo: parentRepo, Number: number, HeadSHA: headSHA,
				ReadVia: forkRepo, CheckedAt: row.checkedAt}, now.Add(time.Minute)); err != nil {
				t.Fatalf("record a later failed reconcile read: %v", err)
			}
			check("after a later failure note", HeadAnswers{}, false, false)
			due, err = listDueParentPullRequests(ctx, pool, now, ParentPullRequestBatch)
			if err != nil || len(due) != 1 {
				t.Fatalf("parent rows due at the cadence: %+v, %v; want this parent", due, err)
			}
			requireOldestFailureFirst(t, ctx, pool, "the parent failure order", due)
			stage.Store(1)
			next := now.Add(2 * time.Minute)
			readCtx = WithReadID(ctx, "the later answer")
			pulls, err = attributor.ReadPullRequestHead(readCtx, pool, client, nil, parentRepo, number, next, HeadAnswers{})
			if outcome == "pull request refused" {
				if !errors.Is(err, ErrPullRequestNotFound) {
					t.Fatalf("the read-only refusal: %v", err)
				}
			} else if err != nil {
				t.Fatalf("the read-only later answer: %v", err)
			}
			answers.Add(pulls)
			check("the read-only later answer", answers, outcome != "whole history", outcome == "whole history")
			_, err = attributor.RefreshPullRequestHeadFact(readCtx, pool, client, nil, nil, parentRepo, number, next)
			if outcome == "pull request refused" {
				if !errors.Is(err, ErrPullRequestNotFound) {
					t.Fatalf("the writer's refusal: %v", err)
				}
			} else if err != nil {
				t.Fatalf("the writer's later answer: %v", err)
			}
			check("the stored later answer", HeadAnswers{}, outcome != "whole history", outcome == "whole history")
			if failedAt, _ := readFailedAt(t, ctx, pool, parentRepo, number); failedAt != nil {
				t.Fatalf("the later answer retains failed read %v; want none", failedAt)
			}
			if outcome == "whole history" {
				return
			}
			transientAt := next.Add(time.Minute)
			listed, err := listDueParentPullRequests(ctx, pool, next, ParentPullRequestBatch)
			if err != nil || len(listed) != 1 || listed[0].Repo != parentRepo || listed[0].Number != number {
				t.Fatalf("list #%d for the later unanswered pull read: %+v, %v", number, listed, err)
			}
			marks, err := unreadMarksMade(ctx, pool)
			if err != nil {
				t.Fatal(err)
			}
			if err := stampOpenParentChecked(WithReadID(ctx, "the parent's later unanswered pull read"), silentLog, pool,
				listed[0], marks, transientAt, context.DeadlineExceeded); err != nil {
				t.Fatalf("stamp a transient pull-read failure after the refusal: %v", err)
			}
			check("the transient pull read after refusal", HeadAnswers{}, false, false)
			failedAt, checkedAt = readFailedAt(t, ctx, pool, parentRepo, number)
			if failedAt == nil || checkedAt == nil || !failedAt.Equal(transientAt) || !checkedAt.Equal(transientAt) {
				t.Fatalf("the transient pull-read stamp retains failure/read times %v/%v; want both %s", failedAt, checkedAt, transientAt)
			}
		})
	}
}

func offersOfTheReleaseBefore(t *testing.T, ctx context.Context, pool *store.Pool) (heads, parents map[string]bool) {
	t.Helper()
	offers := func(what, query string, args ...any) map[string]bool {
		t.Helper()
		rows, err := pool.Query(ctx, query, args...)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		defer rows.Close()
		listed := map[string]bool{}
		for rows.Next() {
			values, err := rows.Values()
			if err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			listed[fmt.Sprintf("%s#%d", values[0], values[1])] = true
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return listed
	}
	heads = offers("the release before's unread arm", releaseBeforeUnreadArm, PullRequestHeadBatch)
	maps.Copy(heads, offers("the release before's rule arm", releaseBeforeRuleArm, releaseBeforeRule, RejudgedHeadsPerPass))
	parents = offers("the release before's parent pull requests step", releaseBeforeDueParents,
		time.Now().Add(-ParentPullRequestReadEvery), ParentPullRequestBatch)
	return heads, parents
}

func TestALastingRollbackOffersTheIncompleteRowsOfHistoryDependentSources(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openBeforeTheWholeCommitList(t, ctx)
	pool := database.Pool
	const parentNumber = 83
	if _, err := pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('ACME-1', 'ACME', 1, 'One', '{"kind":"user","id":"alice"}', 'U1');
		insert into pull_request_heads (repo, number, head_sha, base_ref, state, issue_key, attribution_source,
			event_at, checked_at, attribution_rule, attribution_complete)
		values
			('acme/widgets', 81, 'h81', 'main', 'open', 'ACME-1', 'title_body', now(), now() - interval '3 days', 16, true),
			('acme/widgets', 82, 'h82', 'main', 'merged', 'ACME-1', 'commit_message', now(), now() - interval '3 days', 16, true);
	`); err != nil {
		t.Fatalf("seed the rows a read stamped: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
			title, url, read_via, event_at, checked_at, attribution_rule, attribution_complete, merge_commit_sha, merged_at)
		values ($1, $2, 'h83', 'fix', 'main', 'merged', 'ACME-1', 'commit_message', 'Tidy the popup', $3, $4,
			'2026-12-11T08:00:00Z', now() - interval '3 days', 16, true, 'm83', '2026-12-11T08:00:00Z')
	`, parentRepo, parentNumber, parentURL(parentNumber), forkRepo); err != nil {
		t.Fatalf("seed (%s, %d): %v", parentRepo, parentNumber, err)
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	rows := []struct {
		repo   string
		number int
	}{{"acme/widgets", 81}, {"acme/widgets", 82}, {parentRepo, parentNumber}}
	for _, row := range rows {
		var complete, checked bool
		if err := pool.QueryRow(ctx, `select attribution_complete, checked_at is not null from pull_request_heads where repo = $1 and number = $2`,
			row.repo, row.number).Scan(&complete, &checked); err != nil {
			t.Fatalf("read %s#%d: %v", row.repo, row.number, err)
		}
		if complete || !checked || !offeredIn(t, ctx, pool, row.repo, row.number) {
			t.Fatalf("premise: %s#%d after the migrations is complete %v, read %v, and this build offers it %v; want it incomplete, read and offered",
				row.repo, row.number, complete, checked, offeredIn(t, ctx, pool, row.repo, row.number))
		}
	}
	parent := fmt.Sprintf("%s#%d", parentRepo, parentNumber)
	if heads, parents := offersOfTheReleaseBefore(t, ctx, pool); heads[parent] || parents[parent] {
		t.Fatalf("premise: before the down files the release before offers %s, a merged parent row a read stamped", parent)
	}

	if err := runWholeCommitListDownFiles(ctx, pool, wholeReadMigrations, nil); err != nil {
		t.Fatalf("the down files: %v", err)
	}
	heads, parents := offersOfTheReleaseBefore(t, ctx, pool)
	for _, key := range []string{"acme/widgets#81", "acme/widgets#82"} {
		if !heads[key] {
			t.Errorf("after the down files the release before's ListStalePullRequestHeads does not offer %s, which this build left unproven", key)
		}
	}
	if !parents[parent] {
		t.Errorf("after the down files the release before's parent pull requests step does not offer %s, a merged parent row this build left unproven",
			parent)
	}
}

func TestApplyingTheMigrationsAgainOffersTheRowsThisBuildProved(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openBeforeTheWholeCommitList(t, ctx)
	pool := database.Pool
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	issue := seedHeadIssue(t, ctx, pool, 941)
	start := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	keys := &commitKeys{trailers: []string{issue}, mentions: []string{issue}}
	open := historyWrite(941, &issue, sourceCommitMessage, "h941", "main", start, keys, true)
	parent := historyWrite(942, &issue, sourceCommitMessage, "h942", "main", start, keys, true)
	parent.Repo, parent.URL, parent.ReadVia = parentRepo, parentURL(942), forkRepo
	parent.State, parent.MergeCommitSHA, parent.MergedAt = "merged", "m942", &start
	type row struct {
		complete, checked bool
		rule              int
	}
	read := func(head PullRequestHead) row {
		t.Helper()
		var got row
		if err := pool.QueryRow(ctx, `select attribution_complete, checked_at is not null, attribution_rule from pull_request_heads where repo = $1 and number = $2`,
			head.Repo, head.Number).Scan(&got.complete, &got.checked, &got.rule); err != nil {
			t.Fatalf("read %s#%d: %v", head.Repo, head.Number, err)
		}
		return got
	}
	heads := []PullRequestHead{open, parent}
	for _, head := range heads {
		if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
			t.Fatalf("this build proves %s#%d: %v", head.Repo, head.Number, err)
		}
		if got := read(head); !got.complete || !got.checked || got.rule != AttributionRuleVersion || offeredIn(t, ctx, pool, head.Repo, head.Number) {
			t.Fatalf("premise: %s#%d after this build's proving write = %+v, offered %v; want it complete and read at rule %d, not offered",
				head.Repo, head.Number, got, offeredIn(t, ctx, pool, head.Repo, head.Number), AttributionRuleVersion)
		}
	}

	if err := runWholeCommitListDownFiles(ctx, pool, wholeReadMigrations, nil); err != nil {
		t.Fatalf("the down files: %v", err)
	}
	for _, head := range heads {
		if got := read(head); !got.complete || got.rule != AttributionRuleVersion {
			t.Fatalf("premise: %s#%d after the down files = %+v, want it complete at rule %d", head.Repo, head.Number, got, AttributionRuleVersion)
		}
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("apply the migrations again: %v", err)
	}
	for _, head := range heads {
		got := read(head)
		if got.complete || !got.checked || got.rule != wholeReadJudgedRule {
			t.Errorf("%s#%d after the migrations applied again = %+v, want it incomplete and read at rule %d", head.Repo, head.Number, got, wholeReadJudgedRule)
		}
		if !offeredIn(t, ctx, pool, head.Repo, head.Number) {
			t.Errorf("%s#%d after the migrations applied again is not offered to this build's reconcile", head.Repo, head.Number)
		}
	}
}

func migrationBeforeWholeCommitList(t *testing.T) int {
	t.Helper()
	names, err := fs.Glob(store.Migrations(), "migrations/*.up.sql")
	if err != nil {
		t.Fatalf("list the embedded migrations: %v", err)
	}
	before := 0
	for _, name := range names {
		version, err := strconv.Atoi(strings.SplitN(path.Base(name), "_", 2)[0])
		if err != nil {
			t.Fatalf("embedded migration %s names no version: %v", name, err)
		}
		if version < wholeCommitListMigrations[0] {
			before = max(before, version)
		}
	}
	return before
}

var wholeCommitListMigrations = []int{20261230052446, 20261230052447}

var wholeReadMigrations = []int{20261230052446, 20261230052447, 20261230052448, 20261230052449, 20261230052450}

func openBeforeTheWholeCommitList(t *testing.T, ctx context.Context) *store.Store {
	t.Helper()
	before := migrationBeforeWholeCommitList(t)
	return storetest.OpenFrom(t, fmt.Sprintf("this tree's runner through %d (before the whole commit list)", before),
		func(databaseURL string) error {
			earlier, err := store.Open(ctx, databaseURL)
			if err != nil {
				return fmt.Errorf("open the database: %w", err)
			}
			defer earlier.Pool.Close()
			return earlier.MigrateThrough(ctx, before)
		})
}

func openSingleDatabaseBeforeTheWholeCommitList(t *testing.T, ctx context.Context) *store.Store {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	database, err := store.Open(ctx, storetest.Empty(t))
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		closed := make(chan struct{})
		go func() {
			defer close(closed)
			database.Pool.Close()
		}()
		storetest.AwaitStopped(t, "the test's database pool to close", closed)
	})
	before := migrationBeforeWholeCommitList(t)
	if err := database.MigrateThrough(ctx, before); err != nil {
		t.Fatalf("migrate through %d: %v", before, err)
	}
	database.SetLockingDeadlineForTest(clock.DeadlineAt(testwait.GiveUpAt(t)))
	return database
}

const (
	releaseBeforeClaimHead = `insert into applied_deliveries (delivery_id, effect) values ($1, $2)
		on conflict (delivery_id, effect) do nothing`
	releaseBeforeHoldsOf = `
		select exists (select 1 from commit_pull_reads where sha = $2 and lower(repo) = lower($1))
	`
	releaseBeforeEndHolds       = `delete from commit_pull_reads where sha = $2 and lower(repo) = lower($1)`
	releaseBeforeStoredSpelling = `
		select repo from pull_request_heads where lower(repo) = lower($1) and number = $2 order by repo limit 1
	`
	releaseBeforeHeadIssue = `
		select issue_key from pull_request_heads where repo = $1 and number = $2 for no key update
	`
	releaseBeforeInputsUnread = `(attribution_title_keys is null or attribution_body_trailer_keys is null or attribution_head_repo is null or attribution_title_only_keys is null or attribution_inputs_stale)`
)

var (
	releaseBeforeAttributionBefore = `
		select h.repo is not null, h.issue_key, h.attribution_source, r.issue_key,
			(select e.payload->>'source' from events e
			where e.issue_key = r.issue_key and e.type = $3 and e.payload->>'to' = r.issue_key
				and lower(e.payload->>'repo') = lower(pr.repo) and e.payload->>'number' = pr.number::text
			order by e.seq desc limit 1)
		from (select $1::text as repo, $2::int as number) pr
		` + followedHeadJoin("pr") + `
		` + ownerRowJoin("pr")
	releaseBeforeWalkLocks = `
		select pg_advisory_xact_lock(key)
		from (select distinct ` + refs.PullRequestHeadLockKeyOf("pr.repo") + ` as key
			from unnest($1::text[], $2::bigint[]) as pr(repo, number) order by key offset 0) keys`
	releaseBeforeWalkHeads = `
			select h.repo, h.number, h.issue_key, h.state, h.attribution_complete from pull_request_heads h
			join unnest($1::text[], $2::int[]) as locked(repo, number) on h.repo = locked.repo and h.number = locked.number
			order by h.repo collate "C", h.number
			for no key update of h`
	releaseBeforeWalkAgain = `
		select pr.repo, pr.number, pr.issue_key, pr.attribution_head_repo, ` + releaseBeforeInputsUnread + `, pr.updated_at,
			h.repo, r.repo, r.issue_key
		from delivery_pull_requests pr
			join unnest($1::text[], $2::int[]) as judged(repo, number) on pr.repo = judged.repo and pr.number = judged.number
			` + followedHeadJoin("pr") + `
			` + ownerRowJoin("pr")
)

func releaseBeforeJudgement(t *testing.T) string {
	t.Helper()
	judgement := attributionBatchQuery()
	if n := strings.Count(judgement, attributionInputsUnread); n != 1 {
		t.Fatalf("attributionBatchQuery names attributionInputsUnread %d times, want once", n)
	}
	return strings.Replace(judgement, attributionInputsUnread, releaseBeforeInputsUnread, 1)
}

func seedWholeCommitListRun(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('ACME-1', 'ACME', 1, 'One', '{"kind":"user","id":"alice"}', 'U1');
		insert into commit_pull_reads (repo, sha, not_before, answered)
			values ('acme/widgets', 'h1', now() + interval '1 hour', true);
		insert into delivery_pull_requests (repo, number, title, url, author, merged_at,
			attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
			attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_head_repo, attribution_title_only_keys)
		values ('acme/widgets', 1, 'ACME-1: one', 'https://github.com/acme/widgets/pull/1', 'octocat', now(),
			'{ACME-1}', '{}', '{}', '{}', '{}', '{}', 'acme/widgets', '{ACME-1}');
		insert into pull_request_link_reads (repo, number, generation, due_at)
			values ('acme/widgets', 1, nextval('pull_request_link_read_generations'), now());
	`); err != nil {
		t.Fatalf("store the rows the writers write and read: %v", err)
	}
}

func finishReleaseBeforeHeadWrite(ctx context.Context, tx pgx.Tx) error {
	defer tx.Rollback(ctx)
	var held bool
	if err := tx.QueryRow(ctx, releaseBeforeHoldsOf, "acme/widgets", "h1").Scan(&held); err != nil {
		return fmt.Errorf("read the holds of h1: %w", err)
	}
	if held {
		if _, err := tx.Exec(ctx, releaseBeforeEndHolds, "acme/widgets", "h1"); err != nil {
			return fmt.Errorf("end the holds of h1: %w", err)
		}
	}
	var spelling string
	if err := tx.QueryRow(ctx, releaseBeforeStoredSpelling, "acme/widgets", 1).Scan(&spelling); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("read the spelling #1 is stored under: %w", err)
	}
	var issue *string
	switch err := tx.QueryRow(ctx, releaseBeforeHeadIssue, "acme/widgets", 1).Scan(&issue); {
	case errors.Is(err, pgx.ErrNoRows):
		var headed bool
		var headIssue, headSource, recordIssue, movedBy *string
		if err := tx.QueryRow(ctx, releaseBeforeAttributionBefore, "acme/widgets", 1, AttributionEventType).
			Scan(&headed, &headIssue, &headSource, &recordIssue, &movedBy); err != nil {
			return fmt.Errorf("read what #1 is credited to: %w", err)
		}
	case err != nil:
		return fmt.Errorf("read the issue of #1: %w", err)
	}
	at := time.Now()
	var applied bool
	if err := tx.QueryRow(ctx, releaseBeforeUpsertHead,
		"acme/widgets", 1, "h1", "legion/one", "main", "open", "ACME-1", "title_body", "ACME-1: one",
		"https://github.com/acme/widgets/pull/1", at, at, true, releaseBeforeRule, "", (*time.Time)(nil), true, "", "",
	).Scan(&applied); err != nil {
		return fmt.Errorf("write the head of #1: %w", err)
	}
	if applied {
		if _, err := tx.Exec(ctx, releaseBeforeFollowHeadIssue, "acme/widgets", 1, "ACME-1"); err != nil {
			return fmt.Errorf("copy the issue of #1 to its delivery row: %w", err)
		}
	}
	return tx.Commit(ctx)
}

func judgeAsTheReleaseBefore(ctx context.Context, tx pgx.Tx, judgement string) (bool, error) {
	rows, err := tx.Query(ctx, judgement, AttributionResolveBatch)
	if err != nil {
		return false, fmt.Errorf("judge the stored rows: %w", err)
	}
	defer rows.Close()
	follows := false
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			return false, fmt.Errorf("judge the stored rows: %w", err)
		}
		if values[0] == "acme/widgets" && values[1] == int32(1) && values[15] != nil {
			follows = true
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("judge the stored rows: %w", err)
	}
	return follows, nil
}

func lockAsTheReleaseBefore(ctx context.Context, tx pgx.Tx, follows bool) error {
	defer tx.Rollback(ctx)
	drain := func(rows pgx.Rows, err error) error {
		if err != nil {
			return err
		}
		rows.Close()
		return rows.Err()
	}
	repos, numbers := []string{"acme/widgets"}, []int64{1}
	if _, err := tx.Exec(ctx, releaseBeforeWalkLocks, repos, numbers); err != nil {
		return fmt.Errorf("take the advisory lock of #1: %w", err)
	}
	if follows {
		if err := drain(tx.Query(ctx, releaseBeforeWalkHeads, repos, numbers)); err != nil {
			return fmt.Errorf("lock the head row #1 follows: %w", err)
		}
	}
	if err := drain(tx.Query(ctx, releaseBeforeWalkAgain, repos, numbers)); err != nil {
		return fmt.Errorf("read the delivery row of #1 again: %w", err)
	}
	return tx.Commit(ctx)
}

func waitsBehind(t *testing.T, ctx context.Context, pool *store.Pool, pid, behind int32) bool {
	t.Helper()
	var waits bool
	if err := pool.QueryRow(ctx, `
		select case when $2::int = 0 then cardinality(pg_blocking_pids($1)) > 0 else $2::int = any(pg_blocking_pids($1)) end
	`, pid, behind).Scan(&waits); err != nil {
		t.Fatalf("read what backend %d waits behind: %v", pid, err)
	}
	return waits
}

func awaitWaitingBehind(t *testing.T, ctx context.Context, pool *store.Pool, what string, pid, behind int32, done <-chan error) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, what+" to wait", what, done, func() (bool, bool) {
		waits := waitsBehind(t, ctx, pool, pid, behind)
		return waits, waits
	})
}

func awaitQueuedBehind(t *testing.T, ctx context.Context, pool *store.Pool, what, relation, mode string, holder int32, done <-chan error) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, what+" to queue for "+relation, what, done, func() (bool, bool) {
		var queued bool
		if err := pool.QueryRow(ctx, `
			select exists (select from pg_locks
				where locktype = 'relation' and database = (select oid from pg_database where datname = current_database())
					and relation = $1::regclass and mode = $2 and not granted and $3::int = any(pg_blocking_pids(pid)))
		`, relation, mode, holder).Scan(&queued); err != nil {
			t.Fatalf("read pg_locks: %v", err)
		}
		return queued, queued
	})
}

func runWholeCommitListDownFiles(ctx context.Context, pool *store.Pool, versions []int, before func(tables []string)) error {
	for i := len(versions) - 1; i >= 0; i-- {
		names, err := fs.Glob(store.Migrations(), fmt.Sprintf("migrations/%d_*.down.sql", versions[i]))
		if err != nil || len(names) != 1 {
			return fmt.Errorf("the down file of %d: %v, %v", versions[i], names, err)
		}
		down, err := fs.ReadFile(store.Migrations(), names[0])
		if err != nil {
			return err
		}
		if err := runDownFile(ctx, pool, string(down), before); err != nil {
			return fmt.Errorf("%s: %w", path.Base(names[0]), err)
		}
	}
	return nil
}

func runDownFile(ctx context.Context, pool *store.Pool, down string, before func(tables []string)) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, statement := range pgmigrate.Statements(down) {
		if before != nil {
			before(pgmigrate.TouchedTables(statement))
		}
		if _, err := tx.Exec(ctx, statement); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func requireWholeCommitListApplied(t *testing.T, ctx context.Context, pool *store.Pool, applied bool) {
	t.Helper()
	var recorded int
	if err := pool.QueryRow(ctx, `select count(*) from schema_migrations where version = any($1)`, wholeCommitListMigrations).Scan(&recorded); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	if want := map[bool]int{true: len(wholeCommitListMigrations), false: 0}[applied]; recorded != want {
		t.Errorf("schema_migrations records %d of %v, want %d", recorded, wholeCommitListMigrations, want)
	}
}

// TestTheWholeCommitListMigrationsRunBesideAHeadWriteTheWalkAndThePark exercises the two
// migrations and their down files beside the previous release's writes. The fixture locks
// commit_pull_reads, then holds the head write there after it claims the delivery and takes
// the pull request's advisory lock. The walk and the window's park hold read locks on
// pull_request_heads and wait for the advisory lock. The migration waits on its own table
// before the fixture releases commit_pull_reads. Each writer and the migration must finish.
func TestTheWholeCommitListMigrationsRunBesideAHeadWriteTheWalkAndThePark(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openSingleDatabaseBeforeTheWholeCommitList(t, ctx)
	last := wholeCommitListMigrations[len(wholeCommitListMigrations)-1]
	requireBesideAHeadWriteTheWalkAndThePark(t, ctx, database.Pool, "the runner", "pull_request_heads", func() error {
		return database.MigrateThrough(ctx, last)
	})
	requireWholeCommitListApplied(t, ctx, database.Pool, true)
}

func TestTheWholeCommitListDownFilesRunBesideAHeadWriteTheWalkAndThePark(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openSingleDatabaseBeforeTheWholeCommitList(t, ctx)
	last := wholeCommitListMigrations[len(wholeCommitListMigrations)-1]
	if err := database.MigrateThrough(ctx, last); err != nil {
		t.Fatalf("migrate through %d: %v", last, err)
	}
	requireBesideAHeadWriteTheWalkAndThePark(t, ctx, database.Pool, "the down files", "delivery_pull_requests", func() error {
		return runWholeCommitListDownFiles(ctx, database.Pool, wholeCommitListMigrations, nil)
	})
	requireWholeCommitListApplied(t, ctx, database.Pool, false)
}

func requireBesideAHeadWriteTheWalkAndThePark(t *testing.T, ctx context.Context, pool *store.Pool, what, table string, change func() error) {
	t.Helper()
	seedWholeCommitListRun(t, ctx, pool)
	judgement := releaseBeforeJudgement(t)

	gate, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the test's transaction for commit_pull_reads: %v", err)
	}
	defer gate.Rollback(ctx)
	if _, err := gate.Exec(ctx, `lock table commit_pull_reads in access exclusive mode`); err != nil {
		t.Fatalf("hold commit_pull_reads while the older writer claims the head: %v", err)
	}

	write, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the head write: %v", err)
	}
	if claim, err := write.Exec(ctx, releaseBeforeClaimHead, "whole-commit-list-run", effectPullRequestHead); err != nil || claim.RowsAffected() != 1 {
		write.Rollback(ctx)
		t.Fatalf("the head write claimed %d deliveries: %v", claim.RowsAffected(), err)
	}
	if _, err := write.Exec(ctx, refs.PullRequestHeadLock, "acme/widgets", 1); err != nil {
		write.Rollback(ctx)
		t.Fatalf("the head write's advisory lock: %v", err)
	}
	writePID := int32(write.Conn().PgConn().PID())
	written := make(chan error, 1)
	go func() { written <- finishReleaseBeforeHeadWrite(ctx, write) }()
	awaitWaitingBehind(t, ctx, pool, "the head write's read of commit_pull_reads", writePID, int32(gate.Conn().PgConn().PID()), written)

	walk, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the walk: %v", err)
	}
	follows, err := judgeAsTheReleaseBefore(ctx, walk, judgement)
	if err != nil {
		walk.Rollback(ctx)
		t.Fatalf("the walk's judgement: %v", err)
	}
	walkPID := int32(walk.Conn().PgConn().PID())
	walked := make(chan error, 1)
	go func() { walked <- lockAsTheReleaseBefore(ctx, walk, follows) }()
	awaitWaitingBehind(t, ctx, pool, "the walk's advisory lock", walkPID, writePID, walked)

	backend := windowFirstBackend{table: "pg_advisory_xact_lock", pids: make(chan uint32, 1)}
	park := &WindowReconcile{pool: storetest.Traced(t, pool, backend, nil)}
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	parked := make(chan error, 1)
	go func() { parked <- park.parkLinkReads(ctx, repo) }()
	parkPID := int32(testwait.Receive(t, "the park's advisory lock to start", backend.pids))
	awaitWaitingBehind(t, ctx, pool, "the park's advisory lock", parkPID, writePID, parked)

	changed := make(chan error, 1)
	go func() { changed <- change() }()
	awaitQueuedBehind(t, ctx, pool, what, table, "AccessExclusiveLock", walkPID, changed)
	if err := gate.Commit(ctx); err != nil {
		t.Fatalf("release the test's lock on commit_pull_reads: %v", err)
	}
	for _, step := range []struct {
		what string
		done <-chan error
	}{{"the head write", written}, {"the walk", walked}, {"the park", parked}, {what, changed}} {
		if err := testwait.Receive(t, step.what+" to end", step.done); err != nil {
			t.Errorf("%s beside the others: %v, want it to finish", step.what, err)
		}
	}
	var left int
	var head string
	if err := pool.QueryRow(ctx, `
		select (select count(*) from commit_pull_reads where sha = 'h1'),
			coalesce((select head_sha from pull_request_heads where repo = 'acme/widgets' and number = 1), '')
	`).Scan(&left, &head); err != nil {
		t.Fatalf("read what the head write left: %v", err)
	}
	if left != 0 || head != "h1" {
		t.Errorf("after the head write, %d holds of h1 are left and #1's head is %q, want none left and h1", left, head)
	}
}

// TestTheWholeCommitListMigrationsRunBesideTheWalk: the two migrations, and their down files,
// finish beside the release before's walk of the stored pull requests, whose judgement reads
// delivery_pull_requests and then pull_request_heads in one statement, and so does the walk. The
// change holds pull_request_heads when the judgement starts. The runner's 20261230052446 then
// waits in its one-time update, whose flip of #2 owes ACME-1's check states, for check_states_owed,
// which the test holds in SHARE mode until the judgement waits; the down files stop before their
// first statement that locks delivery_pull_requests until the walk waits or ends, as an operator's
// psql can stop between two statements. Neither change holds pull_request_heads while it waits for
// delivery_pull_requests: 20261230052446 commits before 20261230052447 waits for the judgement's
// ACCESS SHARE, and the down files reach delivery_pull_requests first, holding nothing.
//
// Negative control: the two as one, in both directions, which changes delivery_pull_requests
// after pull_request_heads. The judgement then holds ACCESS SHARE on delivery_pull_requests while it
// waits for pull_request_heads, which the change holds while it waits for delivery_pull_requests,
// and Postgres ends one of the two with 40P01.
func TestTheWholeCommitListMigrationsRunBesideTheWalk(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openSingleDatabaseBeforeTheWholeCommitList(t, ctx)
	pool := database.Pool
	last := wholeCommitListMigrations[len(wholeCommitListMigrations)-1]
	seedWholeCommitListRun(t, ctx, pool)
	if _, err := pool.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, base_ref, state, issue_key, attribution_source,
			event_at, checked_at, attribution_rule, attribution_complete)
		values ('acme/widgets', 2, 'h2', 'main', 'open', 'ACME-1', 'title_body', now(), now(), 14, true)
	`); err != nil {
		t.Fatalf("store #2, complete and credited by its title: %v", err)
	}
	gate, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the test's lock of check_states_owed: %v", err)
	}
	defer gate.Rollback(ctx)
	if _, err := gate.Exec(ctx, `lock table check_states_owed in share mode`); err != nil {
		t.Fatalf("the test's lock of check_states_owed: %v", err)
	}
	migrated := make(chan error, 1)
	go func() { migrated <- database.MigrateThrough(ctx, last) }()
	awaitQueuedBehind(t, ctx, pool, "the runner's one-time update", "check_states_owed", "RowExclusiveLock", int32(gate.Conn().PgConn().PID()), migrated)
	walkPID, walked := startWholeCommitListWalk(t, ctx, pool)
	awaitWaitingBehind(t, ctx, pool, "the walk's judgement", walkPID, 0, walked)
	if err := gate.Commit(ctx); err != nil {
		t.Fatalf("end the test's lock of check_states_owed: %v", err)
	}
	requireWholeCommitListStepEnds(t, "the walk", walked)
	requireWholeCommitListStepEnds(t, "the runner", migrated)
	requireWholeCommitListApplied(t, ctx, pool, true)
}

func TestTheWholeCommitListDownFilesRunBesideTheWalk(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openSingleDatabaseBeforeTheWholeCommitList(t, ctx)
	pool := database.Pool
	last := wholeCommitListMigrations[len(wholeCommitListMigrations)-1]
	if err := database.MigrateThrough(ctx, last); err != nil {
		t.Fatalf("migrate through %d: %v", last, err)
	}
	seedWholeCommitListRun(t, ctx, pool)
	paused, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	var once sync.Once
	rolledBack := make(chan error, 1)
	go func() {
		rolledBack <- runWholeCommitListDownFiles(ctx, pool, wholeCommitListMigrations, func(tables []string) {
			if slices.Contains(tables, "delivery_pull_requests") {
				once.Do(func() {
					close(paused)
					<-resume
				})
			}
		})
	}()
	testwait.UntilBeforeAnswer(t, "the down files to reach their first statement that locks delivery_pull_requests", "the down files", rolledBack, func() (bool, bool) {
		select {
		case <-paused:
			return true, true
		default:
			return false, false
		}
	})
	walkPID, walked := startWholeCommitListWalk(t, ctx, pool)
	testwait.Until(t, "the walk to wait or end", func() (bool, bool) {
		ended := len(walked) > 0 || waitsBehind(t, ctx, pool, walkPID, 0)
		return ended, ended
	})
	release()
	requireWholeCommitListStepEnds(t, "the walk", walked)
	requireWholeCommitListStepEnds(t, "the down files", rolledBack)
	requireWholeCommitListApplied(t, ctx, pool, false)
}

func startWholeCommitListWalk(t *testing.T, ctx context.Context, pool *store.Pool) (int32, <-chan error) {
	t.Helper()
	judgement := releaseBeforeJudgement(t)
	walk, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the walk: %v", err)
	}
	pid := int32(walk.Conn().PgConn().PID())
	walked := make(chan error, 1)
	go func() {
		follows, err := judgeAsTheReleaseBefore(ctx, walk, judgement)
		if err != nil {
			walk.Rollback(ctx)
			walked <- err
			return
		}
		walked <- lockAsTheReleaseBefore(ctx, walk, follows)
	}()
	return pid, walked
}

func requireWholeCommitListStepEnds(t *testing.T, what string, done <-chan error) {
	t.Helper()
	if err := testwait.Receive(t, what+" to end", done); err != nil {
		t.Errorf("%s: %v, want it to finish", what, err)
	}
}
