package delivery

import (
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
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

	if _, err := unrenamed().AttributePullRequests(ctx, pool, 100); err != nil {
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

	if _, err := unrenamed().AttributePullRequests(ctx, pool, 100); err != nil {
		t.Fatalf("attribute: %v", err)
	}
	if got := storedIssueKey(t, ctx, pool, "acme/gadgets", 220); got != own {
		t.Fatalf("the stored pull request's issue = %s, want %s: %s resolves to acme/widgets, %s to acme/gadgets",
			got, own, foreign, own)
	}
}

// TestAttributingAStoredPullRequestUnderARepositorysOldNameCreditsItsIssue: the pull-request
// side of the renaming rule, over the stored population. AttributePullRequests reads each row's
// repository from the row itself (attributionBatchQuery's c.pr_repo), so a row stored under the
// name its repository was renamed away from is held to an issue recorded under the new name
// only because both sides go through refs.CanonicalRepoSQL (attributionHeld). Every head writer
// keys its row by the canonical name (upsertHeadUnderCanonicalName), so this table is where a
// row under the old name is actually stored: the rows the merged-PR search and the envelopes
// wrote before the operator recorded the pair keep the old name for good, and the issue's
// Delivery timeline must still credit them. The pair is seeded by SQL and the Renames read
// after it, as a boot reads it.
func TestAttributingAStoredPullRequestUnderARepositorysOldNameCreditsItsIssue(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedRenamedGadgets(t, ctx, pool)
	own := seedGadgetsIssue(t, ctx, pool, 11)

	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: gadgetsOldRepo, Number: 240, Title: own + ": the work, merged before the rename was recorded",
		URL: "https://github.com/" + gadgetsOldRepo + "/pull/240", Author: "octocat",
		CreatedAt: &merged, MergedAt: &merged,
		Attribution: &AttributionInputs{TitleKeys: []string{own}},
	}); err != nil {
		t.Fatalf("seed the stored pull request under %s: %v", gadgetsOldRepo, err)
	}

	if _, err := NewAttributor(renamesOf(t, ctx, pool)).AttributePullRequests(ctx, pool, 100); err != nil {
		t.Fatalf("attribute: %v", err)
	}
	if got := storedIssueKey(t, ctx, pool, gadgetsOldRepo, 240); got != own {
		t.Fatalf("the issue of the row stored under %s = %s, want %s: %s resolves to %s, which %s was renamed to",
			gadgetsOldRepo, got, own, own, gadgetsRepo, gadgetsOldRepo)
	}
}

// TestAttributingAStoredPullRequestUnderAnOldNameOfTwoRenamePairsTakesTheGreaterNewName: the
// renaming rule answers one new name for an old name, however many rename pairs name it.
// repo_projects' primary key is the repository's own spelling, so two rows whose names differ only
// by case can rename one old name to two new names — direct SQL or a hand repair, which
// 20261105075455_repo_projects_renamed_to expects. The boot keeps the pair with the greater new
// name (store.ReadRepoRenames), and the rule spliced into the statement (refs.CanonicalRepoSQL,
// attributionHeld) holds the pull request to that name alone. The title names the issue under the
// lesser new name first, so a rule that kept the other pair credits that issue.
func TestAttributingAStoredPullRequestUnderAnOldNameOfTwoRenamePairsTakesTheGreaterNewName(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedRenamedGadgets(t, ctx, pool)
	lesser := seedGadgetsIssue(t, ctx, pool, 12)
	// The second rename pair of the same old name, as only direct SQL writes it: the route
	// canonicalised a row's path, so it would have landed on the row above instead. Its new name
	// sorts after gadgetsRepo, and an issue of project GZMO resolves to it.
	const greaterRepo = "acme/gizmos"
	const greater = "GZMO-12"
	seedProjectRepository(t, ctx, pool, "GZMO", "Gizmos", greaterRepo)
	if _, err := pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ($1, 'GZMO', 12, $1, 'todo', '{"kind":"system","id":"test"}'::jsonb, $1)
	`, greater); err != nil {
		t.Fatalf("seed issue %s: %v", greater, err)
	}
	if _, err := pool.Exec(ctx, `
		insert into repo_projects (repo, project, created_by, is_default, renamed_to)
		values ('OldCo/Gadgets', 'GZMO', '{"kind":"system","id":"delivery-test"}'::jsonb, false, $1)
	`, greaterRepo); err != nil {
		t.Fatalf("record a second rename pair of %s: %v", gadgetsOldRepo, err)
	}

	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: gadgetsOldRepo, Number: 241, Title: lesser + " and " + greater + ": the work, under an old name two pairs rename",
		URL: "https://github.com/" + gadgetsOldRepo + "/pull/241", Author: "octocat",
		CreatedAt: &merged, MergedAt: &merged,
		Attribution: &AttributionInputs{TitleKeys: []string{lesser, greater}},
	}); err != nil {
		t.Fatalf("seed the stored pull request under %s: %v", gadgetsOldRepo, err)
	}

	if _, err := NewAttributor(renamesOf(t, ctx, pool)).AttributePullRequests(ctx, pool, 100); err != nil {
		t.Fatalf("attribute with two rename pairs of one old name: %v", err)
	}
	if got := storedIssueKey(t, ctx, pool, gadgetsOldRepo, 241); got != greater {
		t.Fatalf("the issue of the row stored under %s = %s, want %s: of the pairs that rename %s to %s and to %s, the greater new name wins",
			gadgetsOldRepo, got, greater, gadgetsOldRepo, gadgetsRepo, greaterRepo)
	}
}

// TestAStoredPullRequestOnTheNewNameIsCreditedByAnIssueItCitesUnderTheOldName: the cited-issue
// source compares every spelling of each URL the body cites (refs.URLSpellingsSQL over the
// batch's own column), so a pull request on the new name whose body cites an issue under the
// old name credits the Dispatch issue that links it under the new name. Its title names nothing.
func TestAStoredPullRequestOnTheNewNameIsCreditedByAnIssueItCitesUnderTheOldName(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedRenamedGadgets(t, ctx, pool)
	own := seedGadgetsIssue(t, ctx, pool, 13)
	if _, err := pool.Exec(ctx, `
		insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')
	`, own, "https://github.com/"+gadgetsRepo+"/issues/600"); err != nil {
		t.Fatalf("link %s to its GitHub issue under the new name: %v", own, err)
	}

	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: gadgetsRepo, Number: 242, Title: "Work that names no issue",
		URL: "https://github.com/" + gadgetsRepo + "/pull/242", Author: "octocat",
		CreatedAt: &merged, MergedAt: &merged,
		Attribution: &AttributionInputs{CitedIssues: []string{"https://github.com/OldCo/Gadgets/issues/600"}},
	}); err != nil {
		t.Fatalf("seed the stored pull request under %s: %v", gadgetsRepo, err)
	}

	if _, err := NewAttributor(renamesOf(t, ctx, pool)).AttributePullRequests(ctx, pool, 100); err != nil {
		t.Fatalf("attribute: %v", err)
	}
	if got := storedIssueKey(t, ctx, pool, gadgetsRepo, 242); got != own {
		t.Fatalf("the issue of %s#242 = %s, want %s: its body cites the issue %s links, under %s",
			gadgetsRepo, got, own, own, gadgetsOldRepo)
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

	if _, err := unrenamed().AttributePullRequests(ctx, pool, 100); err != nil {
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

	if _, err := unrenamed().AttributePullRequests(ctx, pool, 100); err != nil {
		t.Fatalf("attribute: %v", err)
	}
	if got := storedIssueKey(t, ctx, pool, "acme/widgets", 221); got != "ATTR-221" {
		t.Fatalf("a title naming two issues of acme/widgets = %s, want ATTR-221, the first of them", got)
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

	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), unrenamed()).runOnce(ctx)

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
