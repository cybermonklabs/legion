package delivery

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

const releaseBeforeBranchUpsert = `
		insert into branch_commits (repo, branch, sha, on_branch, checked_at)
		values (lower($1), $2, $3, $4, $5)
		on conflict (repo, branch, sha) do update set on_branch = excluded.on_branch, checked_at = excluded.checked_at
	`

func mustRecordTip(t *testing.T, ctx context.Context, pool *store.Pool, repo, branch, tip string, at time.Time) {
	t.Helper()
	if _, _, err := RecordBranchTip(ctx, pool, repo, branch, tip, at); err != nil {
		t.Fatalf("record %.7s as the tip of %s on %s: %v", tip, branch, repo, err)
	}
}

func requireOnBranch(t *testing.T, ctx context.Context, pool *store.Pool, repo, branch, commit string, want OnBranchFact) EarlierRead {
	t.Helper()
	got, read, err := StoredOnBranch(ctx, pool, repo, branch, commit)
	if err != nil || got != want {
		t.Fatalf("StoredOnBranch(%s, %s, %.7s) = %v, %v; want %v", repo, branch, commit, got, err, want)
	}
	return read
}

func mustStoreUnread(t *testing.T, ctx context.Context, pool *store.Pool, fact MissingFact, reason UnreadReason, failedBy string, cause error) {
	t.Helper()
	if err := StoreUnread(ctx, pool, fact, reason, failedBy, cause); err != nil {
		t.Fatalf("store %s unread as %s: %v", fact, reason, err)
	}
}

func listUnread(t *testing.T, ctx context.Context, pool *store.Pool) []MissingFact {
	t.Helper()
	facts, err := ListUnreadResultsFacts(ctx, pool, 50)
	if err != nil {
		t.Fatalf("list the unread results facts: %v", err)
	}
	return facts
}

func seedReadMergedHead(t *testing.T, ctx context.Context, pool *store.Pool, number int) {
	t.Helper()
	issue := seedHeadIssue(t, ctx, pool, number)
	read := time.Now().Add(-time.Hour).Truncate(time.Microsecond)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "acme/widgets", Number: number, HeadSHA: "5151515151515151515151515151515151515151",
		HeadRef: "legion/" + issue, BaseRef: "main", State: "merged", IssueKey: &issue,
		AttributionSource: "branch", AttributionComplete: true, CheckedAt: &read,
	}); err != nil {
		t.Fatalf("store the read merged head #%d: %v", number, err)
	}
	if staleHeadListed(t, ctx, pool, number) {
		t.Fatalf("the stale heads list #%d before any read failed, want a read row left alone", number)
	}
}

func staleHeadListed(t *testing.T, ctx context.Context, pool *store.Pool, number int) bool {
	t.Helper()
	stale, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
	if err != nil {
		t.Fatalf("list the stale heads: %v", err)
	}
	return slices.ContainsFunc(stale, func(head PullRequestHead) bool { return head.Number == number })
}

func TestAStoredNoAnswersOnlyAtItsTip(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const (
		repo, branch = "acme/widgets", "main"
		firstTip     = "1010101010101010101010101010101010101010"
		laterTip     = "2020202020202020202020202020202020202020"
		commit       = "3030303030303030303030303030303030303030"
		tipless      = "4040404040404040404040404040404040404040"
	)
	at := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	mustRecordTip(t, ctx, pool, repo, branch, firstTip, at)
	if err := RecordCommitOnBranch(ctx, pool, repo, branch, commit, false, firstTip, at); err != nil {
		t.Fatalf("record a no at the first tip: %v", err)
	}
	requireOnBranch(t, ctx, pool, repo, branch, commit, OnBranchNo)

	mustRecordTip(t, ctx, pool, repo, branch, laterTip, at.Add(time.Minute))
	requireOnBranch(t, ctx, pool, repo, branch, commit, OnBranchStale)

	_, err := pool.Exec(ctx, `
		insert into branch_commit_reads (repo, branch, sha, on_branch, read_at) values ($1, $2, $3, false, now())
	`, repo, branch, tipless)
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != pgerrcode.CheckViolation || refused.TableName != "branch_commit_reads" {
		t.Fatalf("a no stored with no compared tip = %v, want branch_commit_reads to refuse it with a check violation", err)
	}
}

func TestAnUnreadOnBranchRowNeverReplacesAYes(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const (
		repo, branch = "acme/widgets", "main"
		tip          = "1111111111111111111111111111111111111111"
		laterTip     = "1212121212121212121212121212121212121212"
		commit       = "1313131313131313131313131313131313131313"
	)
	at := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	if err := RecordCommitOnBranch(ctx, pool, repo, branch, commit, true, tip, at); err != nil {
		t.Fatalf("record a yes: %v", err)
	}
	fact := MissingFact{Kind: FactOnBranch, Repo: repo, Branch: branch, Commit: commit, Tip: laterTip}
	mustStoreUnread(t, ctx, pool, fact, UnreadReadFailed, "delivery-1", errors.New("GitHub answered 502 Bad Gateway"))
	requireOnBranch(t, ctx, pool, repo, branch, commit, OnBranchYes)
	mustStoreUnread(t, ctx, pool, fact, UnreadReadBound, "delivery-2", nil)
	requireOnBranch(t, ctx, pool, repo, branch, commit, OnBranchYes)
	if listed := listUnread(t, ctx, pool); len(listed) != 0 {
		t.Fatalf("the unread results facts = %v, want none: a yes is never stored unread", listed)
	}
}

func TestThePreviousReleasesBranchUpsertCannotChangeAStoredAnswer(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const (
		repo, branch = "acme/widgets", "main"
		tip          = "2121212121212121212121212121212121212121"
		answered     = "2222222222222222222222222222222222222222"
		unread       = "2323232323232323232323232323232323232323"
		oldYes       = "2424242424242424242424242424242424242424"
		oldNo        = "2525252525252525252525252525252525252525"
	)
	at := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	mustRecordTip(t, ctx, pool, repo, branch, tip, at)
	if err := RecordCommitOnBranch(ctx, pool, repo, branch, answered, false, tip, at); err != nil {
		t.Fatalf("record a no at the tip: %v", err)
	}
	mustStoreUnread(t, ctx, pool, MissingFact{Kind: FactOnBranch, Repo: repo, Branch: branch, Commit: unread, Tip: tip},
		UnreadReadFailed, "delivery-7", errors.New("GitHub answered 502 Bad Gateway"))

	for _, onBranch := range []bool{true, false} {
		for _, sha := range []string{answered, unread} {
			if _, err := pool.Exec(ctx, releaseBeforeBranchUpsert, repo, branch, sha, onBranch, at.Add(time.Hour)); err != nil {
				t.Fatalf("run the release before's upsert of %.7s with on_branch %t: %v", sha, onBranch, err)
			}
		}
		requireOnBranch(t, ctx, pool, repo, branch, answered, OnBranchNo)
		read := requireOnBranch(t, ctx, pool, repo, branch, unread, OnBranchUnread)
		if read.Reason != UnreadReadFailed || read.By != "delivery-7" || !strings.Contains(read.Cause, "502") {
			t.Fatalf("the unread row after the release before wrote on_branch %t = %+v, want read_failed by delivery-7 with its 502", onBranch, read)
		}
	}

	for sha, onBranch := range map[string]bool{oldYes: true, oldNo: false} {
		if _, err := pool.Exec(ctx, releaseBeforeBranchUpsert, repo, branch, sha, onBranch, at); err != nil {
			t.Fatalf("run the release before's upsert of %.7s: %v", sha, err)
		}
	}
	requireOnBranch(t, ctx, pool, repo, branch, oldYes, OnBranchYes)
	requireOnBranch(t, ctx, pool, repo, branch, oldNo, OnBranchNone)
}

func TestTheMergedHeadSeedWritesBranchCommitReads(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const base = "integration/138"
	merged := PullRequestHead{
		Repo: "Acme/Widgets", Number: 91, HeadSHA: landedCommit, HeadRef: "legion/INFRA-1691",
		BaseRef: base, State: "merged", AttributionSource: "none", Title: "A change",
		URL: "https://github.com/Acme/Widgets/pull/91", MergeCommitSHA: mergeCommit,
	}
	if err := UpsertPullRequestHead(ctx, pool, nil, merged); err != nil {
		t.Fatalf("store the head of a merged pull request: %v", err)
	}
	requireOnBranch(t, ctx, pool, "acme/widgets", base, mergeCommit, OnBranchYes)

	open := merged
	open.Number, open.State, open.MergeCommitSHA = 92, "open", unaskedCommit
	if err := UpsertPullRequestHead(ctx, pool, nil, open); err != nil {
		t.Fatalf("store the head of an open pull request: %v", err)
	}
	unread := merged
	unread.Number, unread.MergeCommitSHA = 93, ""
	if err := UpsertPullRequestHead(ctx, pool, nil, unread); err != nil {
		t.Fatalf("store the head of a merge whose merge commit nobody read: %v", err)
	}
	var reads, legacy int
	if err := pool.QueryRow(ctx, `
		select (select count(*) from branch_commit_reads where repo = 'acme/widgets' and branch = $1),
			(select count(*) from branch_commits where repo = 'acme/widgets' and branch = $1)
	`, base).Scan(&reads, &legacy); err != nil {
		t.Fatalf("count the answers stored about %s: %v", base, err)
	}
	if reads != 1 || legacy != 0 {
		t.Fatalf("answers about %s: %d in branch_commit_reads and %d in branch_commits, want the merge's own yes in branch_commit_reads alone",
			base, reads, legacy)
	}
}

func TestABranchTipNeverMovesBack(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const (
		repo, branch = "acme/widgets", "main"
		older        = "3131313131313131313131313131313131313131"
		newer        = "3232323232323232323232323232323232323232"
		newest       = "3333333333333333333333333333333333333333"
	)
	at := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	stored := func() string {
		t.Helper()
		var tip string
		if err := pool.QueryRow(ctx, `select tip from branch_tips where repo = $1 and branch = $2`, repo, branch).Scan(&tip); err != nil {
			t.Fatalf("read the stored tip: %v", err)
		}
		return tip
	}
	mustRecordTip(t, ctx, pool, "Acme/Widgets", branch, newer, at.Add(time.Minute))
	mustRecordTip(t, ctx, pool, repo, branch, older, at)
	if tip := stored(); tip != newer {
		t.Fatalf("the tip after a late older push = %.7s, want %.7s", tip, newer)
	}
	mustRecordTip(t, ctx, pool, repo, branch, newest, at.Add(2*time.Minute))
	if tip := stored(); tip != newest {
		t.Fatalf("the tip after a newer push = %.7s, want %.7s", tip, newest)
	}
}

func TestRecordBranchTipReportsTheStoredTip(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const (
		repo, branch = "acme/widgets", "main"
		older        = "3434343434343434343434343434343434343434"
		newer        = "3535353535353535353535353535353535353535"
	)
	at := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	if current, accepted, err := RecordBranchTip(ctx, pool, repo, branch, newer, at.Add(time.Minute)); err != nil || current != newer || !accepted {
		t.Fatalf("the first push = %.7s, %t, %v; want %.7s accepted", current, accepted, err, newer)
	}
	if current, accepted, err := RecordBranchTip(ctx, pool, repo, branch, older, at); err != nil || current != newer || accepted {
		t.Fatalf("an older push = %.7s, %t, %v; want the stored %.7s and not accepted", current, accepted, err, newer)
	}
}

func TestStoreUnreadWritesEachKindsHome(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	facts := []MissingFact{
		{Kind: FactDefaultBranch, Repo: "acme/widgets"},
		{Kind: FactCommitPulls, Repo: "acme/widgets", Commit: "4141414141414141414141414141414141414141"},
		{Kind: FactPullRequest, Repo: "acme/widgets", Number: 46},
		{Kind: FactOnBranch, Repo: "acme/widgets", Branch: "main", Commit: "4242424242424242424242424242424242424242", Tip: "4343434343434343434343434343434343434343"},
		{Kind: FactHolds, Repo: "acme/widgets", Commit: "4444444444444444444444444444444444444444", Merge: "4545454545454545454545454545454545454545"},
	}
	seedReadMergedHead(t, ctx, pool, 46)
	for _, fact := range facts {
		mustStoreUnread(t, ctx, pool, fact, UnreadReadBound, "delivery-3", nil)
	}
	if listed := listUnread(t, ctx, pool); !slices.Equal(listed, facts) {
		t.Fatalf("the unread results facts = %v, want %v, oldest first", listed, facts)
	}
	if staleHeadListed(t, ctx, pool, 46) {
		t.Fatalf("the stale heads list #%d, want its merge state left to the home that keeps the reason", 46)
	}
}

func TestStoreUnreadKeepsItsReason(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const (
		commit, merge, tip = "4646464646464646464646464646464646464646", "4747474747474747474747474747474747474747", "4848484848484848484848484848484848484848"
	)
	for _, reason := range []UnreadReason{UnreadReadBound, UnreadReadFailed} {
		var cause error
		if reason == UnreadReadFailed {
			cause = errors.New("GitHub answered 502 Bad Gateway")
		}
		repo, failedBy := "acme/"+strings.ReplaceAll(string(reason), "_", "-"), "delivery-"+string(reason)
		for _, fact := range []MissingFact{
			{Kind: FactDefaultBranch, Repo: repo},
			{Kind: FactCommitPulls, Repo: repo, Commit: commit},
			{Kind: FactOnBranch, Repo: repo, Branch: "main", Commit: commit, Tip: tip},
			{Kind: FactHolds, Repo: repo, Commit: commit, Merge: merge},
			{Kind: FactPullRequest, Repo: repo, Number: 48},
		} {
			mustStoreUnread(t, ctx, pool, fact, reason, failedBy, cause)
		}
		kept := func(home string, read EarlierRead) {
			t.Helper()
			wantCause := reason == UnreadReadFailed
			if read.Reason != reason || read.By != failedBy || (read.Cause != "") != wantCause || wantCause && !strings.Contains(read.Cause, "502") {
				t.Errorf("%s of %s kept %+v, want %s by %s, with the failure only where the read failed", home, repo, read, reason, failedBy)
			}
		}
		branch, found, err := StoredDefaultBranch(ctx, pool, repo)
		if err != nil || !found {
			t.Fatalf("read the default branch row of %s: %v, %v", repo, found, err)
		}
		kept("repository_default_branches", branch.Unread)
		_, onBranch, err := StoredOnBranch(ctx, pool, repo, "main", commit)
		if err != nil {
			t.Fatalf("read the branch row of %s: %v", repo, err)
		}
		kept("branch_commit_reads", onBranch)
		coverage, err := StoredCommitPullCoverage(ctx, pool, repo, []string{commit})
		if err != nil {
			t.Fatalf("read the coverage of %s: %v", repo, err)
		}
		kept("commit_pull_coverage", coverage[commit].Unread)
		var stored, by string
		var failure *string
		if err := pool.QueryRow(ctx, `
			select unread_reason, failure, failed_by from commit_holds_unread where repo = $1 and commit_sha = $2 and merge_sha = $3
		`, repo, commit, merge).Scan(&stored, &failure, &by); err != nil {
			t.Fatalf("read the unread pair of %s: %v", repo, err)
		}
		kept("commit_holds_unread", EarlierRead{Reason: UnreadReason(stored), By: by, Cause: valueOf(failure)})
		if err := pool.QueryRow(ctx, `
			select unread_reason, failure, failed_by from pull_request_merge_unread where repo = $1 and number = 48
		`, repo).Scan(&stored, &failure, &by); err != nil {
			t.Fatalf("read the unread merge state of %s: %v", repo, err)
		}
		kept("pull_request_merge_unread", EarlierRead{Reason: UnreadReason(stored), By: by, Cause: valueOf(failure)})
	}

	fact := MissingFact{Kind: FactDefaultBranch, Repo: "acme/mismatched"}
	if err := StoreUnread(ctx, pool, fact, UnreadReadFailed, "delivery-9", nil); err == nil {
		t.Error("a failed read stored with no cause, want it refused")
	}
	if err := StoreUnread(ctx, pool, fact, UnreadReadBound, "delivery-9", errors.New("GitHub answered 502 Bad Gateway")); err == nil {
		t.Error("a read past the bound stored with a cause, want it refused")
	}
}

func TestResolveWritesEachMissingFact(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	t.Run("default branch", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		fake := newFakeGitHub(t)
		fake.handle("GET /repos/acme/widgets", func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, map[string]any{"full_name": repo, "default_branch": "trunk"})
		})
		reads := &FactReads{Pool: pool, GitHub: fake.newTestClient(), Attributor: NewAttributor()}
		if err := reads.Resolve(ctx, MissingFact{Kind: FactDefaultBranch, Repo: repo}); err != nil {
			t.Fatalf("resolve the default branch: %v", err)
		}
		if stored, found, err := StoredDefaultBranch(ctx, pool, repo); err != nil || !found || stored.Branch != "trunk" {
			t.Fatalf("the stored default branch = %+v, %v, %v; want trunk", stored, found, err)
		}
	})
	t.Run("commit pull requests", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		const commit = "5252525252525252525252525252525252525252"
		fake := newFakeGitHub(t)
		fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, []any{})
		})
		reads := &FactReads{Pool: pool, GitHub: fake.newTestClient(), Attributor: NewAttributor()}
		if err := reads.Resolve(ctx, MissingFact{Kind: FactCommitPulls, Repo: repo, Commit: commit}); err != nil {
			t.Fatalf("resolve the commit's pull requests: %v", err)
		}
		if coverage, err := StoredCommitPullCoverage(ctx, pool, repo, []string{commit}); err != nil || !coverage[commit].Read {
			t.Fatalf("the stored coverage of %.7s = %+v, %v; want read", commit, coverage, err)
		}
	})
	t.Run("pull request", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		issue := seedHeadIssue(t, ctx, pool, 66)
		const (
			number = 66
			head   = "5353535353535353535353535353535353535353"
			merged = "5454545454545454545454545454545454545454"
		)
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: repo, Number: number, HeadSHA: head, HeadRef: "legion/" + issue, BaseRef: "main", State: "open",
		}); err != nil {
			t.Fatalf("store the open head whose merge the store missed: %v", err)
		}
		pull := map[string]any{
			"number": number, "title": "The work", "body": "", "commits": 1,
			"html_url": "https://github.com/acme/widgets/pull/66",
			"state":    "closed", "merged": true, "merged_at": "2026-12-01T00:00:00Z", "merge_commit_sha": merged,
			"updated_at": "2026-12-01T00:00:00Z",
			"head":       map[string]any{"ref": "topic", "sha": head, "repo": map[string]any{"full_name": repo}},
			"base":       map[string]any{"ref": "main"},
		}
		fake := newFakeGitHub(t)
		fake.handle("GET /repos/acme/widgets/pulls/66", func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, pull) })
		var historyStatus atomic.Int32
		var historyReads atomic.Int32
		fake.handle("GET /repos/acme/widgets/pulls/66/commits", func(w http.ResponseWriter, _ *http.Request) {
			historyReads.Add(1)
			if status := int(historyStatus.Load()); status != http.StatusOK {
				w.WriteHeader(status)
				mustEncode(t, w, map[string]string{"message": http.StatusText(status)})
				return
			}
			mustEncode(t, w, commitsJSON([]githubapp.Commit{{SHA: head, Message: "The work\n\nDispatch: " + issue}}))
		})
		reads := &FactReads{Pool: pool, GitHub: fake.newTestClient(), Attributor: NewAttributor().WithPageWaits(noPageWaits{})}
		fact := MissingFact{Kind: FactPullRequest, Repo: repo, Number: number}
		for _, status := range []int{http.StatusForbidden, http.StatusNotFound, http.StatusBadGateway} {
			mustStoreUnread(t, ctx, pool, fact, UnreadReadBound, "delivery-66", nil)
			historyStatus.Store(int32(status))
			before := historyReads.Load()
			if err := reads.Resolve(WithReadID(ctx, "reconcile-66"), fact); err != nil {
				t.Fatalf("resolve after history HTTP %d: %v; want nil: the pull request's read answered its merge state, and the history failure stays on the head row", status, err)
			}
			if calls := historyReads.Load() - before; status != http.StatusBadGateway && calls != 1 {
				t.Errorf("history HTTP %d was asked %d times, want once", status, calls)
			}
			if listed := listUnread(t, ctx, pool); len(listed) != 0 {
				t.Fatalf("history HTTP %d left the unread results facts %v, want none: the pull request's read answered the merge state, whatever its history read answered", status, listed)
			}
			var complete bool
			var by, cause *string
			if err := pool.QueryRow(ctx, `select attribution_complete, attribution_incomplete_by, attribution_incomplete_cause
				from pull_request_heads where repo = $1 and number = $2`, repo, number).Scan(&complete, &by, &cause); err != nil {
				t.Fatalf("read #%d after history HTTP %d: %v", number, status, err)
			}
			if complete || by == nil || *by != "reconcile-66" || cause == nil || !strings.Contains(*cause, strconv.Itoa(status)) {
				t.Fatalf("history HTTP %d left #%d complete %t, stamped by %v for %v; want it incomplete, stamped by reconcile-66 with the history failure, which the store-only reader names",
					status, number, complete, by, cause)
			}
			if stored, found, err := MergedPullRequestOf(ctx, pool, repo, number, HeadAnswers{}); err != nil || !found || stored.MergeCommitSHA != merged {
				t.Fatalf("the stored merge of #%d after history HTTP %d = %+v, %v, %v; want merged as %.7s", number, status, stored, found, err, merged)
			}
		}
		mustStoreUnread(t, ctx, pool, fact, UnreadReadBound, "delivery-66", nil)
		historyStatus.Store(http.StatusOK)
		before := historyReads.Load()
		if err := reads.Resolve(ctx, fact); err != nil {
			t.Fatalf("resolve the merge state of #%d: %v", number, err)
		}
		if calls := historyReads.Load() - before; calls != 1 {
			t.Errorf("after GitHub answered the history, the writer made %d history calls, want one", calls)
		}
		if stored, found, err := MergedPullRequestOf(ctx, pool, repo, number, HeadAnswers{}); err != nil || !found || stored.MergeCommitSHA != merged {
			t.Fatalf("the stored merge of #%d = %+v, %v, %v; want merged as %.7s", number, stored, found, err, merged)
		}
		if listed := listUnread(t, ctx, pool); len(listed) != 0 {
			t.Errorf("the unread results facts after a successful history read = %v, want none", listed)
		}
	})
	t.Run("on branch", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		const (
			tip  = "5555555555555555555555555555555555555555"
			held = "5656565656565656565656565656565656565656"
			away = "5757575757575757575757575757575757575757"
		)
		var tipReads atomic.Int32
		fake := newFakeGitHub(t)
		fake.handle("GET /repos/acme/widgets/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
			tipReads.Add(1)
			mustEncode(t, w, map[string]any{"ref": "refs/heads/main", "object": map[string]any{"sha": tip}})
		})
		fake.handle("GET /repos/acme/widgets/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
			switch r.PathValue("basehead") {
			case tip + "..." + held:
				mustEncode(t, w, map[string]any{"status": "behind"})
			case tip + "..." + away:
				mustEncode(t, w, map[string]any{"status": "diverged"})
			default:
				t.Errorf("an unexpected comparison: %s", r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}
		})
		reads := &FactReads{Pool: pool, GitHub: fake.newTestClient(), Attributor: NewAttributor()}
		for _, commit := range []string{held, away} {
			if err := reads.Resolve(ctx, MissingFact{Kind: FactOnBranch, Repo: repo, Branch: "main", Commit: commit}); err != nil {
				t.Fatalf("resolve whether main holds %.7s: %v", commit, err)
			}
		}
		requireOnBranch(t, ctx, pool, repo, "main", held, OnBranchYes)
		requireOnBranch(t, ctx, pool, repo, "main", away, OnBranchNo)
		if got := tipReads.Load(); got != 1 {
			t.Fatalf("reads of main's tip = %d, want one: the second fact reads the tip the first stored", got)
		}
	})
	t.Run("holds", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		const (
			commit = "5858585858585858585858585858585858585858"
			merge  = "5959595959595959595959595959595959595959"
		)
		fake := newFakeGitHub(t)
		fake.handle("GET /repos/acme/widgets/compare/"+commit+"..."+merge, func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, map[string]any{"status": "behind"})
		})
		reads := &FactReads{Pool: pool, GitHub: fake.newTestClient(), Attributor: NewAttributor()}
		if err := reads.Resolve(ctx, MissingFact{Kind: FactHolds, Repo: repo, Commit: commit, Merge: merge}); err != nil {
			t.Fatalf("resolve whether %.7s holds %.7s: %v", commit, merge, err)
		}
		if answer, found, err := StoredCommitHolds(ctx, pool, repo, commit, merge); err != nil || !found || answer != Holds {
			t.Fatalf("the stored answer = %v, %v, %v; want holds", answer, found, err)
		}
	})
}

func TestResolveStoresARefusalAndNoUnreadRow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		mustEncode(t, w, map[string]any{"message": "Not Found"})
	})
	reads := &FactReads{Pool: pool, GitHub: fake.newTestClient(), Attributor: NewAttributor()}
	if err := reads.Resolve(ctx, MissingFact{Kind: FactDefaultBranch, Repo: "acme/widgets"}); !errors.Is(err, ErrFactRefused) {
		t.Fatalf("resolve the default branch GitHub answers 404 for = %v, want %v", err, ErrFactRefused)
	}
	stored, found, err := StoredDefaultBranch(ctx, pool, "acme/widgets")
	if err != nil || !found || stored.RefusedCause == "" || stored.Branch != "" || stored.Unread.Reason != "" {
		t.Fatalf("the stored default branch = %+v, %v, %v; want GitHub's refusal and nothing else", stored, found, err)
	}
	if listed := listUnread(t, ctx, pool); len(listed) != 0 {
		t.Fatalf("the unread results facts = %v, want none: a refusal is an answer", listed)
	}
}

// GitHub's refusal of a fact's read proves one of three things, and Resolve stores which in the
// fact's home: the App cannot read the repository (a 403, or no installation), the pull request or
// branch does not exist (the pull request's 404, or no branch of the name), or a commit is not in
// the repository (a compare's or a commit's pull requests' 404). GitHub answers that 404 for a
// repository the App cannot see too, so it is the commit's only where GitHub answers a read of the
// repository itself; where GitHub refuses that read too, the App cannot read the repository. The
// fake answers the repository's read on every row, 200 where GitHub can read the repository and
// 404 where it cannot, and counts it: each 404 of a commit sends that read once, and no other row
// sends it.
func TestResolveStoresWhatEachRefusalProves(t *testing.T) {
	t.Parallel()
	const (
		repo   = "acme/widgets"
		tip    = "9191919191919191919191919191919191919191"
		commit = "9292929292929292929292929292929292929292"
		merge  = "9393939393939393939393939393939393939393"
	)
	pulls := MissingFact{Kind: FactCommitPulls, Repo: repo, Commit: commit}
	pull := MissingFact{Kind: FactPullRequest, Repo: repo, Number: 91}
	onBranch := MissingFact{Kind: FactOnBranch, Repo: repo, Branch: "main", Commit: commit}
	holds := MissingFact{Kind: FactHolds, Repo: repo, Commit: commit, Merge: merge}
	for _, tc := range []struct {
		name      string
		fact      MissingFact
		storedTip bool
		path      string
		status    int
		readable  bool
		want      string
		probes    int32
	}{
		{"a commit's pull requests answered 403", pulls, false, "/repos/acme/widgets/commits/" + commit + "/pulls", http.StatusForbidden, true, "repository_unreadable", 0},
		{"a commit's pull requests answered 404 in a repository GitHub answers", pulls, false, "/repos/acme/widgets/commits/" + commit + "/pulls", http.StatusNotFound, true, "commit_not_found", 1},
		{"a commit's pull requests answered 404 in a repository GitHub refuses too", pulls, false, "/repos/acme/widgets/commits/" + commit + "/pulls", http.StatusNotFound, false, "repository_unreadable", 1},
		{"a pull request answered 404", pull, false, "/repos/acme/widgets/pulls/91", http.StatusNotFound, true, "pull_request_or_branch_not_found", 0},
		{"a pull request answered 403", pull, false, "/repos/acme/widgets/pulls/91", http.StatusForbidden, true, "repository_unreadable", 0},
		{"a branch GitHub does not have", onBranch, false, "/repos/acme/widgets/git/ref/heads/main", http.StatusNotFound, true, "pull_request_or_branch_not_found", 0},
		{"an on-branch compare answered 404 in a repository GitHub answers", onBranch, true, "/repos/acme/widgets/compare/" + tip + "..." + commit, http.StatusNotFound, true, "commit_not_found", 1},
		{"an on-branch compare answered 404 in a repository GitHub refuses too", onBranch, true, "/repos/acme/widgets/compare/" + tip + "..." + commit, http.StatusNotFound, false, "repository_unreadable", 1},
		{"an on-branch compare answered 403", onBranch, true, "/repos/acme/widgets/compare/" + tip + "..." + commit, http.StatusForbidden, true, "repository_unreadable", 0},
		{"a merge-hold compare answered 404 in a repository GitHub answers", holds, false, "/repos/acme/widgets/compare/" + commit + "..." + merge, http.StatusNotFound, true, "commit_not_found", 1},
		{"a merge-hold compare answered 404 in a repository GitHub refuses too", holds, false, "/repos/acme/widgets/compare/" + commit + "..." + merge, http.StatusNotFound, false, "repository_unreadable", 1},
		{"a merge-hold compare answered 403", holds, false, "/repos/acme/widgets/compare/" + commit + "..." + merge, http.StatusForbidden, true, "repository_unreadable", 0},
		{"a merge-hold read of a repository with no installation", holds, false, "", 0, false, "repository_unreadable", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			if tc.storedTip {
				mustRecordTip(t, ctx, pool, repo, "main", tip, time.Now())
			}
			fake := newFakeGitHub(t)
			var probes atomic.Int32
			fake.handle("GET /repos/acme/widgets", func(w http.ResponseWriter, _ *http.Request) {
				probes.Add(1)
				if !tc.readable {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"message":"Not Found"}`))
					return
				}
				mustEncode(t, w, map[string]any{"full_name": repo, "default_branch": "main"})
			})
			if tc.path == "" {
				fake.answerInstallation(repo, http.StatusNotFound)
			} else {
				fake.handle("GET "+tc.path, func(w http.ResponseWriter, _ *http.Request) {
					http.Error(w, http.StatusText(tc.status), tc.status)
				})
			}
			reads := &FactReads{Pool: pool, GitHub: fake.newTestClient(), Attributor: NewAttributor()}
			if err := reads.Resolve(WithReadID(ctx, "repair-91"), tc.fact); !errors.Is(err, ErrFactRefused) {
				t.Fatalf("resolve %s: %v, want a refusal", tc.fact, err)
			}
			if got := storedRefusal(t, ctx, pool, tc.fact); got != tc.want {
				t.Errorf("the stored refusal of %s = %q, want %q", tc.fact, got, tc.want)
			}
			if got := probes.Load(); got != tc.probes {
				t.Errorf("resolve %s read the repository %d times, want %d", tc.fact, got, tc.probes)
			}
		})
	}
}

// A 404 for a commit is the commit's or the repository's only by what GitHub answers the read of
// the repository after it. A read of the repository that fails otherwise proves neither: a 5xx, a
// rate limit, or a send the send allowance's permit refuses. Resolve then stores no refusal, of the
// fact or of the repository, and answers the read's own failure, so a refused permit stays its
// caller's stop (ErrSendAllowanceSpent) and sends nothing.
func TestARepositoryReadThatFailsAfterA404ProvesNoRefusal(t *testing.T) {
	t.Parallel()
	const (
		repo   = "acme/widgets"
		commit = "9696969696969696969696969696969696969696"
		merge  = "9797979797979797979797979797979797979797"
	)
	pulls := MissingFact{Kind: FactCommitPulls, Repo: repo, Commit: commit}
	holds := MissingFact{Kind: FactHolds, Repo: repo, Commit: commit, Merge: merge}
	pullsPath := "/repos/acme/widgets/commits/" + commit + "/pulls"
	comparePath := "/repos/acme/widgets/compare/" + commit + "..." + merge
	serverError := func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"message":"Server Error"}`))
	}
	rateLimited := func(w http.ResponseWriter) {
		w.Header().Set("X-Ratelimit-Remaining", "0")
		w.Header().Set("X-Ratelimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"API rate limit exceeded for installation ID 1."}`))
	}
	for _, tc := range []struct {
		name  string
		fact  MissingFact
		path  string
		probe func(http.ResponseWriter)
	}{
		{"a merge-hold compare's 404, then a 500 for the repository", holds, comparePath, serverError},
		{"a merge-hold compare's 404, then a rate limit for the repository", holds, comparePath, rateLimited},
		{"a merge-hold compare's 404, then a permit refused for the repository", holds, comparePath, nil},
		{"a commit's pull requests' 404, then a 500 for the repository", pulls, pullsPath, serverError},
		{"a commit's pull requests' 404, then a permit refused for the repository", pulls, pullsPath, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			fake := newFakeGitHub(t)
			var answered atomic.Bool
			var probes atomic.Int32
			fake.handle("GET "+tc.path, func(w http.ResponseWriter, _ *http.Request) {
				answered.Store(true)
				http.Error(w, "Not Found", http.StatusNotFound)
			})
			fake.handle("GET /repos/acme/widgets", func(w http.ResponseWriter, _ *http.Request) {
				probes.Add(1)
				if tc.probe == nil {
					t.Errorf("the read of %s was sent past a refused permit", repo)
					serverError(w)
					return
				}
				tc.probe(w)
			})
			spent := tc.probe == nil
			permit := func(context.Context) error {
				if spent && answered.Load() {
					return &AllowanceSpentError{Name: "the test's share", FreeAt: time.Now().Add(time.Hour)}
				}
				return nil
			}
			reads := &FactReads{Pool: pool, GitHub: fake.newTestClient(), Attributor: NewAttributor()}
			err := reads.Resolve(githubapp.WithRESTRequestPermit(WithReadID(ctx, "repair-96"), permit), tc.fact)
			if err == nil || errors.Is(err, ErrFactRefused) {
				t.Fatalf("resolve %s: %v, want a failed read that is no refusal", tc.fact, err)
			}
			if kind, refused := RefusalOf(err); refused {
				t.Errorf("resolve %s: %v, which names the refusal %s; want none, since the read of the repository proved nothing", tc.fact, err, kind)
			}
			if spent && !errors.Is(err, ErrSendAllowanceSpent) {
				t.Errorf("resolve %s: %v, want the share's refusal (ErrSendAllowanceSpent)", tc.fact, err)
			}
			if got := refusalIfStored(t, ctx, pool, tc.fact); got != "" {
				t.Errorf("the home of %s stores the refusal %q, want none", tc.fact, got)
			}
			if cause := repositoryRefusedCause(t, ctx, pool, repo); cause != "" {
				t.Errorf("%s is recorded refused (%q), want not", repo, cause)
			}
			want := int32(1)
			if spent {
				want = 0
			}
			if got := probes.Load(); got != want {
				t.Errorf("resolve %s read the repository %d times, want %d", tc.fact, got, want)
			}
		})
	}
}

// GitHub's 404 for page 2 or later of a commit's pull requests follows page 1's answer for the
// commit, so it proves nothing about the commit or the repository: the listing is incomplete.
// Resolve stores no refusal and sends no read of the repository.
func TestA404OnALaterPageOfACommitsPullRequestsIsNoRefusal(t *testing.T) {
	t.Parallel()
	const (
		repo   = "acme/widgets"
		commit = "9898989898989898989898989898989898989898"
	)
	fact := MissingFact{Kind: FactCommitPulls, Repo: repo, Commit: commit}
	pool, ctx := deliveryTestPool(t)
	fake := newFakeGitHub(t)
	var pages, probes atomic.Int32
	fake.handle("GET /repos/acme/widgets/commits/"+commit+"/pulls", func(w http.ResponseWriter, r *http.Request) {
		pages.Add(1)
		if r.URL.Query().Get("page") == "2" {
			http.Error(w, "Not Found", http.StatusNotFound)
			return
		}
		githubtest.LinkNextPage(w, r, 2)
		_, _ = w.Write([]byte(`[]`))
	})
	fake.handle("GET /repos/acme/widgets", func(w http.ResponseWriter, _ *http.Request) {
		probes.Add(1)
		mustEncode(t, w, map[string]any{"full_name": repo, "default_branch": "main"})
	})
	reads := &FactReads{Pool: pool, GitHub: fake.newTestClient(), Attributor: NewAttributor()}
	err := reads.Resolve(WithReadID(ctx, "repair-98"), fact)
	if err == nil || errors.Is(err, ErrFactRefused) {
		t.Fatalf("resolve %s: %v, want a failed read that is no refusal", fact, err)
	}
	if got := pages.Load(); got != 2 {
		t.Errorf("resolve %s asked %d pages, want 2", fact, got)
	}
	if !strings.Contains(err.Error(), "page 2") {
		t.Errorf("resolve %s: %v, want the page GitHub answered 404 for named", fact, err)
	}
	if got := refusalIfStored(t, ctx, pool, fact); got != "" {
		t.Errorf("the home of %s stores the refusal %q, want none", fact, got)
	}
	if got := probes.Load(); got != 0 {
		t.Errorf("resolve %s read the repository %d times, want none", fact, got)
	}
}

// refusalIfStored is the refusal fact's home stores, or "" where it stores no refusal.
func refusalIfStored(t *testing.T, ctx context.Context, pool *store.Pool, fact MissingFact) string {
	t.Helper()
	var query string
	args := []any{fact.Repo}
	switch fact.Kind {
	case FactCommitPulls:
		query, args = `select refusal from commit_pull_coverage where repo = lower($1) and sha = $2 and unread_reason = 'read_refused'`, append(args, fact.Commit)
	case FactHolds:
		query, args = `select refusal from commit_holds_unread where repo = lower($1) and commit_sha = $2 and merge_sha = $3 and unread_reason = 'read_refused'`, append(args, fact.Commit, fact.Merge)
	default:
		t.Fatalf("no home of %s is read here", fact)
	}
	var refusal *string
	if err := pool.QueryRow(ctx, query, args...).Scan(&refusal); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ""
		}
		t.Fatalf("read the stored refusal of %s: %v", fact, err)
	}
	return cmp.Or(valueOf(refusal), "a refusal of no kind")
}

// repositoryRefusedCause is the refusal repository_default_branches records of repo, or "".
func repositoryRefusedCause(t *testing.T, ctx context.Context, pool *store.Pool, repo string) string {
	t.Helper()
	var cause *string
	if err := pool.QueryRow(ctx, `select refused_cause from repository_default_branches where repo = lower($1)`, repo).Scan(&cause); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ""
		}
		t.Fatalf("read whether %s is recorded refused: %v", repo, err)
	}
	return valueOf(cause)
}

func storedRefusal(t *testing.T, ctx context.Context, pool *store.Pool, fact MissingFact) string {
	t.Helper()
	var query string
	args := []any{fact.Repo}
	switch fact.Kind {
	case FactCommitPulls:
		query, args = `select unread_reason, refusal from commit_pull_coverage where repo = lower($1) and sha = $2`, append(args, fact.Commit)
	case FactPullRequest:
		query, args = `select unread_reason, refusal from pull_request_merge_unread where repo = lower($1) and number = $2`, append(args, fact.Number)
	case FactOnBranch:
		query, args = `select unread_reason, refusal from branch_commit_reads where repo = lower($1) and branch = $2 and sha = $3`, append(args, fact.Branch, fact.Commit)
	case FactHolds:
		query, args = `select unread_reason, refusal from commit_holds_unread where repo = lower($1) and commit_sha = $2 and merge_sha = $3`, append(args, fact.Commit, fact.Merge)
	default:
		t.Fatalf("no home of %s keeps a refusal", fact)
	}
	var reason, refusal *string
	if err := pool.QueryRow(ctx, query, args...).Scan(&reason, &refusal); err != nil {
		t.Fatalf("read the stored refusal of %s: %v", fact, err)
	}
	if reason == nil || *reason != string(ReadRefused) {
		t.Fatalf("the home of %s holds the reason %v, want %s", fact, reason, ReadRefused)
	}
	return valueOf(refusal)
}

func TestASuccessfulReadMovesTheUnreadPairIntoCommitHolds(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const (
		repo   = "acme/widgets"
		commit = "6060606060606060606060606060606060606060"
		merge  = "6161616161616161616161616161616161616161"
	)
	pair := MissingFact{Kind: FactHolds, Repo: repo, Commit: commit, Merge: merge}
	mustStoreUnread(t, ctx, pool, pair, UnreadReadBound, "delivery-4", nil)
	if listed := listUnread(t, ctx, pool); !slices.Equal(listed, []MissingFact{pair}) {
		t.Fatalf("the unread results facts = %v, want the pair", listed)
	}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/compare/"+commit+"..."+merge, func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"status": "behind"})
	})
	if answer, err := ReadCommitHolds(ctx, pool, fake.newTestClient(), repo, commit, merge, time.Now()); err != nil || answer != Holds {
		t.Fatalf("ReadCommitHolds = %v, %v; want holds", answer, err)
	}
	if answer, found, err := StoredCommitHolds(ctx, pool, repo, commit, merge); err != nil || !found || answer != Holds {
		t.Fatalf("the stored answer = %v, %v, %v; want holds", answer, found, err)
	}
	if count := unreadPairs(t, ctx, pool, repo, commit, merge); count != 0 {
		t.Fatalf("commit_holds_unread holds %d rows of the pair after its read, want none", count)
	}
}

func unreadPairs(t *testing.T, ctx context.Context, pool *store.Pool, repo, commit, merge string) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(ctx, `
		select count(*) from commit_holds_unread where repo = $1 and commit_sha = $2 and merge_sha = $3
	`, repo, commit, merge).Scan(&count); err != nil {
		t.Fatalf("count the unread rows of the pair: %v", err)
	}
	return count
}

func TestAFailedMoveLeavesTheUnreadPair(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	const (
		repo   = "acme/widgets"
		commit = "6262626262626262626262626262626262626262"
		merge  = "6363636363636363636363636363636363636363"
	)
	mustStoreUnread(t, ctx, database.Pool, MissingFact{Kind: FactHolds, Repo: repo, Commit: commit, Merge: merge}, UnreadReadBound, "delivery-5", nil)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/compare/"+commit+"..."+merge, func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"status": "behind"})
	})
	bounded := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["lock_timeout"] = "200ms"
	})

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the conflicting writer: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `
		insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at) values ($1, $2, $3, false, now())
	`, repo, commit, merge); err != nil {
		t.Fatalf("hold a conflicting answer: %v", err)
	}
	_, err = ReadCommitHolds(ctx, bounded.Pool, fake.newTestClient(), repo, commit, merge, time.Now())
	var timedOut *pgconn.PgError
	if !errors.As(err, &timedOut) || timedOut.Code != pgerrcode.LockNotAvailable {
		t.Fatalf("ReadCommitHolds behind a held answer = %v, want its store to give up on the lock timeout", err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("roll back the conflicting writer: %v", err)
	}
	if _, found, err := StoredCommitHolds(ctx, database.Pool, repo, commit, merge); err != nil || found {
		t.Fatalf("a stored answer after the failed move = %v, %v; want none", found, err)
	}
	if count := unreadPairs(t, ctx, database.Pool, repo, commit, merge); count != 1 {
		t.Fatalf("commit_holds_unread holds %d rows of the pair after the failed move, want its one row", count)
	}
}

func TestAReadCapStopsAtItsBoundAndSaysSo(t *testing.T) {
	t.Parallel()
	reads := NewReadCap(2)
	if reads.Reached() {
		t.Fatal("a fresh cap reports its bound reached")
	}
	for take := range 2 {
		if !reads.Take() {
			t.Fatalf("take %d of a cap of 2 refused", take+1)
		}
	}
	if reads.Reached() {
		t.Fatal("a cap whose reads are all taken reports its bound reached before a take was refused")
	}
	if reads.Take() || !reads.Reached() {
		t.Fatal("the third take of a cap of 2 was not refused and reported")
	}
	unbounded := NewReadCap(0)
	for take := range 100 {
		if !unbounded.Take() {
			t.Fatalf("take %d of a cap of 0, no cap, refused", take+1)
		}
	}
	if unbounded.Reached() {
		t.Fatal("a cap of 0, no cap, reports its bound reached")
	}
}

func TestTheWriterBoundCounterIsOnePerRegistry(t *testing.T) {
	t.Parallel()
	registry := &metrics.Registry{}
	if first, again := ResultsWriterBound(registry), ResultsWriterBound(registry); first == nil || first != again {
		t.Fatalf("the writer bound counter of one registry = %p and %p, want one counter", first, again)
	}
	if other := ResultsWriterBound(&metrics.Registry{}); other == ResultsWriterBound(registry) {
		t.Fatal("two registries share one writer bound counter")
	}
	if none := ResultsWriterBound(nil); none != nil {
		t.Fatalf("the writer bound counter of no registry = %p, want nil", none)
	}
}

// A commit's pull requests GitHub answers 404 in a repository it has just read are about the commit:
// the refusal is stored as commit_not_found, and the repository's stored default branch stays.
func TestACommitPulls404InAReadableRepositoryIsACommitGitHubDoesNotHave(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const commit = "9292929292929292929292929292929292929292"
	pool, ctx := deliveryTestPool(t)
	fake := newFakeGitHub(t)
	var repoReads, commitReads atomic.Int32
	fake.handle("GET /repos/acme/widgets", func(w http.ResponseWriter, _ *http.Request) {
		repoReads.Add(1)
		mustEncode(t, w, map[string]any{"default_branch": "main"})
	})
	fake.handle("GET /repos/acme/widgets/commits/"+commit+"/pulls", func(w http.ResponseWriter, _ *http.Request) {
		commitReads.Add(1)
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	})
	reads := &FactReads{Pool: pool, GitHub: fake.newTestClient(), Attributor: NewAttributor()}
	if err := reads.Resolve(ctx, MissingFact{Kind: FactDefaultBranch, Repo: repo}); err != nil || repoReads.Load() != 1 {
		t.Fatalf("read the repository: %d reads, %v", repoReads.Load(), err)
	}
	fact := MissingFact{Kind: FactCommitPulls, Repo: repo, Commit: commit}
	if err := reads.Resolve(WithReadID(ctx, "repair-92"), fact); !errors.Is(err, ErrFactRefused) {
		t.Fatalf("resolve %s: %v, want a refusal", fact, err)
	}
	if commitReads.Load() != 1 {
		t.Fatalf("the commit's pull requests were asked %d times, want 1", commitReads.Load())
	}
	if got := storedRefusal(t, ctx, pool, fact); got != "commit_not_found" {
		t.Errorf("the stored refusal of %s = %q, want commit_not_found", fact, got)
	}
	var branch, refused *string
	if err := pool.QueryRow(ctx, `select branch, refused_cause from repository_default_branches where repo = $1`, repo).Scan(&branch, &refused); err != nil {
		t.Fatal(err)
	}
	if branch == nil || *branch != "main" || refused != nil {
		t.Errorf("the repository's default branch = %v, refused %v; want main, not refused", valueOf(branch), valueOf(refused))
	}
}

// A refusal of a branch GitHub does not have is stored with no compared tip, since no tip is
// stored. While no tip is stored the answer cannot change, so the reader holds the refusal as the
// repair does; once a tip is stored the fact is stale for both.
func TestAMissingBranchRefusalHoldsUntilATipIsStored(t *testing.T) {
	t.Parallel()
	const (
		repo   = "acme/widgets"
		tip    = "9494949494949494949494949494949494949494"
		commit = "9595959595959595959595959595959595959595"
	)
	pool, ctx := deliveryTestPool(t)
	fact := MissingFact{Kind: FactOnBranch, Repo: repo, Branch: "main", Commit: commit}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, http.StatusText(http.StatusNotFound), http.StatusNotFound)
	})
	reads := &FactReads{Pool: pool, GitHub: fake.newTestClient(), Attributor: NewAttributor()}
	if err := reads.Resolve(WithReadID(ctx, "settle-95"), fact); !errors.Is(err, ErrFactRefused) {
		t.Fatalf("resolve %s: %v, want a refusal", fact, err)
	}
	if listed := listUnread(t, ctx, pool); len(listed) != 0 {
		t.Fatalf("the repair lists %v after the refusal with no stored tip, want none", listed)
	}
	if got, read, err := StoredOnBranch(ctx, pool, repo, "main", commit); err != nil || got != OnBranchUnread {
		t.Errorf("StoredOnBranch with no stored tip = %v (%+v), %v; want %v, the refusal the repair holds", got, read, err, OnBranchUnread)
	}
	mustRecordTip(t, ctx, pool, repo, "main", tip, time.Now())
	if got, _, err := StoredOnBranch(ctx, pool, repo, "main", commit); err != nil || got != OnBranchStale {
		t.Errorf("StoredOnBranch once a tip is stored = %v, %v; want %v", got, err, OnBranchStale)
	}
	want := MissingFact{Kind: FactOnBranch, Repo: repo, Branch: "main", Commit: commit}
	if listed := listUnread(t, ctx, pool); !slices.Equal(listed, []MissingFact{want}) {
		t.Errorf("the repair lists %v once a tip is stored, want %v", listed, want)
	}
}

// A compare GitHub answers 422 "No commit found" is the pair's failure (pairFailure), as the
// compare's 404 is, so Resolve stores it as a refusal for commit_not_found.
func TestACompare422NoCommitFoundIsStoredAsARefusal(t *testing.T) {
	t.Parallel()
	const (
		repo   = "acme/widgets"
		tip    = "9696969696969696969696969696969696969696"
		commit = "9797979797979797979797979797979797979797"
		merge  = "9898989898989898989898989898989898989898"
	)
	for _, tc := range []struct {
		name      string
		fact      MissingFact
		storedTip bool
		path      string
	}{
		{"a merge-hold pair", MissingFact{Kind: FactHolds, Repo: repo, Commit: commit, Merge: merge}, false, "/repos/acme/widgets/compare/" + commit + "..." + merge},
		{"an on-branch pair", MissingFact{Kind: FactOnBranch, Repo: repo, Branch: "main", Commit: commit}, true, "/repos/acme/widgets/compare/" + tip + "..." + commit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			if tc.storedTip {
				mustRecordTip(t, ctx, pool, repo, "main", tip, time.Now())
			}
			fake := newFakeGitHub(t)
			var sent atomic.Int32
			fake.handle("GET "+tc.path, func(w http.ResponseWriter, _ *http.Request) {
				sent.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"message":"No commit found for SHA: ` + commit + `"}`))
			})
			reads := &FactReads{Pool: pool, GitHub: fake.newTestClient(), Attributor: NewAttributor()}
			err := reads.Resolve(WithReadID(ctx, "settle-96"), tc.fact)
			if sent.Load() != 1 {
				t.Fatalf("resolve %s sent %d compares, want 1", tc.fact, sent.Load())
			}
			if !errors.Is(err, ErrFactRefused) {
				t.Fatalf("resolve %s: %v, want a refusal", tc.fact, err)
			}
			if got := storedRefusal(t, ctx, pool, tc.fact); got != "commit_not_found" {
				t.Errorf("the stored refusal of %s = %q, want commit_not_found", tc.fact, got)
			}
		})
	}
}

// An answer that replaces a refusal clears what the refusal proved, so no answered row holds a
// refusal kind beside its answer: an on-branch yes, a commit's pull request coverage, and the
// commits a push to the default branch lists.
func TestAnAnswerClearsTheRefusalItReplaces(t *testing.T) {
	t.Parallel()
	const (
		repo   = "acme/widgets"
		commit = "9999999999999999999999999999999999999999"
		listed = "9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a"
		tip    = "9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b"
	)
	pool, ctx := deliveryTestPool(t)
	now := time.Now()
	refuse := func(fact MissingFact) {
		t.Helper()
		cause := "GitHub refused the read"
		if err := storeUnansweredFact(ctx, pool, fact, ReadRefused, "settle-99", &cause, RefusedCommitNotFound); err != nil {
			t.Fatal(err)
		}
	}
	kept := func(query string, args ...any) *string {
		t.Helper()
		var refusal *string
		if err := pool.QueryRow(ctx, query, args...).Scan(&refusal); err != nil {
			t.Fatal(err)
		}
		return refusal
	}
	refuse(MissingFact{Kind: FactOnBranch, Repo: repo, Branch: "main", Commit: commit})
	if err := RecordCommitOnBranch(ctx, pool, repo, "main", commit, true, "", now); err != nil {
		t.Fatal(err)
	}
	if got := kept(`select refusal from branch_commit_reads where repo = $1 and branch = 'main' and sha = $2`, repo, commit); got != nil {
		t.Errorf("an on-branch yes keeps the refusal %q", *got)
	}
	refuse(MissingFact{Kind: FactCommitPulls, Repo: repo, Commit: commit})
	if err := RecordCommitPullCoverage(ctx, pool, repo, commit, "read", now); err != nil {
		t.Fatal(err)
	}
	if got := kept(`select refusal from commit_pull_coverage where repo = $1 and sha = $2`, repo, commit); got != nil {
		t.Errorf("a commit's pull request coverage keeps the refusal %q", *got)
	}
	if err := RecordDefaultBranch(ctx, pool, repo, "main", now, "push"); err != nil {
		t.Fatal(err)
	}
	refuse(MissingFact{Kind: FactOnBranch, Repo: repo, Branch: "main", Commit: listed})
	if err := recordListedOnDefaultBranch(ctx, pool, repo, "main", tip, []string{listed}, now); err != nil {
		t.Fatal(err)
	}
	if got := kept(`select refusal from branch_commit_reads where repo = $1 and branch = 'main' and sha = $2`, repo, listed); got != nil {
		t.Errorf("a commit a push lists keeps the refusal %q", *got)
	}
}

// A merge-hold refusal stored before the repository's default branch's tip was observed is stale,
// and a later failed read of the pair replaces it, as the repair lists it: the row then names the
// failed read and no refusal. It fails where the refusal survives a replacement once the default
// branch has moved, so the results read keeps naming a refusal the repair already read past.
func TestAStaleHoldRefusalGivesWayToAFailedRead(t *testing.T) {
	t.Parallel()
	const (
		repo   = "acme/widgets"
		commit = "9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c"
		merge  = "9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d"
		tip    = "9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e"
	)
	pool, ctx := deliveryTestPool(t)
	if err := RecordDefaultBranch(ctx, pool, repo, "main", time.Now().Add(-time.Hour), "push"); err != nil {
		t.Fatal(err)
	}
	fact := MissingFact{Kind: FactHolds, Repo: repo, Commit: commit, Merge: merge}
	cause := "GitHub refused the read"
	if err := storeUnansweredFact(ctx, pool, fact, ReadRefused, "settle-1", &cause, RefusedCommitNotFound); err != nil {
		t.Fatal(err)
	}
	if listed := slices.Contains(listUnread(t, ctx, pool), fact); listed {
		t.Fatalf("the repair lists %s before the default branch moved", fact)
	}
	mustRecordTip(t, ctx, pool, repo, "main", tip, time.Now().Add(time.Hour))
	if listed := slices.Contains(listUnread(t, ctx, pool), fact); !listed {
		t.Fatalf("the repair does not list %s once the default branch moved", fact)
	}
	mustStoreUnread(t, ctx, pool, fact, UnreadReadFailed, "repair-2", errors.New("GitHub answered 502"))
	var reason, by string
	var kept *string
	if err := pool.QueryRow(ctx, `
		select unread_reason, failed_by, refusal from commit_holds_unread
		where repo = $1 and commit_sha = $2 and merge_sha = $3
	`, repo, commit, merge).Scan(&reason, &by, &kept); err != nil {
		t.Fatal(err)
	}
	if reason != string(UnreadReadFailed) || by != "repair-2" || kept != nil {
		t.Errorf("the pair holds %s by %s with the refusal %v, want the repair's failed read and no refusal", reason, by, kept)
	}
}

// The write of an unread fact refuses a reason and a refusal kind that do not agree before it sends
// GitHub's answer to the store: a refusal names one of RefusalKinds, and no other reason names one.
// It fails where the write leaves the pairing to the table's check, which refuses a refusal with no
// kind in words of its own and stores a failed read that carries a kind.
func TestAnUnreadWriteRefusesAReasonAndKindThatDisagree(t *testing.T) {
	t.Parallel()
	const repo = "acme/refusal-kinds"
	pool, ctx := deliveryTestPool(t)
	fact := MissingFact{Kind: FactHolds, Repo: repo, Commit: "9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f", Merge: "8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f"}
	cause := "GitHub answered 502"
	for name, write := range map[string]struct {
		reason UnreadReason
		kind   RefusalKind
	}{
		"a refusal with no kind":                   {ReadRefused, ""},
		"a refusal of a kind outside RefusalKinds": {ReadRefused, "not_a_kind"},
		"a failed read with a kind":                {UnreadReadFailed, RefusedCommitNotFound},
	} {
		if err := storeUnansweredFact(ctx, pool, fact, write.reason, "writer-1", &cause, write.kind); err == nil || !strings.Contains(err.Error(), "RefusalKinds") {
			t.Errorf("%s: the write answered %v, want its refusal naming RefusalKinds", name, err)
		}
	}
	var rows int
	if err := pool.QueryRow(ctx, `select count(*) from commit_holds_unread where repo = $1`, repo).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Errorf("the refused writes left %d rows, want none", rows)
	}
}
