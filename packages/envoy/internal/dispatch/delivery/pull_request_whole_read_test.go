package delivery

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The release before 20261220230601 writes no marker and no key column: each statement below is
// its own text, frozen, as that release sends it while both builds serve one database.
const (
	// releaseBeforeUpsertHead is its upsertHeadQuery, the parameters as UpsertPullRequestHead
	// binds them there, $14 its AttributionRuleVersion, 14.
	releaseBeforeUpsertHead = `
	with written as (insert into pull_request_heads as stored (
		repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
		title, url, event_at, checked_at, attribution_rule, merge_commit_sha, merged_at, head_before_sha,
		attribution_complete
	)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $14, $15, $16, nullif($18::text, ''), $13)
	on conflict (repo, number) do update set
		(head_sha, base_ref, state, issue_key, event_at, checked_at, head_ref, merge_commit_sha, merged_at, attribution_rule, attribution_complete) = (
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
			$13::boolean),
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
	// releaseBeforeWalkMove is its walk's move of a head row (AttributePullRequests).
	releaseBeforeWalkMove = `update pull_request_heads set issue_key = $3, attribution_source = $4 where repo = $1 and number = $2`
	// releaseBeforeFollowHeadIssue is its followHeadIssue.
	releaseBeforeFollowHeadIssue = `
	update delivery_pull_requests pr
	set issue_key = $3::text, attribution_inputs_stale = true, attribution_gone_since = null, attribution_retry_after = null,
		updated_at = greatest(clock_timestamp(), pr.updated_at + interval '1 microsecond')
	from (
		select stored.repo, stored.number, h.repo as head_repo
		from delivery_pull_requests stored
		left join lateral (
				select h.repo, h.issue_key, h.attribution_source, h.state, h.head_ref, h.attribution_complete from pull_request_heads h
				where lower(h.repo) = lower(stored.repo) and h.number = stored.number
				order by h.repo = stored.repo desc, h.repo collate "C" limit 1
			) h on true
		where lower(stored.repo) = lower($1) and stored.number = $2
	) followed
	where pr.repo = followed.repo and pr.number = followed.number and followed.head_repo = $1
		and pr.issue_key is distinct from $3::text`
	// releaseBeforeStoreInputs is its StoreAttributionInputs; with " and not attribution_inputs_stale"
	// added, its StoreGoneAttributionInputs' store.
	releaseBeforeStoreInputs = `
		update delivery_pull_requests
		set attribution_title_keys = $3, attribution_cited_issues = $4, attribution_branch_keys = $5,
			attribution_commit_keys = $6, sessions = $7, attribution_checked_at = null,
			attribution_body_trailer_keys = $8, attribution_commit_trailer_keys = $9,
			attribution_head_repo = coalesce($11, attribution_head_repo),
			attribution_inputs_stale = false, attribution_gone_since = null, attribution_retry_after = null, updated_at = now()
		where repo = $1 and number = $2 and updated_at = $10`
	// releaseBeforeUpsertInputs is its upsertPullRequestRow, cut to the columns of a completion that
	// carries inputs.
	releaseBeforeUpsertInputs = `
		insert into delivery_pull_requests (repo, number, title, url, author, merged_at,
			attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
			attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_head_repo, attribution_inputs_stale)
		values ($1, $2, 'the work', '', 'octocat', now(), '{}', '{}', '{}', $3, '{}', $4, $1, false)
		on conflict (repo, number) do update set
			attribution_title_keys = coalesce(excluded.attribution_title_keys, delivery_pull_requests.attribution_title_keys),
			attribution_cited_issues = coalesce(excluded.attribution_cited_issues, delivery_pull_requests.attribution_cited_issues),
			attribution_branch_keys = coalesce(excluded.attribution_branch_keys, delivery_pull_requests.attribution_branch_keys),
			attribution_commit_keys = coalesce(excluded.attribution_commit_keys, delivery_pull_requests.attribution_commit_keys),
			attribution_body_trailer_keys = coalesce(excluded.attribution_body_trailer_keys, delivery_pull_requests.attribution_body_trailer_keys),
			attribution_commit_trailer_keys = coalesce(excluded.attribution_commit_trailer_keys, delivery_pull_requests.attribution_commit_trailer_keys),
			attribution_head_repo = coalesce(excluded.attribution_head_repo, delivery_pull_requests.attribution_head_repo),
			attribution_inputs_stale = delivery_pull_requests.attribution_inputs_stale or excluded.attribution_inputs_stale,
			updated_at = now()`
	// releaseBeforeStamp is its MarkPullRequestHeadChecked, at its rule 14.
	releaseBeforeStamp = `update pull_request_heads set checked_at = $3, attribution_rule = 14 where repo = $1 and number = $2`
	// releaseBeforeRecordAnswered is its RecordCommitPullAnswered's record.
	releaseBeforeRecordAnswered = `
		insert into commit_pull_reads (repo, sha, not_before, answered) values ($1, $2, $3, true)
		on conflict (repo, sha) do update
			set not_before = greatest(commit_pull_reads.not_before, excluded.not_before), answered = true`
)

// wholeReadRow is a head row as these tests read it: its attribution, its proof and its read.
type wholeReadRow struct {
	head, base, issue, source string
	complete, marked, checked bool
	rule                      int
	keysHead                  *string
	trailers, mentions        []string
	decided                   *bool
}

func readWholeReadRow(t *testing.T, ctx context.Context, pool *store.Pool, number int) wholeReadRow {
	t.Helper()
	var row wholeReadRow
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

// keysAt reports whether the row holds keys read at head, and whether a history decided its credit.
func (r wholeReadRow) keysAt(head string) bool {
	return r.keysHead != nil && *r.keysHead == head && r.trailers != nil && r.mentions != nil
}

func (r wholeReadRow) historyDecided() bool { return r.decided != nil && *r.decided }

// historyWrite is a complete write of open pull request number at head and base, at, crediting issue
// by source, that read the whole history where keys is set.
func historyWrite(number int, issue *string, source attributionSource, head, base string, at time.Time, keys *commitKeys, decided bool) PullRequestHead {
	write := attributedHeadRow(number, issue, source)
	write.HeadSHA, write.BaseRef = head, base
	write.EventAt, write.CheckedAt = &at, &at
	write.historyKeys, write.historyDecided = keys, decided
	return write
}

// incompleteWrite is a write whose history read failed: it credits nobody, reads every other source,
// and carries checked as its read time, nil where GitHub failed to answer now.
func incompleteWrite(number int, head, base string, at time.Time, checked *time.Time) PullRequestHead {
	write := attributedHeadRow(number, nil, sourceNone)
	write.AttributionComplete = false
	write.HeadSHA, write.BaseRef, write.EventAt, write.CheckedAt = head, base, &at, checked
	return write
}

func offered(t *testing.T, ctx context.Context, pool *store.Pool, number int) bool {
	t.Helper()
	heads, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
	if err != nil {
		t.Fatalf("list the stale heads: %v", err)
	}
	return slices.ContainsFunc(heads, func(head PullRequestHead) bool { return head.Repo == "acme/widgets" && head.Number == number })
}

// TestAWriteOfTheReleaseBeforeLeavesAnAtRiskRowUntrusted: each writer of an attribution, in the
// release before's SQL form, which names no marker, leaves the row as the plan's List C says. A
// complete row of an at-risk source reads incomplete at rule 14, which this build's reconcile offers;
// one of a safe source stays complete; an upsert that changes no attribution fact keeps a proven
// row's marker; the walk's move takes it away; the delivery row's copies of the inputs go unread; a
// stamp at rule 14 is offered once more; and a settle of cut lists holds no read off GitHub.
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
		var applied bool
		if err := pool.QueryRow(ctx, releaseBeforeUpsertHead,
			head.Repo, head.Number, head.HeadSHA, head.HeadRef, head.BaseRef, head.State,
			head.IssueKey, head.AttributionSource, head.Title, head.URL, head.EventAt, head.CheckedAt,
			head.AttributionComplete, 14, head.MergeCommitSHA, head.MergedAt, head.FromEvent, head.Before,
		).Scan(&applied); err != nil || !applied {
			t.Fatalf("%s: applied %v, %v", why, applied, err)
		}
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
			if got.complete || got.marked || got.rule > 14 {
				t.Errorf("#%d after the release before's complete write = %+v, want incomplete with no marker at rule 14 at most", number, got)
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
	t.Run("an upsert that changes no attribution fact", func(t *testing.T) {
		write("this build proves #914", historyWrite(914, &issue, sourceCommitMessage, "h914", "main", start, keys, true))
		releaseBefore("the release before writes the facts #914 holds", historyWrite(914, &issue, sourceCommitMessage, "h914", "main", start.Add(time.Minute), nil, false))
		if got := readWholeReadRow(t, ctx, pool, 914); !got.complete || !got.marked || !got.keysAt("h914") {
			t.Errorf("#914 after the release before wrote the facts it holds = %+v, want it complete with its marker and keys", got)
		}
	})
	t.Run("the walk's move", func(t *testing.T) {
		merged := historyWrite(915, &issue, sourceCommitMessage, "h915", "main", start, keys, true)
		merged.State, merged.MergeCommitSHA, merged.MergedAt = "merged", "m915", &start
		write("this build proves merged #915", merged)
		exec("the release before's walk moves #915", releaseBeforeWalkMove, "acme/widgets", 915, other, string(sourceTitleBody))
		got := readWholeReadRow(t, ctx, pool, 915)
		if got.complete || got.marked || got.rule > 14 {
			t.Errorf("#915 after the release before's walk moved it = %+v, want incomplete with no marker at rule 14 at most", got)
		}
		if !offered(t, ctx, pool, 915) {
			t.Error("#915 after the release before's walk moved it is not offered to the reconcile")
		}
	})
	t.Run("MarkPullRequestHeadChecked", func(t *testing.T) {
		releaseBefore("the release before writes #916", historyWrite(916, &issue, sourceTitleBody, "h916", "main", start, nil, false))
		if err := MarkPullRequestHeadChecked(ctx, pool, "acme/widgets", 916, start.Add(time.Minute), nil); err != nil {
			t.Fatal(err)
		}
		exec("the release before stamps #916", releaseBeforeStamp, "acme/widgets", 916, start.Add(2*time.Minute))
		if got := readWholeReadRow(t, ctx, pool, 916); got.rule != 14 || !offered(t, ctx, pool, 916) {
			t.Errorf("#916 after the release before's stamp = %+v, want it at rule 14 and offered once more", got)
		}
	})

	// The delivery row of each pull request: this build stores its inputs with a fresh marker.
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
			[]string{}, []string{}, []string{}, []string{other}, []string{}, []string{}, []string{other}, row.UpdatedAt, nil)
		if !unread(t, ctx, pool, 922) {
			t.Error("#922's delivery row after the release before stored cut keys is not read again whole")
		}
	})
	t.Run("upsertPullRequestRow", func(t *testing.T) {
		storedDelivery(923)
		exec("the release before completes with cut keys", releaseBeforeUpsertInputs, "acme/widgets", 923, []string{other}, []string{other})
		if !unread(t, ctx, pool, 923) {
			t.Error("#923's delivery row after the release before's completion with cut keys is not read again whole")
		}
	})
	t.Run("StoreGoneAttributionInputs", func(t *testing.T) {
		row := storedDelivery(924)
		exec("the release before stores cut keys", releaseBeforeStoreInputs, "acme/widgets", 924,
			[]string{}, []string{}, []string{}, []string{other}, []string{}, []string{}, []string{other}, row.UpdatedAt, nil)
		row = deliveryRowOf(t, ctx, pool, 924)
		exec("the release before stores them back on a gone answer", releaseBeforeStoreInputs+" and not attribution_inputs_stale", "acme/widgets", 924,
			[]string{}, []string{}, []string{}, []string{other}, []string{}, []string{}, []string{other}, row.UpdatedAt, nil)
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
	t.Run("RecordCommitPullAnswered", func(t *testing.T) {
		now := time.Now()
		if err := RecordCommitPullAnswered(ctx, pool, "acme/widgets", "c931", now.Add(CommitPullSettledFor), now); err != nil {
			t.Fatal(err)
		}
		exec("the release before records c932", releaseBeforeRecordAnswered, "acme/widgets", "c932", now.Add(CommitPullSettledFor))
		exec("the release before records c931 again", releaseBeforeRecordAnswered, "acme/widgets", "c931", now.Add(CommitPullSettledFor))
		if err := RecordCommitPullAnswered(ctx, pool, "acme/widgets", "c933", now.Add(CommitPullSettledFor), now); err != nil {
			t.Fatal(err)
		}
		answered, err := AnsweredCommitPulls(ctx, pool, []string{"c931", "c932", "c933"}, now)
		if err != nil {
			t.Fatal(err)
		}
		want := map[[2]string]bool{{"acme/widgets", "c933"}: true}
		if fmt.Sprint(answered) != fmt.Sprint(want) {
			t.Errorf("the answered commit reads = %v, want only this build's own, %v: a settle the release before wrote holds no read off GitHub", answered, want)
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

// TestAnIncompleteWriteLeavesAProvenRowAsItIs: an incomplete write at the head and base a whole
// history read decided a row's credit at leaves the row's attribution, completeness, marker, keys
// and attribution_history_decided as they stand, and writes no stamp of its read, since the row
// stays complete, and sets its read time as the incomplete write would: unread, or stamped where
// GitHub refused the read for good, which the rule arm then offers no more. Every other row takes
// the incomplete write as it always has: incomplete, with no marker, and its keys only where its
// head and base did not move, and with the stamp of the write's read. A write in the row's own
// second at another head, and a complete copy of the head a push replaced, keep the keys to the
// head the row ends with, so the check constraint refuses neither.
func TestAnIncompleteWriteLeavesAProvenRowAsItIs(t *testing.T) {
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
	proven := func(t *testing.T, number int) wholeReadRow {
		t.Helper()
		write(t, "the whole history read", historyWrite(number, &issue, sourceCommitMessage, "h1", "main", start, keys, true))
		row := readWholeReadRow(t, ctx, pool, number)
		if !row.complete || !row.marked || !row.keysAt("h1") || !row.historyDecided() || row.rule != AttributionRuleVersion {
			t.Fatalf("#%d after its whole history read = %+v, want it proven with its keys at h1 at rule %d", number, row, AttributionRuleVersion)
		}
		return row
	}
	stands := func(t *testing.T, why string, got, want wholeReadRow, checked bool) {
		t.Helper()
		want.checked = checked
		if got.complete != want.complete || got.marked != want.marked || got.issue != want.issue || got.source != want.source ||
			!sameText(got.keysHead, want.keysHead) || !slices.Equal(got.trailers, want.trailers) || !slices.Equal(got.mentions, want.mentions) ||
			got.historyDecided() != want.historyDecided() || got.checked != checked {
			t.Errorf("after %s the row = %+v, want it as it stood, %+v", why, got, want)
		}
	}
	applies := func(t *testing.T, why string, got wholeReadRow, keysKept bool) {
		t.Helper()
		if got.complete || got.marked || got.historyDecided() || (got.keysHead != nil) != keysKept || got.rule != AttributionRuleVersion {
			t.Errorf("after %s the row = %+v, want it incomplete, with no marker, keys kept %v, not history decided, at rule %d",
				why, got, keysKept, AttributionRuleVersion)
		}
	}

	t.Run("an incomplete write at the same head and base, then a refresh refused for good", func(t *testing.T) {
		before := proven(t, 951)
		failed := incompleteWrite(951, "h1", "main", start.Add(time.Minute), nil)
		failed.incomplete = EarlierRead{By: "read-951", At: start.Add(time.Minute), Cause: "status 502 for the comparison"}
		write(t, "the incomplete write", failed)
		stands(t, "an incomplete write at the same head and base", readWholeReadRow(t, ctx, pool, 951), before, false)
		if stamp := readIncompleteStamp(t, ctx, pool, 951); stamp != (EarlierRead{}) {
			t.Errorf("#951 after an incomplete write at the same head and base names the read %+v, want none: the row stays complete", stamp)
		}
		refused := start.Add(2 * time.Minute)
		refusal := incompleteWrite(951, "h1", "main", refused, &refused)
		refusal.incomplete = EarlierRead{By: "read-951-again", At: refused, Cause: "status 422 for the comparison"}
		write(t, "the refresh refused for good", refusal)
		stands(t, "a refresh refused for good", readWholeReadRow(t, ctx, pool, 951), before, true)
		if stamp := readIncompleteStamp(t, ctx, pool, 951); stamp != (EarlierRead{}) {
			t.Errorf("#951 after a refresh refused for good names the read %+v, want none: the row stays complete", stamp)
		}
		if offered(t, ctx, pool, 951) {
			t.Error("#951 after a refresh refused for good is offered to the reconcile again")
		}
	})
	t.Run("an incomplete write at a moved head", func(t *testing.T) {
		proven(t, 952)
		failed := incompleteWrite(952, "h2", "main", start.Add(time.Minute), nil)
		failed.incomplete = EarlierRead{By: "read-952", At: start.Add(time.Minute), Cause: "status 502 for the comparison"}
		write(t, "the incomplete write", failed)
		applies(t, "an incomplete write at a moved head", readWholeReadRow(t, ctx, pool, 952), false)
		if stamp := readIncompleteStamp(t, ctx, pool, 952); !sameRead(stamp, failed.incomplete) {
			t.Errorf("#952 after an incomplete write at a moved head names the read %+v, want the write's, %+v", stamp, failed.incomplete)
		}
	})
	t.Run("an incomplete write at the same head with a moved base", func(t *testing.T) {
		proven(t, 953)
		write(t, "the incomplete write", incompleteWrite(953, "h1", "release", start.Add(time.Minute), nil))
		applies(t, "an incomplete write with a moved base", readWholeReadRow(t, ctx, pool, 953), false)
	})
	t.Run("a stored-keys write at one head over a same-second whole read at another", func(t *testing.T) {
		write(t, "the whole read at h2", historyWrite(954, &issue, sourceCommitMessage, "h2", "main", start, keys, true))
		standIn := historyWrite(954, &issue, sourceTitleBody, "h1", "main", start, nil, true)
		write(t, "the stand-in's write at h1", standIn)
		got := readWholeReadRow(t, ctx, pool, 954)
		if got.head != "h1" || got.keysHead != nil || got.historyDecided() {
			t.Errorf("#954 after a same-second stand-in write at another head = %+v, want it at h1 with no keys and not history decided", got)
		}
	})
	t.Run("a title mention after a whole history read", func(t *testing.T) {
		write(t, "the whole read", historyWrite(955, &issue, sourceTitleBody, "h1", "main", start, &commitKeys{trailers: []string{}, mentions: []string{}}, true))
		before := readWholeReadRow(t, ctx, pool, 955)
		write(t, "the incomplete write", incompleteWrite(955, "h1", "main", start.Add(time.Minute), nil))
		stands(t, "an incomplete write over a title mention a whole read decided", readWholeReadRow(t, ctx, pool, 955), before, false)
	})
	t.Run("a whole read that credits no issue", func(t *testing.T) {
		write(t, "the whole read", historyWrite(956, nil, sourceNone, "h1", "main", start, &commitKeys{trailers: []string{}, mentions: []string{}}, true))
		before := readWholeReadRow(t, ctx, pool, 956)
		write(t, "the incomplete write", incompleteWrite(956, "h1", "main", start.Add(time.Minute), nil))
		stands(t, "an incomplete write over a whole read that credits nobody", readWholeReadRow(t, ctx, pool, 956), before, false)
	})
	t.Run("a stored-keys write at the same head and base", func(t *testing.T) {
		proven(t, 957)
		write(t, "the stand-in's write", historyWrite(957, &issue, sourceTitleBody, "h1", "main", start.Add(time.Minute), nil, true))
		before := readWholeReadRow(t, ctx, pool, 957)
		if !before.keysAt("h1") || !before.historyDecided() {
			t.Fatalf("#957 after the stand-in's write = %+v, want its keys kept and history decided", before)
		}
		write(t, "the incomplete write", incompleteWrite(957, "h1", "main", start.Add(2*time.Minute), nil))
		stands(t, "an incomplete write over a stand-in's credit", readWholeReadRow(t, ctx, pool, 957), before, false)
	})
	t.Run("a body trailer after a whole history read", func(t *testing.T) {
		proven(t, 958)
		write(t, "the body trailer's write", historyWrite(958, &other, sourceTitleBody, "h1", "main", start.Add(time.Minute), nil, false))
		if got := readWholeReadRow(t, ctx, pool, 958); !got.keysAt("h1") || got.historyDecided() {
			t.Fatalf("#958 after the body trailer's write = %+v, want its keys kept and not history decided", got)
		}
		write(t, "the incomplete write", incompleteWrite(958, "h1", "main", start.Add(2*time.Minute), nil))
		applies(t, "an incomplete write over a body trailer's credit", readWholeReadRow(t, ctx, pool, 958), true)
	})
	t.Run("a merged row the walk moved to a link since gone", func(t *testing.T) {
		merged := historyWrite(959, &issue, sourceCommitMessage, "h1", "main", start, keys, true)
		merged.State, merged.MergeCommitSHA, merged.MergedAt = "merged", "m959", &start
		write(t, "the merge", merged)
		if _, err := pool.Exec(ctx, moveHeadRow, "acme/widgets", 959, other, string(sourceExternalLink)); err != nil {
			t.Fatalf("the walk's move: %v", err)
		}
		if got := readWholeReadRow(t, ctx, pool, 959); got.historyDecided() || !got.marked {
			t.Fatalf("#959 after the walk's move = %+v, want a fresh marker and not history decided", got)
		}
		gone := incompleteWrite(959, "h1", "main", start.Add(time.Minute), nil)
		gone.State, gone.MergeCommitSHA, gone.MergedAt = "merged", "m959", &start
		write(t, "the incomplete write", gone)
		applies(t, "an incomplete write over the walk's move", readWholeReadRow(t, ctx, pool, 959), true)
	})
	t.Run("a body trailer with no keys whose trailer is gone", func(t *testing.T) {
		write(t, "the body trailer's write", historyWrite(960, &issue, sourceTitleBody, "h1", "main", start, nil, false))
		write(t, "the incomplete write", incompleteWrite(960, "h1", "main", start.Add(time.Minute), nil))
		got := readWholeReadRow(t, ctx, pool, 960)
		applies(t, "an incomplete write over a body trailer's credit with no keys", got, false)
		if got.source != string(sourceTitleBody) {
			t.Errorf("#960 = %+v, want it unproven: an at-risk source with no marker", got)
		}
	})
	t.Run("keys kept under an external link since gone", func(t *testing.T) {
		proven(t, 961)
		write(t, "the link's write", historyWrite(961, &other, sourceExternalLink, "h1", "main", start.Add(time.Minute), nil, false))
		write(t, "the incomplete write", incompleteWrite(961, "h1", "main", start.Add(2*time.Minute), nil))
		if got := readWholeReadRow(t, ctx, pool, 961); got.complete || got.marked {
			t.Errorf("#961 after an incomplete write over the link's credit = %+v, want it incomplete with no marker", got)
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
			"url": "https://github.com/acme/widgets/pull/" + strconv.Itoa(number), "updated_at": updated,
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

// TestTheReconcileReachesEveryUnprovenRow: every open or merged row 20261220230601 leaves unproven,
// an at-risk source and no marker, complete before it or not, is listed by
// ListStalePullRequestHeads, by its unread arm or its rule arm, over as many passes as
// RejudgedHeadsPerPass takes, each listed row stamped as a pass's refresh stamps it. The rule arm
// offers the incomplete rows first; it offers no row of a safe source that rule 14 judged, and no
// closed row.
func TestTheReconcileReachesEveryUnprovenRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	before := migrationBeforeWholeCommitList
	database := storetest.OpenFrom(t, fmt.Sprintf("this tree's runner through %d (before the whole commit list)", before),
		func(databaseURL string) error {
			earlier, err := store.Open(ctx, databaseURL)
			if err != nil {
				return fmt.Errorf("open the database: %w", err)
			}
			defer earlier.Pool.Close()
			return earlier.MigrateThrough(ctx, before)
		})
	pool := database.Pool
	if _, err := pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice');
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
		{"open", "branch", true, true, 14, 5, false},
		{"merged", "external_link", true, true, 14, 5, false},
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
					event_at, checked_at, attribution_rule, attribution_complete)
				values ('acme/widgets', $1, $2, 'main', $3, 'ACME-1', $4, now(), $5, $6, $7)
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
	// Complete rows of a safe source an older rule judged, which the rule arm offers after every
	// incomplete row; their reads are the oldest, so an order by read time alone would offer them
	// first.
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
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	listed := map[int]bool{}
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
			if pass == 1 && older[head.Number] {
				t.Errorf("the first pass offers #%d, a complete row of a safe source, at place %d, before an incomplete row", head.Number, index)
			}
			listed[head.Number] = true
			if err := MarkPullRequestHeadChecked(ctx, pool, head.Repo, head.Number, now, nil); err != nil {
				t.Fatal(err)
			}
		}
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

// migrationBeforeWholeCommitList is the newest migration before 20261220230601, which marks the
// rows a whole read wrote: the schema the release before serves.
const migrationBeforeWholeCommitList = 20261220122548
