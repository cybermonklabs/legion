package delivery

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type repairCalls struct {
	mu    sync.Mutex
	calls []githubrate.Call
}

func (c *repairCalls) counter() *githubrate.Counter {
	counter := githubrate.NewCounter()
	counter.SetRecorder(func(call githubrate.Call) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.calls = append(c.calls, call)
	})
	return counter
}

func (c *repairCalls) callers() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var kinds []string
	for _, call := range c.calls {
		if !slices.Contains(kinds, call.Caller) {
			kinds = append(kinds, call.Caller)
		}
	}
	slices.Sort(kinds)
	return kinds
}

func (c *repairCalls) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.calls)
}

// resultsRepairCaller and resultsRepairHour are the spec's own words and number for the share the
// delivery reconcile's re-read of unread facts draws on: caller results_repair, 240 sends an hour.
const (
	resultsRepairCaller = "results_repair"
	resultsRepairHour   = 240
)

func allowanceSends(t *testing.T, ctx context.Context, pool *store.Pool, name string) int {
	t.Helper()
	var sends int
	err := pool.QueryRow(ctx, `select coalesce(cardinality(sends), 0) from github_send_allowances where name = $1`, name).Scan(&sends)
	if err != nil {
		t.Fatalf("read the sends of the %s share: %v", name, err)
	}
	return sends
}

func spendRepairHour(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		insert into github_send_allowances (name, sends)
		values ($1, (select array_agg(clock_timestamp()) from generate_series(1, $2::int)))
		on conflict (name) do update set sends = excluded.sends
	`, ResultsRepairAllowance, resultsRepairHour); err != nil {
		t.Fatalf("spend the hour of the %s share: %v", ResultsRepairAllowance, err)
	}
}

// The delivery reconcile's pass reads again every fact a writer stored unread, one of each of the
// five homes, under the results_repair caller and the share of 240 sends an hour. Each answer
// leaves the store with the fact and the unread rows empty. The head carries the read-inputs digest
// a complete read stores, so the pull request head pass leaves it to the repair.
func TestTheDeliveryReconcileReadsAnUnreadRowAgain(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const (
		repo     = "acme/widgets"
		covered  = "7171717171717171717171717171717171717171"
		tip      = "7272727272727272727272727272727272727272"
		onBranch = "7373737373737373737373737373737373737373"
		commit   = "7474747474747474747474747474747474747474"
		merge    = "7575757575757575757575757575757575757575"
		number   = 51
	)
	issue := seedHeadIssue(t, ctx, pool, number)
	head := "7676767676767676767676767676767676767676"
	read := time.Now().Add(-time.Hour).Truncate(time.Microsecond)
	if err := UpsertPullRequestHead(ctx, pool, nil, withReadInputs(PullRequestHead{
		Repo: repo, Number: number, HeadSHA: head, HeadRef: "legion/" + issue, BaseRef: "main", State: "open",
		AttributionSource: "branch", AttributionComplete: true, CheckedAt: &read,
	})); err != nil {
		t.Fatalf("store the head whose merge the store missed: %v", err)
	}
	mustRecordTip(t, ctx, pool, repo, "main", tip, time.Now())
	facts := []MissingFact{
		{Kind: FactDefaultBranch, Repo: repo},
		{Kind: FactCommitPulls, Repo: repo, Commit: covered},
		{Kind: FactPullRequest, Repo: repo, Number: number},
		{Kind: FactOnBranch, Repo: repo, Branch: "main", Commit: onBranch, Tip: tip},
		{Kind: FactHolds, Repo: repo, Commit: commit, Merge: merge},
	}
	for _, fact := range facts {
		mustStoreUnread(t, ctx, pool, fact, UnreadReadBound, "delivery-7", nil)
	}
	if listed := listUnread(t, ctx, pool); !slices.Equal(listed, facts) {
		t.Fatalf("control: the unread results facts before the pass = %v, want the five homes' rows %v", listed, facts)
	}

	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"full_name": repo, "default_branch": "main"})
	})
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})
	fake.handle("GET /repos/acme/widgets/pulls/51", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{
			"number": number, "title": issue + " the work", "body": "",
			"html_url": "https://github.com/acme/widgets/pull/51",
			"state":    "closed", "merged": true, "merged_at": "2026-12-01T00:00:00Z",
			"merge_commit_sha": merge, "updated_at": "2026-12-01T00:00:00Z",
			"head": map[string]any{"ref": "legion/" + issue, "sha": head, "repo": map[string]any{"full_name": repo}},
			"base": map[string]any{"ref": "main"},
		})
	})
	fake.handle("GET /repos/acme/widgets/pulls/51/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, headCommitJSON(head))
	})
	fake.handle("GET /repos/acme/widgets/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("basehead") {
		case tip + "..." + onBranch, commit + "..." + merge:
			mustEncode(t, w, map[string]any{"status": "behind"})
		default:
			t.Errorf("an unexpected comparison: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	counted := &repairCalls{}
	client := fake.newTestClient(githubapp.WithRateCounter(counted.counter()))

	NewReconcile(pool, client, events.NewBroker(), NewAttributor()).runOnce(ctx)

	if listed := listUnread(t, ctx, pool); len(listed) != 0 {
		t.Errorf("the unread results facts after the pass = %v, want none: the pass read each again", listed)
	}
	if branch, found, err := StoredDefaultBranch(ctx, pool, repo); err != nil || !found || branch.Branch != "main" {
		t.Errorf("the stored default branch = %+v, %v, %v; want main", branch, found, err)
	}
	if coverage, err := StoredCommitPullCoverage(ctx, pool, repo, []string{covered}); err != nil || !coverage[covered].Read {
		t.Errorf("the stored coverage of %.7s = %+v, %v; want read", covered, coverage, err)
	}
	if stored, found, err := MergedPullRequestOf(ctx, pool, repo, number, HeadAnswers{}); err != nil || !found || stored.MergeCommitSHA != merge {
		t.Errorf("the stored merge of #%d = %+v, %v, %v; want merged as %.7s", number, stored, found, err, merge)
	}
	requireOnBranch(t, ctx, pool, repo, "main", onBranch, OnBranchYes)
	if answer, found, err := StoredCommitHolds(ctx, pool, repo, commit, merge); err != nil || !found || answer != Holds {
		t.Errorf("the stored answer of the pair = %v, %v, %v; want holds", answer, found, err)
	}
	if callers := counted.callers(); !slices.Equal(callers, []string{resultsRepairCaller}) {
		t.Errorf("the pass's GitHub calls count under %v, want %s alone", callers, resultsRepairCaller)
	}
	if sends, calls := allowanceSends(t, ctx, pool, ResultsRepairAllowance), counted.count(); sends != calls || calls == 0 {
		t.Errorf("the %s share counts %d sends for %d GitHub calls, want one permit a send", ResultsRepairAllowance, sends, calls)
	}
}

func TestTheResultsRepairDoesNotReadRefusedFactsAgain(t *testing.T) {
	t.Parallel()
	const (
		repo   = "acme/widgets"
		tip    = "7272727272727272727272727272727272727272"
		commit = "7474747474747474747474747474747474747474"
		merge  = "7575757575757575757575757575757575757575"
	)
	for _, tc := range []struct {
		name string
		fact MissingFact
		path string
	}{
		{"commit pulls", MissingFact{Kind: FactCommitPulls, Repo: repo, Commit: commit}, "/repos/acme/widgets/commits/" + commit + "/pulls"},
		{"on branch", MissingFact{Kind: FactOnBranch, Repo: repo, Branch: "main", Commit: commit, Tip: tip}, "/repos/acme/widgets/compare/" + tip + "..." + commit},
		{"holds", MissingFact{Kind: FactHolds, Repo: repo, Commit: commit, Merge: merge}, "/repos/acme/widgets/compare/" + commit + "..." + merge},
		{"pull request", MissingFact{Kind: FactPullRequest, Repo: repo, Number: 51}, "/repos/acme/widgets/pulls/51"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			ctx = WithReadID(ctx, "repair-7")
			mustRecordTip(t, ctx, pool, repo, "main", tip, time.Now())
			mustStoreUnread(t, ctx, pool, tc.fact, UnreadReadBound, "delivery-7", nil)
			if listed := listUnread(t, ctx, pool); !slices.Equal(listed, []MissingFact{tc.fact}) {
				t.Fatalf("unread facts before a repair pass = %v, want %v", listed, tc.fact)
			}
			fake := newFakeGitHub(t)
			var requests, status atomic.Int32
			status.Store(http.StatusBadGateway)
			fake.handle("GET "+tc.path, func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				http.Error(w, "the fact is unavailable", int(status.Load()))
			})
			reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
			if err := reconcile.reconcileResultsReads(ctx); err != nil {
				t.Fatalf("repair pass with a transient failure: %v", err)
			}
			if got := requests.Swap(0); got == 0 {
				t.Fatalf("repair pass made no request to %s", tc.path)
			}
			if listed := listUnread(t, ctx, pool); !slices.Equal(listed, []MissingFact{tc.fact}) {
				t.Fatalf("unread facts after a transient failure = %v, want %v", listed, tc.fact)
			}
			status.Store(http.StatusNotFound)
			if err := reconcile.reconcileResultsReads(ctx); err != nil {
				t.Fatalf("first repair pass: %v", err)
			}
			if got := requests.Load(); got != 1 {
				t.Fatalf("first repair pass made %d requests to %s, want 1", got, tc.path)
			}
			mustStoreUnread(t, ctx, pool, tc.fact, UnreadReadFailed, "a-later-writer", &testReadFailure{})
			if err := reconcile.reconcileResultsReads(ctx); err != nil {
				t.Fatalf("second repair pass: %v", err)
			}
			if got := requests.Load(); got != 1 {
				t.Errorf("second repair pass made %d more requests to %s, want 0", got-1, tc.path)
			}
		})
	}
}

// A compare 404 can mean a commit GitHub does not have yet, so an on-branch refusal holds only at
// the tip it was compared at. Once the branch's stored tip moves, the fact is stale, the repair
// lists it again and reads it at the new tip, and a refusal there replaces the old one.
func TestAnOnBranchRefusalAtAnOldTipIsReadAgainAtTheNewTip(t *testing.T) {
	t.Parallel()
	const (
		repo   = "acme/widgets"
		tip1   = "8181818181818181818181818181818181818181"
		tip2   = "8282828282828282828282828282828282828282"
		commit = "8484848484848484848484848484848484848484"
	)
	pool, ctx := deliveryTestPool(t)
	ctx = WithReadID(ctx, "repair-8")
	mustRecordTip(t, ctx, pool, repo, "main", tip1, time.Now())
	fact := MissingFact{Kind: FactOnBranch, Repo: repo, Branch: "main", Commit: commit, Tip: tip1}
	mustStoreUnread(t, ctx, pool, fact, UnreadReadBound, "delivery-8", nil)
	fake := newFakeGitHub(t)
	var atTip1, atTip2 atomic.Int32
	fake.handle("GET /repos/acme/widgets/compare/"+tip1+"..."+commit, func(w http.ResponseWriter, _ *http.Request) {
		atTip1.Add(1)
		http.Error(w, "not found", http.StatusNotFound)
	})
	fake.handle("GET /repos/acme/widgets/compare/"+tip2+"..."+commit, func(w http.ResponseWriter, _ *http.Request) {
		atTip2.Add(1)
		http.Error(w, "not found", http.StatusNotFound)
	})
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	if err := reconcile.reconcileResultsReads(ctx); err != nil {
		t.Fatalf("repair pass at the first tip: %v", err)
	}
	if got := atTip1.Load(); got != 1 {
		t.Fatalf("repair pass made %d reads at the first tip, want 1", got)
	}
	if listed := listUnread(t, ctx, pool); len(listed) != 0 {
		t.Fatalf("unread facts after a refusal at the stored tip = %v, want none", listed)
	}
	if got, _, err := StoredOnBranch(ctx, pool, repo, "main", commit); err != nil || got != OnBranchUnread {
		t.Fatalf("stored answer at the refused tip = %v, %v; want %v", got, err, OnBranchUnread)
	}
	mustRecordTip(t, ctx, pool, repo, "main", tip2, time.Now().Add(time.Minute))
	if got, _, err := StoredOnBranch(ctx, pool, repo, "main", commit); err != nil || got != OnBranchStale {
		t.Fatalf("stored answer after the tip moved = %v, %v; want %v", got, err, OnBranchStale)
	}
	want := MissingFact{Kind: FactOnBranch, Repo: repo, Branch: "main", Commit: commit, Tip: tip1}
	if listed := listUnread(t, ctx, pool); !slices.Equal(listed, []MissingFact{want}) {
		t.Fatalf("unread facts after the tip moved = %v, want %v", listed, want)
	}
	if err := reconcile.reconcileResultsReads(ctx); err != nil {
		t.Fatalf("repair pass at the new tip: %v", err)
	}
	if got := atTip2.Load(); got != 1 {
		t.Fatalf("repair pass made %d reads at the new tip, want 1", got)
	}
	if listed := listUnread(t, ctx, pool); len(listed) != 0 {
		t.Fatalf("unread facts after a refusal at the new tip = %v, want none", listed)
	}
	if err := reconcile.reconcileResultsReads(ctx); err != nil {
		t.Fatalf("third repair pass: %v", err)
	}
	if a, b := atTip1.Load(), atTip2.Load(); a != 1 || b != 1 {
		t.Errorf("third repair pass read again: %d reads at the first tip, %d at the new tip; want 1 and 1", a, b)
	}
}

// A writer that cannot read an on-branch fact at the branch's new tip stores it unread there, over a
// refusal stored at the old tip, so the read names the writer's failure and not the old refusal.
// The refusal at the old tip is the compare's 404 in a repository GitHub answers: the repair reads
// the repository once after that 404, and the fake answers and counts that read.
func TestAnUnreadStoreAtANewTipReplacesAnOnBranchRefusalAtTheOldTip(t *testing.T) {
	t.Parallel()
	const (
		repo   = "acme/widgets"
		tip1   = "8686868686868686868686868686868686868686"
		tip2   = "8787878787878787878787878787878787878787"
		commit = "8888888888888888888888888888888888888888"
	)
	pool, ctx := deliveryTestPool(t)
	mustRecordTip(t, ctx, pool, repo, "main", tip1, time.Now())
	fact := MissingFact{Kind: FactOnBranch, Repo: repo, Branch: "main", Commit: commit, Tip: tip1}
	mustStoreUnread(t, ctx, pool, fact, UnreadReadBound, "delivery-9", nil)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/compare/"+tip1+"..."+commit, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "not found", http.StatusNotFound)
	})
	var probes atomic.Int32
	fake.handle("GET /repos/acme/widgets", func(w http.ResponseWriter, _ *http.Request) {
		probes.Add(1)
		mustEncode(t, w, map[string]any{"full_name": repo, "default_branch": "main"})
	})
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	if err := reconcile.reconcileResultsReads(WithReadID(ctx, "repair-9")); err != nil {
		t.Fatalf("repair pass at the first tip: %v", err)
	}
	if got := probes.Load(); got != 1 {
		t.Errorf("the repair read the repository %d times after the compare's 404, want once", got)
	}
	if read := requireOnBranch(t, ctx, pool, repo, "main", commit, OnBranchUnread); read.Reason != ReadRefused || read.Refusal != "commit_not_found" {
		t.Fatalf("stored answer at the first tip = %+v, want a refusal for commit_not_found", read)
	}
	mustRecordTip(t, ctx, pool, repo, "main", tip2, time.Now().Add(time.Minute))
	atTip2 := MissingFact{Kind: FactOnBranch, Repo: repo, Branch: "main", Commit: commit, Tip: tip2}
	mustStoreUnread(t, ctx, pool, atTip2, UnreadReadFailed, "a-writer-at-the-new-tip", &testReadFailure{})
	if read := requireOnBranch(t, ctx, pool, repo, "main", commit, OnBranchUnread); read.Reason != UnreadReadFailed || read.By != "a-writer-at-the-new-tip" {
		t.Errorf("stored answer after a failed read at the new tip = %+v, want read_failed by a-writer-at-the-new-tip", read)
	}
}

// A merge-hold pair is two fixed commits, so GitHub's refusal to compare them can change only when
// the repository changes, such as by a push of a commit GitHub did not have. The repair leaves a
// refused pair alone until the repository's default branch records a tip observed after the
// refusal, and then reads it once; a new tip of another branch does not reopen it.
func TestAHoldsRefusalIsReadAgainOnceTheDefaultBranchMoves(t *testing.T) {
	t.Parallel()
	const (
		repo    = "acme/widgets"
		tip1    = "8989898989898989898989898989898989898989"
		tip2    = "8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a"
		feature = "8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b"
		commit  = "8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c"
		merge   = "8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d"
	)
	pool, ctx := deliveryTestPool(t)
	ctx = WithReadID(ctx, "repair-10")
	before := time.Now().Add(-time.Hour)
	if err := RecordDefaultBranch(ctx, pool, repo, "main", before, "push"); err != nil {
		t.Fatalf("record main as the default branch: %v", err)
	}
	mustRecordTip(t, ctx, pool, repo, "main", tip1, before)
	fact := MissingFact{Kind: FactHolds, Repo: repo, Commit: commit, Merge: merge}
	mustStoreUnread(t, ctx, pool, fact, UnreadReadBound, "delivery-10", nil)
	fake := newFakeGitHub(t)
	var reads atomic.Int32
	fake.handle("GET /repos/acme/widgets/compare/"+commit+"..."+merge, func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		http.Error(w, "not found", http.StatusNotFound)
	})
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	pass := func(what string, want int32) {
		t.Helper()
		if err := reconcile.reconcileResultsReads(ctx); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if got := reads.Load(); got != want {
			t.Fatalf("after the %s the pair was read %d times, want %d", what, got, want)
		}
	}
	pass("first repair pass", 1)
	if listed := listUnread(t, ctx, pool); len(listed) != 0 {
		t.Fatalf("unread facts after the refusal = %v, want none", listed)
	}
	pass("repair pass before main moves", 1)
	mustRecordTip(t, ctx, pool, repo, "feature", feature, databaseNow(t, ctx, pool))
	if listed := listUnread(t, ctx, pool); len(listed) != 0 {
		t.Fatalf("unread facts after another branch moved = %v, want none", listed)
	}
	mustRecordTip(t, ctx, pool, repo, "main", tip2, databaseNow(t, ctx, pool))
	if listed := listUnread(t, ctx, pool); !slices.Equal(listed, []MissingFact{fact}) {
		t.Fatalf("unread facts after main moved = %v, want %v", listed, fact)
	}
	pass("repair pass after main moved", 2)
	if listed := listUnread(t, ctx, pool); len(listed) != 0 {
		t.Fatalf("unread facts after the second refusal = %v, want none", listed)
	}
	pass("repair pass after the second refusal", 2)
}

func databaseNow(t *testing.T, ctx context.Context, pool *store.Pool) time.Time {
	t.Helper()
	var now time.Time
	if err := pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return now
}

// A merged pull request whose merge state a writer could not read waits for the results_repair
// share like every other unread fact: while the hour is spent the pass reads nothing, and once the
// hour frees it reads the pull request once and deletes the row. The head carries the read-inputs
// digest a complete read stores, so the stale heads leave it to the repair.
func TestAnUnreadMergeStateIsReadInsideTheTwoForty(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const (
		repo   = "acme/widgets"
		number = 52
		head   = "7777777777777777777777777777777777777777"
		merge  = "7878787878787878787878787878787878787878"
	)
	issue := seedHeadIssue(t, ctx, pool, number)
	read := time.Now().Add(-time.Hour).Truncate(time.Microsecond)
	if err := UpsertPullRequestHead(ctx, pool, nil, withReadInputs(PullRequestHead{
		Repo: repo, Number: number, HeadSHA: head, HeadRef: "legion/" + issue, BaseRef: "main", State: "open",
		AttributionSource: "branch", AttributionComplete: true, CheckedAt: &read,
	})); err != nil {
		t.Fatalf("store the head whose merge the store missed: %v", err)
	}
	fact := MissingFact{Kind: FactPullRequest, Repo: repo, Number: number}
	mustStoreUnread(t, ctx, pool, fact, UnreadReadFailed, "request-8", &testReadFailure{})
	unread, failure, by := mergeUnreadRow(t, ctx, pool, repo, number)
	if unread != string(UnreadReadFailed) || failure == "" || by != "request-8" {
		t.Fatalf("the unread merge state = %s, %q, %s; want read_failed with its failure and the writer's read", unread, failure, by)
	}
	if staleHeadListed(t, ctx, pool, number) {
		t.Fatalf("the stale heads list #%d, whose row a read stamped; its merge state is the repair's", number)
	}

	var pullReads int
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/52", func(w http.ResponseWriter, _ *http.Request) {
		pullReads++
		mustEncode(t, w, map[string]any{
			"number": number, "title": issue + " the work", "body": "",
			"html_url": "https://github.com/acme/widgets/pull/52",
			"state":    "closed", "merged": true, "merged_at": "2026-12-01T00:00:00Z",
			"merge_commit_sha": merge, "updated_at": "2026-12-01T00:00:00Z",
			"head": map[string]any{"ref": "legion/" + issue, "sha": head, "repo": map[string]any{"full_name": repo}},
			"base": map[string]any{"ref": "main"},
		})
	})
	fake.handle("GET /repos/acme/widgets/pulls/52/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, headCommitJSON(head))
	})
	counted := &repairCalls{}
	reconcile := NewReconcile(pool, fake.newTestClient(githubapp.WithRateCounter(counted.counter())), events.NewBroker(), NewAttributor())

	spendRepairHour(t, ctx, pool)
	reconcile.runOnce(ctx)
	if pullReads != 0 || counted.count() != 0 {
		t.Fatalf("the pass with the %s share spent read #%d %d times and made %d GitHub calls, want none",
			ResultsRepairAllowance, number, pullReads, counted.count())
	}
	if listed := listUnread(t, ctx, pool); !slices.Equal(listed, []MissingFact{fact}) {
		t.Fatalf("the unread results facts after the spent pass = %v, want the merge state still unread", listed)
	}

	passDatabaseClock(t, ctx, pool, ResultsRepairAllowance, 2*time.Hour)
	reconcile.runOnce(ctx)
	if pullReads != 1 {
		t.Errorf("the pass after the hour freed read #%d %d times, want once", number, pullReads)
	}
	if listed := listUnread(t, ctx, pool); len(listed) != 0 {
		t.Errorf("the unread results facts after the hour freed = %v, want none: the answer deletes the row", listed)
	}
	if callers := counted.callers(); !slices.Equal(callers, []string{resultsRepairCaller}) {
		t.Errorf("the pass's GitHub calls count under %v, want %s alone", callers, resultsRepairCaller)
	}
	if stored, found, err := MergedPullRequestOf(ctx, pool, repo, number, HeadAnswers{}); err != nil || !found || stored.MergeCommitSHA != merge {
		t.Errorf("the stored merge of #%d = %+v, %v, %v; want merged as %.7s", number, stored, found, err, merge)
	}
}

// A writer past its bound of reads leaves the merge state unread with no failure, and the row says
// so: the two reasons live in the one home (P3).
func TestAnUnreadMergeStateKeepsTheWritersReason(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	mustStoreUnread(t, ctx, pool, MissingFact{Kind: FactPullRequest, Repo: repo, Number: 53}, UnreadReadBound, "delivery-9", nil)
	unread, failure, by := mergeUnreadRow(t, ctx, pool, repo, 53)
	if unread != string(UnreadReadBound) || failure != "" || by != "delivery-9" {
		t.Fatalf("the unread merge state = %s, %q, %s; want read_bound with no failure and the writer's event", unread, failure, by)
	}
}

func mergeUnreadRow(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) (reason, failure, by string) {
	t.Helper()
	var stored *string
	if err := pool.QueryRow(ctx, `
		select unread_reason, failure, failed_by from pull_request_merge_unread where repo = lower($1) and number = $2
	`, repo, number).Scan(&reason, &stored, &by); err != nil {
		t.Fatalf("read the unread merge state of %s#%d: %v", repo, number, err)
	}
	return reason, valueOf(stored), by
}

type testReadFailure struct{}

func (*testReadFailure) Error() string { return "GitHub answered 502 Bad Gateway" }
