package delivery

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The repositories and issues of the settlement rows: acme/tools is the name the repository is
// called today, acme/widgets the name it was renamed away from (a repo_projects pair), and
// other/repo an unrelated repository that holds pull requests of the same numbers. ACME-1 resolves
// to acme/tools and is attributed its pull requests; ACME-2 resolves to acme/docs and holds a pull
// request of acme/tools through a link alone; ACME-OTHER resolves to other/repo.
const (
	marksRepo      = "acme/tools"
	marksOldRepo   = "acme/widgets"
	marksOtherRepo = "other/repo"
	marksIssue     = "ACME-1"
	marksLinked    = "ACME-2"
	marksOther     = "ACME-OTHER"
)

// seedMarksIssues writes the projects and issues of the settlement rows, and the rename pair
// acme/widgets to acme/tools.
func seedMarksIssues(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	seedProjectRepository(t, ctx, pool, "ACME", "Acme", marksRepo)
	seedProjectRepository(t, ctx, pool, "OTHER", "Other", marksOtherRepo)
	for _, issue := range []struct {
		key, project string
		number       int
		repo         *string
	}{
		{marksIssue, "ACME", 1, nil},
		{marksLinked, "ACME", 2, new("acme/docs")},
		{marksOther, "OTHER", 1, nil},
	} {
		if _, err := pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, status, created_by, rank, repo)
			values ($1, $2, $3, $1, 'todo', '{"kind":"system","id":"test"}'::jsonb, $1, $4)
		`, issue.key, issue.project, issue.number, issue.repo); err != nil {
			t.Fatalf("seed issue %s: %v", issue.key, err)
		}
	}
	if _, err := pool.Exec(ctx, `
		insert into repo_projects (repo, project, created_by, is_default, renamed_to)
		values ($1, 'ACME', '{"kind":"system","id":"delivery-test"}'::jsonb, false, $2)
	`, marksOldRepo, marksRepo); err != nil {
		t.Fatalf("record %s as renamed to %s: %v", marksOldRepo, marksRepo, err)
	}
}

// storeMarksHead writes the head row of repo's pull request number at sha in state, attributed
// to issue ("" for none), as plain SQL: what the row holds is the row's subject here, not how a
// writer arrives at it.
func storeMarksHead(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int, sha, state, issue string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at)
		values ($1, $2, $3, 'topic', 'main', $4, nullif($5, ''), now(), now())
	`, repo, number, sha, state, issue); err != nil {
		t.Fatalf("store %s#%d %s at %.7s: %v", repo, number, state, sha, err)
	}
}

// linkPullRequest records that issue links repo's pull request number.
func linkPullRequest(t *testing.T, ctx context.Context, pool *store.Pool, issue, repo string, number int) {
	t.Helper()
	if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
		issue, fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)); err != nil {
		t.Fatalf("link %s to %s#%d: %v", issue, repo, number, err)
	}
}

// clearMarks deletes every mark, so a row reads only the marks its own write left.
func clearMarks(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(ctx, `delete from check_states_owed`); err != nil {
		t.Fatalf("clear the marks: %v", err)
	}
}

// marksByIssue is how many marks each issue holds.
func marksByIssue(t *testing.T, ctx context.Context, pool *store.Pool) map[string]int {
	t.Helper()
	rows, err := pool.Query(ctx, `select issue_key, count(*)::int from check_states_owed group by issue_key`)
	if err != nil {
		t.Fatalf("read the marks: %v", err)
	}
	defer rows.Close()
	marks := map[string]int{}
	for rows.Next() {
		var issue string
		var count int
		if err := rows.Scan(&issue, &count); err != nil {
			t.Fatalf("read a mark: %v", err)
		}
		marks[issue] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the marks: %v", err)
	}
	return marks
}

// settlementPayload is the listener's settlement of repo's pull request number at sha, with one
// green run (cistore.Summary), as the summary loop publishes it.
func settlementPayload(repo string, number int, sha string) string {
	return fmt.Sprintf(`{"kind":"checks","repo":%q,"number":"%d","sha":%q,`+
		`"check_runs":[{"name":"acme-unit","id":901,"conclusion":"success"}],"generation":2,`+
		`"failed":{"count":0,"checks":[]},"running":{"count":0,"checks":[]},"passed":{"count":1,"checks":["acme-unit"]},`+
		`"queued":{"count":0,"checks":[]},"cancelled":{"count":0,"checks":[]},"skipped":{"count":0,"checks":[]},"failing_checks":[]}`,
		repo, number, sha)
}

// TestASettlementOfAPullRequestsChecksMarksItsIssue: the listener's settlement of a pull request's
// checks (notifications.github.<owner>.<repo>.pr.<n>.checks), delivered to the intake with the
// merge window holding acme/tools alone, marks the check states of every issue that holds the
// open pull request: the issue its row is attributed to and the issue whose link names it, one
// mark each; a settlement of acme/tools also records the window's facts, and one of a repository
// outside the window marks alone. A settlement of a pull request that is closed, or that no issue
// holds, marks nothing; nor does one of an unheld acme/tools#73 mark ACME-OTHER, which holds
// other/repo#73 (and neither does a write of acme/tools#73's head row): the mark binds the
// repository the settlement names, not the number alone. Where the canonical row is closed while
// a row under the repository's old name is still open, and where the canonical row is open and
// held by no issue while an old-name row is attributed to ACME-1, a settlement under either name
// marks nothing: the mark reads the one row that wins across the repository's names, and marks
// only while that row is open, only its issue and its links' issues. It fails at main, where the
// intake drops a settlement of a repository outside the window and marks nothing for one inside it.
func TestASettlementOfAPullRequestsChecksMarksItsIssue(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedMarksIssues(t, ctx, pool)
	natsClient := intakeTestClient(t)
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(),
		events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor(renamesOf(t, ctx, pool)))
	intake.windowRepos = []string{marksRepo}
	startIntake(t, intake)
	awaitBoundDurable(t, natsClient)

	const (
		h1 = "1111111111111111111111111111111111111111"
		h2 = "2222222222222222222222222222222222222222"
	)
	settle := func(repo string, number int, sha string) map[string]int {
		t.Helper()
		owner, name, _ := strings.Cut(repo, "/")
		publishGitHubEnvelope(t, natsClient, contracts.GithubSubject(owner, name, fmt.Sprintf("pr.%d.checks", number)),
			settlementPayload(repo, number, sha))
		awaitAcknowledged(t, natsClient)
		return marksByIssue(t, ctx, pool)
	}
	want := func(what string, got, want map[string]int) {
		t.Helper()
		if !maps.Equal(got, want) {
			t.Fatalf("%s: the marks are %v, want %v", what, got, want)
		}
	}

	storeMarksHead(t, ctx, pool, marksRepo, 70, h1, "open", marksIssue)
	linkPullRequest(t, ctx, pool, marksLinked, marksRepo, 70)
	storeMarksHead(t, ctx, pool, marksOtherRepo, 76, h1, "open", marksOther)
	storeMarksHead(t, ctx, pool, marksRepo, 71, h1, "closed", marksIssue)
	storeMarksHead(t, ctx, pool, marksRepo, 72, h1, "open", "")
	storeMarksHead(t, ctx, pool, marksRepo, 73, h1, "open", "")
	storeMarksHead(t, ctx, pool, marksOtherRepo, 73, h1, "open", marksOther)
	storeMarksHead(t, ctx, pool, marksRepo, 74, h1, "closed", marksIssue)
	storeMarksHead(t, ctx, pool, marksOldRepo, 74, h1, "open", marksIssue)
	storeMarksHead(t, ctx, pool, marksRepo, 75, h1, "open", "")
	storeMarksHead(t, ctx, pool, marksOldRepo, 75, h1, "open", marksIssue)

	clearMarks(t, ctx, pool)
	want("the settlement of acme/tools#70, attributed to ACME-1 and linked by ACME-2", settle(marksRepo, 70, h1),
		map[string]int{marksIssue: 1, marksLinked: 1})
	if checked := windowCheckRows(t, ctx, pool, marksRepo, 70, h1); checked != 1 {
		t.Fatalf("the settlement of acme/tools#70, a repository of the merge window, left %d rows of the window's checks at %.7s, want 1", checked, h1)
	}
	clearMarks(t, ctx, pool)
	want("the settlement of other/repo#76, outside the merge window", settle(marksOtherRepo, 76, h1), map[string]int{marksOther: 1})
	if checked := windowCheckRows(t, ctx, pool, marksOtherRepo, 76, h1); checked != 0 {
		t.Fatalf("the settlement of other/repo#76, outside the merge window, left %d rows of the window's checks, want none", checked)
	}
	clearMarks(t, ctx, pool)
	want("the settlement of acme/tools#71, which is closed", settle(marksRepo, 71, h1), map[string]int{})
	want("the settlement of acme/tools#72, which no issue holds", settle(marksRepo, 72, h1), map[string]int{})
	want("the settlement of acme/tools#73, which no issue holds, beside other/repo#73 of ACME-OTHER", settle(marksRepo, 73, h1), map[string]int{})
	if _, err := pool.Exec(ctx, `update pull_request_heads set head_sha = $1 where repo = $2 and number = 73`, h2, marksRepo); err != nil {
		t.Fatalf("move acme/tools#73: %v", err)
	}
	want("a write of acme/tools#73's head row, beside other/repo#73 of ACME-OTHER", marksByIssue(t, ctx, pool), map[string]int{})
	for _, repo := range []string{marksRepo, marksOldRepo} {
		want(fmt.Sprintf("the settlement of #74 under %s: acme/tools#74 closed beside an open acme/widgets#74", repo),
			settle(repo, 74, h1), map[string]int{})
		want(fmt.Sprintf("the settlement of #75 under %s: acme/tools#75 open and unheld beside acme/widgets#75 of ACME-1", repo),
			settle(repo, 75, h1), map[string]int{})
	}
}

// windowCheckRows is how many rows of the merge window's checks repo's pull request number holds
// at head (pull_request_window_checks, recordWindowObservation).
func windowCheckRows(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int, head string) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(ctx, `select count(*) from pull_request_window_checks where repo = $1 and number = $2 and head_sha = $3`,
		repo, number, head).Scan(&rows); err != nil {
		t.Fatalf("read the window's checks of %s#%d: %v", repo, number, err)
	}
	return rows
}
