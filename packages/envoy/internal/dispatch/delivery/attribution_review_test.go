package delivery

import (
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAttributionMatchesGitHubURLsWhateverTheirCase: GitHub spells an owner and a repository as
// their owners do (`Acme/Widgets`), and Dispatch stores an issue's GitHub link lowercased, so an
// external link naming the pull request (source 2) and one naming a GitHub issue its body cites
// (source 3) credit it whatever case either side spells them in.
func TestAttributionMatchesGitHubURLsWhateverTheirCase(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	// URLs no other row of this test links: a link's URL is unique across every issue.
	seedAttributionIssues(t, ctx, pool, []string{"ATTR-201", "ATTR-202"}, map[string][]string{
		"ATTR-201": {"https://github.com/acme/widgets/pull/201"},
		"ATTR-202": {"https://github.com/acme/widgets/issues/277"},
	})

	key, source := resolvedKey(t, ctx, pool, attributionFacts{
		Repo: "Acme/Widgets", URL: "https://github.com/Acme/Widgets/pull/201",
	})
	if key != "ATTR-201" || source != sourceExternalLink {
		t.Fatalf("a mixed-case pull request URL = %q (%s), want ATTR-201 from its external link", key, source)
	}
	key, source = resolvedKey(t, ctx, pool, attributionFacts{
		Repo: "Acme/Widgets", URL: "https://github.com/Acme/Widgets/pull/202", Body: "Closes #277",
	})
	if key != "ATTR-202" || source != sourceGitHubIssueLink {
		t.Fatalf("a bare #277 in a mixed-case repository = %q (%s), want ATTR-202 from the cited issue's link", key, source)
	}
}

// TestAttributingStoredPullRequestsTakesEverySourceInOrder: the bulk resolve reads the same five
// sources in the same order as one pull request's. Every row holds inputs naming issues from
// several sources, and each row's inputs start one source later than the row before, so each
// source wins exactly one row; handing any two inputs over in another order credits some row from
// the wrong source.
func TestAttributingStoredPullRequestsTakesEverySourceInOrder(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedAttributionIssues(t, ctx, pool, []string{"ATTR-211", "ATTR-212", "ATTR-213", "ATTR-214", "ATTR-215"}, map[string][]string{
		"ATTR-212": {"https://github.com/acme/widgets/pull/210"},
		"ATTR-213": {"https://github.com/acme/widgets/issues/213"},
	})
	cited := []string{"https://github.com/acme/widgets/issues/213"}
	rows := []struct {
		number int
		inputs AttributionInputs
		want   string
	}{
		// Every source names an issue, and ATTR-212's link names #210 itself: the external
		// link wins.
		{210, AttributionInputs{TitleKeys: []string{"ATTR-211"}, CitedIssues: cited, BranchKeys: []string{"ATTR-214"}, CommitKeys: []string{"ATTR-215"}}, "ATTR-212"},
		// No issue links #211, so what the body cites wins.
		{211, AttributionInputs{TitleKeys: []string{"ATTR-211"}, CitedIssues: cited, BranchKeys: []string{"ATTR-214"}, CommitKeys: []string{"ATTR-215"}}, "ATTR-213"},
		{212, AttributionInputs{TitleKeys: []string{"ATTR-211"}, CitedIssues: []string{}, BranchKeys: []string{"ATTR-214"}, CommitKeys: []string{"ATTR-215"}}, "ATTR-214"},
		{213, AttributionInputs{TitleKeys: []string{"ATTR-211"}, CitedIssues: []string{}, BranchKeys: []string{}, CommitKeys: []string{"ATTR-215"}}, "ATTR-211"},
		{214, AttributionInputs{TitleKeys: []string{}, CitedIssues: []string{}, BranchKeys: []string{}, CommitKeys: []string{"ATTR-215"}}, "ATTR-215"},
	}
	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	for _, row := range rows {
		inputs := row.inputs
		if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
			Repo: "acme/widgets", Number: row.number, Title: "feat: every source", URL: "https://github.com/acme/widgets/pull/" + strconv.Itoa(row.number),
			Author: "octocat", CreatedAt: &merged, MergedAt: &merged, Attribution: &inputs,
		}); err != nil {
			t.Fatalf("seed #%d: %v", row.number, err)
		}
	}

	if _, err := NewAttributor().AttributePullRequests(ctx, pool, 100); err != nil {
		t.Fatalf("attribute: %v", err)
	}
	for _, row := range rows {
		if got := storedIssueKey(t, ctx, pool, "acme/widgets", row.number); got != row.want {
			t.Errorf("#%d issue = %s, want %s", row.number, got, row.want)
		}
	}
}

// TestAttributingAStoredPullRequestTitledAfterAnotherRepositorysIssueKeepsItsOwn: the stored
// population answers a two-key title exactly as the head row does. Its pair is
// TestAPullRequestTitledAfterAnotherRepositorysIssueKeepsItsOwn (pull_request_heads_test.go),
// which holds the same title to pull_request_heads. One rule answers both — the first held
// candidate of the first source that names an issue (attributionCandidates, attributionHeld), and
// both keys are in the title, one source — and the two tables must never disagree about which
// issue one pull request belongs to: pull_request_heads is what a check result's commit is
// compared with, delivery_pull_requests what the Delivery timeline credits.
func TestAttributingAStoredPullRequestTitledAfterAnotherRepositorysIssueKeepsItsOwn(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	foreign := seedHeadIssue(t, ctx, pool, 9)
	own := seedGadgetsIssue(t, ctx, pool, 9)

	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: "acme/gadgets", Number: 220,
		Title: foreign + ": the other repository's issue, and " + own + " (this one)",
		URL:   "https://github.com/acme/gadgets/pull/220", Author: "octocat",
		CreatedAt: &merged, MergedAt: &merged,
		// The stored inputs of that title, in title order: the other repository's issue first.
		Attribution: &AttributionInputs{TitleKeys: []string{foreign, own}},
	}); err != nil {
		t.Fatalf("seed the stored pull request: %v", err)
	}

	if _, err := NewAttributor().AttributePullRequests(ctx, pool, 100); err != nil {
		t.Fatalf("attribute: %v", err)
	}
	if got := storedIssueKey(t, ctx, pool, "acme/gadgets", 220); got != own {
		t.Fatalf("the stored pull request's issue = %s, want %s: %s resolves to acme/widgets, %s to acme/gadgets",
			got, own, foreign, own)
	}
}

// TestAttributingABatchPicksEachRowsOwnRepositorysIssue: AttributePullRequests resolves every
// candidate of a whole batch in one walk (attributionBatchQuery: candidates, then one
// refs.IssueRepoTerms over all of them, then `distinct on (pr_repo, pr_number)`), so the pick
// must be per row and not per walk. Two stored pull requests, one in each of two repositories,
// whose titles name the same two issue keys in the same order, are the case that tells them
// apart: each must take the issue of its own repository, the widgets one the first key and the
// gadgets one the second. A rule that picked once for the walk would credit both to the same
// issue.
func TestAttributingABatchPicksEachRowsOwnRepositorysIssue(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	widgets := seedHeadIssue(t, ctx, pool, 10)
	gadgets := seedGadgetsIssue(t, ctx, pool, 10)

	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	title := widgets + " and " + gadgets + ", in that order"
	for repo, number := range map[string]int{"acme/widgets": 230, "acme/gadgets": 231} {
		if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
			Repo: repo, Number: number, Title: title,
			URL:       "https://github.com/" + repo + "/pull/" + strconv.Itoa(number),
			Author:    "octocat",
			CreatedAt: &merged, MergedAt: &merged,
			Attribution: &AttributionInputs{TitleKeys: []string{widgets, gadgets}},
		}); err != nil {
			t.Fatalf("seed the stored pull request %s#%d: %v", repo, number, err)
		}
	}

	if _, err := NewAttributor().AttributePullRequests(ctx, pool, 100); err != nil {
		t.Fatalf("attribute: %v", err)
	}
	if got := storedIssueKey(t, ctx, pool, "acme/widgets", 230); got != widgets {
		t.Fatalf("acme/widgets#230's issue = %s, want %s: the first key of its title is its own repository's", got, widgets)
	}
	if got := storedIssueKey(t, ctx, pool, "acme/gadgets", 231); got != gadgets {
		t.Fatalf("acme/gadgets#231's issue = %s, want %s: %s resolves to acme/widgets, so this row reaches past it",
			got, gadgets, widgets)
	}
}

// TestAStoredPullRequestTitledAfterTwoOfItsOwnIssuesTakesTheFirst: precedence inside one
// repository is what it always was. A candidate is passed over only where it fails the
// repository test (attributionHeld), so two candidates that both pass it keep their ranked
// order and the first one named wins. The rule reaches past a candidate of another
// repository, never past one of this repository's own.
func TestAStoredPullRequestTitledAfterTwoOfItsOwnIssuesTakesTheFirst(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedAttributionIssues(t, ctx, pool, []string{"ATTR-221", "ATTR-222"}, nil)

	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: "acme/widgets", Number: 221, Title: "ATTR-221 and ATTR-222, both of this repository",
		URL: "https://github.com/acme/widgets/pull/221", Author: "octocat",
		CreatedAt: &merged, MergedAt: &merged,
		Attribution: &AttributionInputs{TitleKeys: []string{"ATTR-221", "ATTR-222"}},
	}); err != nil {
		t.Fatalf("seed the stored pull request: %v", err)
	}

	if _, err := NewAttributor().AttributePullRequests(ctx, pool, 100); err != nil {
		t.Fatalf("attribute: %v", err)
	}
	if got := storedIssueKey(t, ctx, pool, "acme/widgets", 221); got != "ATTR-221" {
		t.Fatalf("a title naming two issues of acme/widgets = %s, want ATTR-221, the first of them", got)
	}
}

// TestAnAttributionBatchLeavesARowAWriteMovedMeanwhile: stored pull request #240 names ATTR-241 in
// its title, and a batch credits it to ATTR-241. A write of its inputs, naming ATTR-242 and
// crediting it, then holds the row while the next batch reads the row as it was and resolves
// ATTR-241. That batch's update waits on the write's lock, and once the write commits it leaves
// the row as the write left it, credited to ATTR-242.
// Negative control: a batch update that holds to the row's key alone writes ATTR-241 back over the
// inputs that name ATTR-242.
func TestAnAttributionBatchLeavesARowAWriteMovedMeanwhile(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedAttributionIssues(t, ctx, pool, []string{"ATTR-241", "ATTR-242"}, nil)
	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	pr := DeliveryPullRequest{
		Repo: "acme/widgets", Number: 240, Title: "ATTR-241: the work", URL: "https://github.com/acme/widgets/pull/240",
		Author: "octocat", CreatedAt: &merged, MergedAt: &merged, Attribution: &AttributionInputs{TitleKeys: []string{"ATTR-241"}},
	}
	if err := UpsertPullRequest(ctx, pool, pr); err != nil {
		t.Fatalf("seed the stored pull request: %v", err)
	}
	if _, err := NewAttributor().AttributePullRequests(ctx, pool, 100); err != nil {
		t.Fatalf("attribute: %v", err)
	}
	if got := storedIssueKey(t, ctx, pool, "acme/widgets", 240); got != "ATTR-241" {
		t.Fatalf("control: #240's issue = %s, want ATTR-241, which its title names", got)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	pr.Title, pr.IssueKey, pr.Attribution = "ATTR-242: the work", new("ATTR-242"), &AttributionInputs{TitleKeys: []string{"ATTR-242"}}
	if err := writePullRequest(ctx, tx, pr, false); err != nil {
		t.Fatalf("write #240's new inputs: %v", err)
	}
	batched := make(chan error, 1)
	go func() {
		_, err := NewAttributor().AttributePullRequests(ctx, pool, 100)
		batched <- err
	}()
	storetest.WaitForLockWaiters(t, tx, 1)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit #240's new inputs: %v", err)
	}
	if err := testwait.Receive(t, "the batch behind the write", batched); err != nil {
		t.Fatalf("attribute: %v", err)
	}
	if got := storedIssueKey(t, ctx, pool, "acme/widgets", 240); got != "ATTR-242" {
		t.Errorf("#240's issue = %s once the batch that read it before the write ended, want ATTR-242, which the write's inputs name: the batch credited the row by the inputs the write replaced", got)
	}
}

// TestTheAttributionBackfillStaysWithinItsCallBudget: with more unread rows than one pass's budget
// covers, a pass makes no more than attributionBackfillCalls GitHub calls for them, the rest wait
// for later passes, and the workflow runs are read before the backfill spends anything.
func TestTheAttributionBackfillStaysWithinItsCallBudget(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	const rows = attributionBackfillCalls // twice what the budget reads at two calls a row
	for number := 1000; number < 1000+rows; number++ {
		if _, err := pool.Exec(ctx, `
			insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, partial)
			values ('acme/widgets', $1, 'feat: history', $2, 'octocat', $3, $3, false)`,
			number, "https://github.com/acme/widgets/pull/"+strconv.Itoa(number), merged); err != nil {
			t.Fatalf("seed #%d: %v", number, err)
		}
	}

	var calls, runListings atomic.Int32
	var callsBeforeRuns atomic.Int32
	callsBeforeRuns.Store(-1)
	fake := newFakeGitHub(t)
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, searchResponseJSON(0, nil, false, ""))
	})
	fake.handle("GET /repos/acme/widgets/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		number, _ := strconv.Atoi(r.PathValue("number"))
		mustEncode(t, w, map[string]any{
			"number": number, "title": "feat: history", "html_url": "https://github.com/acme/widgets/pull/" + r.PathValue("number"),
			"body": "", "head": map[string]any{"ref": "feature"},
		})
	})
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		mustEncode(t, w, []any{map[string]any{"commit": map[string]any{"message": "feat: history"}}})
	})
	for _, workflow := range []string{"deploy.yml", "pr-checks.yml"} {
		fake.handle("GET /repos/acme/widgets/actions/workflows/.github%2Fworkflows%2F"+workflow+"/runs", func(w http.ResponseWriter, r *http.Request) {
			if runListings.Add(1) == 1 {
				callsBeforeRuns.Store(calls.Load())
			}
			mustEncode(t, w, map[string]any{"total_count": 0, "workflow_runs": []any{}})
		})
	}

	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)

	if n := calls.Load(); n > attributionBackfillCalls || n == 0 {
		t.Fatalf("one pass made %d attribution calls; want between 1 and the budget of %d", n, attributionBackfillCalls)
	}
	if before := callsBeforeRuns.Load(); before != 0 {
		t.Fatalf("%d attribution calls ran before the workflow runs were read; want the backfill after them", before)
	}
	var read, unread int
	if err := pool.QueryRow(ctx, `
		select count(*) filter (where attribution_title_keys is not null), count(*) filter (where attribution_title_keys is null)
		from delivery_pull_requests where number >= 1000`).Scan(&read, &unread); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if read != int(calls.Load())/2 || unread != rows-read || unread == 0 {
		t.Fatalf("after one pass: %d rows read, %d unread, %d calls; want two calls a row read and the rest left for later passes", read, unread, calls.Load())
	}
}
