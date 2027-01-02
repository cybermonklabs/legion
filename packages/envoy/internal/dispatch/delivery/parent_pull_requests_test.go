package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	parentRepo = "upstream/widgets"
	forkRepo   = "acme/widgets"
)

// parentPullJSON is the parent's pull request as GitHub answers it, with GitHub's ids: its own id,
// its base repository's (the parent's) and its head repository's (the fork's), the id the fork's
// project records for the fork (testRepositoryID, recordProjectRepositoryIDs).
func parentPullJSON(number int, title, headRef, headSHA, state string) map[string]any {
	return map[string]any{
		"id":     testPullRequestID(parentRepo, number),
		"number": number, "title": title, "body": "",
		"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", parentRepo, number),
		"state":    state, "merged": false, "updated_at": "2026-12-10T05:13:17Z",
		"head": map[string]any{"ref": headRef, "sha": headSHA, "repo": repositoryJSON(forkRepo, testRepositoryID(forkRepo))},
		"base": map[string]any{"ref": "main", "repo": repositoryJSON(parentRepo, testRepositoryID(parentRepo))},
	}
}

// repositoryJSON is a repository as a pull request's head or base names it: its name and GitHub's
// id of it. A rename keeps the id, so a renamed repository is named with its old id.
func repositoryJSON(name string, id int64) map[string]any {
	return map[string]any{"full_name": name, "id": id}
}

type parentRow struct {
	repo, headSHA, state, url, mergeCommit string
	readVia, issueKey                      *string
	source                                 string
	complete                               bool
	checkedAt, mergedAt                    *time.Time
}

func readParentRow(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) (parentRow, bool) {
	t.Helper()
	var row parentRow
	err := pool.QueryRow(ctx, `
		select repo, head_sha, state, url, merge_commit_sha, read_via, issue_key, attribution_source,
			attribution_complete, checked_at, merged_at
		from pull_request_heads where repo = $1 and number = $2
	`, repo, number).Scan(&row.repo, &row.headSHA, &row.state, &row.url, &row.mergeCommit, &row.readVia, &row.issueKey,
		&row.source, &row.complete, &row.checkedAt, &row.mergedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return parentRow{}, false
	}
	if err != nil {
		t.Fatalf("read the row of %s#%d: %v", repo, number, err)
	}
	return row, true
}

func (r parentRow) readViaText() string {
	if r.readVia == nil {
		return ""
	}
	return *r.readVia
}

func serveForkOf(t *testing.T, fake *fakeGitHub, fork, parent string) *atomic.Int32 {
	t.Helper()
	reads := &atomic.Int32{}
	fake.handle("GET /repos/"+fork, func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		mustEncode(t, w, map[string]any{"full_name": fork, "fork": true, "parent": map[string]any{"full_name": parent}})
	})
	return reads
}

func TestAForkCommitsParentPullRequestIsStoredUnderItsOwnRepository(t *testing.T) {
	t.Parallel()
	const sha = "38a8ce3c5f0000000000000000000000000000a1"
	for _, tc := range []struct {
		name      string
		installed bool
		renamed   string
		sibling   string
		wantKey   string
		wantVia   string
	}{
		{name: "an uninstalled parent", wantKey: parentRepo, wantVia: forkRepo},
		{name: "an installed parent", installed: true, wantKey: forkRepo},
		{name: "a renamed repository", installed: true, renamed: "acme/renamed", wantKey: forkRepo},
		{name: "a sibling fork", sibling: "sibling/widgets"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 3)
			fake := newFakeGitHub(t)
			if !tc.installed {
				fake.answerInstallation(parentRepo, http.StatusNotFound)
			}
			fake.answerInstallation("sibling/widgets", http.StatusNotFound)
			siblingLookups := countLookups(t, fake, "sibling/widgets")
			serveForkOf(t, fake, forkRepo, parentRepo)
			var renamedLookups atomic.Int32
			fake.handle("GET /repos/acme/renamed/installation", func(w http.ResponseWriter, _ *http.Request) {
				renamedLookups.Add(1)
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"message":"Not Found"}`)
			})
			pull := parentPullJSON(22415, "Fix the popup", "legion/HEAD-3", sha, "open")
			if tc.renamed != "" {
				pull["id"] = testPullRequestID(forkRepo, 22415)
				pull["html_url"] = "https://github.com/" + tc.renamed + "/pull/22415"
				pull["head"].(map[string]any)["repo"] = repositoryJSON(tc.renamed, testRepositoryID(forkRepo))
				pull["base"].(map[string]any)["repo"] = repositoryJSON(tc.renamed, testRepositoryID(forkRepo))
			}
			if tc.sibling != "" {
				pull["id"] = testPullRequestID(tc.sibling, 22415)
				pull["html_url"] = "https://github.com/" + tc.sibling + "/pull/22415"
				pull["base"].(map[string]any)["repo"] = repositoryJSON(tc.sibling, testRepositoryID(tc.sibling))
			}
			fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{pull})
			})

			written, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, fake.newTestClient(), nil, forkRepo, sha, time.Now())
			if tc.wantKey == "" {
				if err != nil || written != 0 {
					t.Fatalf("the read-through wrote %d rows, %v; want none and no error: a sibling's pull request is neither the fork's nor its parent's", written, err)
				}
				for _, repo := range []string{forkRepo, parentRepo, tc.sibling} {
					if row, held := readParentRow(t, ctx, pool, repo, 22415); held {
						t.Fatalf("a row is stored as (%s, 22415): %+v", repo, row)
					}
				}
				if lookups := siblingLookups.of(tc.sibling); lookups != 0 {
					t.Fatalf("the read looked up the installation of %s %d times, want none: it is no parent of the fork", tc.sibling, lookups)
				}
				return
			}
			if err != nil || written != 1 {
				t.Fatalf("the read-through wrote %d rows, %v; want 1 and no error", written, err)
			}
			row, stored := readParentRow(t, ctx, pool, tc.wantKey, 22415)
			if !stored {
				t.Fatalf("no row is stored as (%s, 22415)", tc.wantKey)
			}
			if row.readViaText() != tc.wantVia {
				t.Fatalf("(%s, 22415).read_via = %q, want %q", tc.wantKey, row.readViaText(), tc.wantVia)
			}
			if creditedTo(row.issueKey) != issue || row.source != string(sourceBranch) || !row.complete || row.state != "open" {
				t.Fatalf("(%s, 22415) = %s by %q, complete %v, %s; want %s by its branch, complete, open",
					tc.wantKey, creditedTo(row.issueKey), row.source, row.complete, row.state, issue)
			}
			for _, other := range []string{forkRepo, parentRepo, "acme/renamed"} {
				if other == tc.wantKey {
					continue
				}
				if _, held := readParentRow(t, ctx, pool, other, 22415); held {
					t.Fatalf("a second row is stored as (%s, 22415)", other)
				}
			}
			attributed, err := NewAttributor().HeadAttributedTo(ctx, pool, issue, sha)
			if err != nil || !attributed {
				t.Fatalf("HeadAttributedTo(%s, the fork's commit) = %v, %v; want true", issue, attributed, err)
			}
			if lookups := renamedLookups.Load(); lookups != 0 {
				t.Fatalf("the read looked up the installation of acme/renamed %d times, want none: a rename names no parent", lookups)
			}
		})
	}
}

func TestAParentPullRequestsCommitTrailersAreReadFromItsOwnRepository(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 4)
	const sha = "31313131313131313131313131313131313131a2"
	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	serveForkOf(t, fake, forkRepo, parentRepo)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{parentPullJSON(31, "Tidy the popup", "fix", sha, "open")})
	})
	var parentCommitReads, forkCommitReads atomic.Int32
	fake.handle("GET /repos/upstream/widgets/pulls/31/commits", func(w http.ResponseWriter, r *http.Request) {
		parentCommitReads.Add(1)
		if id := installationIDFromToken(r); id != 1 {
			t.Errorf("the parent's commits were read with installation %d's token, want the fork's, 1", id)
		}
		mustEncode(t, w, []any{map[string]any{"sha": sha, "commit": map[string]any{"message": "fix: the popup\n\nDispatch: " + issue}}})
	})
	fake.handle("GET /repos/acme/widgets/pulls/31/commits", func(w http.ResponseWriter, _ *http.Request) {
		forkCommitReads.Add(1)
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})

	if _, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, fake.newTestClient(), nil, forkRepo, sha, time.Now()); err != nil {
		t.Fatalf("read through the fork's commit: %v", err)
	}
	row, stored := readParentRow(t, ctx, pool, parentRepo, 31)
	if !stored {
		t.Fatalf("no row is stored as (%s, 31)", parentRepo)
	}
	if creditedTo(row.issueKey) != issue || !row.complete {
		t.Fatalf("(%s, 31) = %s, complete %v; want %s from its commit trailer, complete", parentRepo, creditedTo(row.issueKey), row.complete, issue)
	}
	if reads := forkCommitReads.Load(); reads != 0 {
		t.Fatalf("the fork's commits route of #31 was read %d times, want none: the pull request is the parent's", reads)
	}
	if reads := parentCommitReads.Load(); reads != 1 {
		t.Fatalf("the parent's commits of #31 were read %d times, want once", reads)
	}
}

func TestARecordTimeReadRecordsTheForksGitHubIDAndCreditsTheParentsPullRequestAtOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 5)
	if _, err := pool.Exec(ctx, `delete from project_repository_ids where repo = $1`, forkRepo); err != nil {
		t.Fatal(err)
	}
	const sha = "51515151515151515151515151515151515151a5"
	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	forkReads := serveForkOf(t, fake, forkRepo, parentRepo)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{parentPullJSON(51, "Fix the popup", "legion/"+issue, sha, "open")})
	})

	client := fake.newTestClient()
	recorded := func() int64 {
		t.Helper()
		var id int64
		if err := pool.QueryRow(ctx, `select coalesce((select repository_id from project_repository_ids
			where project = $1 and repo = $2), 0)`, deliveryProject, forkRepo).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	if _, err := NewAttributor().ReadCommitPulls(ctx, pool, client, nil, forkRepo, sha, time.Now()); err != nil {
		t.Fatalf("read the fork's commit read-only: %v", err)
	}
	if id := recorded(); id != 0 {
		t.Fatalf("a read-only read recorded GitHub id %d for %s", id, forkRepo)
	}
	if _, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, client, nil, forkRepo, sha, time.Now()); err != nil {
		t.Fatalf("read through the fork's commit: %v", err)
	}
	row, stored := readParentRow(t, ctx, pool, parentRepo, 51)
	if id := recorded(); id != testRepositoryID(forkRepo) || !stored || creditedTo(row.issueKey) != issue || !row.complete {
		t.Fatalf("after the first write %s holds GitHub id %d for %s (want %d), and (%s, 51) is stored %v, credited to %s, complete %v; want it credited to %s",
			deliveryProject, id, forkRepo, testRepositoryID(forkRepo), parentRepo, stored, creditedTo(row.issueKey), row.complete, issue)
	}
	if reads := forkReads.Load(); reads != 2 {
		t.Fatalf("the two reads made %d reads of %s, want one each, the read that names its parent", reads, forkRepo)
	}
}

func TestAForksCIRecordMarksTheIssueOfTheParentsPullRequestItReads(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 5)
	const sha = "7070707070707070707070707070707070707070"
	readAt := time.Now()
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: parentRepo, Number: 70, HeadSHA: sha, HeadRef: "legion/" + issue, BaseRef: "main", State: "open",
		IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
		URL: parentURL(70), ReadVia: forkRepo, EventAt: &readAt, CheckedAt: &readAt,
	}); err != nil {
		t.Fatalf("store (%s, 70): %v", parentRepo, err)
	}
	marks := func(write string, args ...any) int {
		t.Helper()
		if _, err := pool.Exec(ctx, `delete from check_states_owed`); err != nil {
			t.Fatalf("clear the marks: %v", err)
		}
		if _, err := pool.Exec(ctx, write, args...); err != nil {
			t.Fatalf("write %q: %v", write, err)
		}
		var count int
		if err := pool.QueryRow(ctx, `select count(*) from check_states_owed where issue_key = $1`, issue).Scan(&count); err != nil {
			t.Fatalf("count the marks of %s: %v", issue, err)
		}
		return count
	}
	if got := marks(recordWatchWrite, forkRepo, 70, sha, readAt.Add(time.Hour), true, readAt); got != 1 {
		t.Errorf("a write of the fork's record of #70 marked %s %d times, want once", issue, got)
	}
	const oweCommit = `select check_states_owe_commit($1, $2)`
	if got := marks(oweCommit, forkRepo, sha); got != 1 {
		t.Errorf("a change of the fork's record at %s marked %s %d times, want once", sha, issue, got)
	}
	if got := marks(settledPullRequestOwed, forkRepo, 70); got != 1 {
		t.Errorf("the settlement of the fork's #70 marked %s %d times, want once", issue, got)
	}
	if got := marks(settledPullRequestOwed, forkRepo, 71); got != 0 {
		t.Errorf("the settlement of the fork's #71 marked %s %d times, want none: no row holds it", issue, got)
	}
	if got := marks(settledPullRequestOwed, "other/fork", 70); got != 0 {
		t.Errorf("the settlement of other/fork#70 marked %s %d times, want none: the row is read through %s", issue, got, forkRepo)
	}
	if got := marks(recordWatchWrite, forkRepo, 70, sha, readAt.Add(time.Hour), false, readAt); got != 0 {
		t.Errorf("a write of the fork's record of #70 that owes no mark marked %s %d times, want none", issue, got)
	}
	if got := marks(oweCommit, "other/fork", sha); got != 0 {
		t.Errorf("a change of other/fork's record at %s marked %s %d times, want none: the row is read through %s", sha, issue, got, forkRepo)
	}
	if got := marks(oweCommit, forkRepo, "7171717171717171717171717171717171717171"); got != 0 {
		t.Errorf("a change of the fork's record at another commit marked %s %d times, want none", issue, got)
	}
}

func TestTheNewestHeadOfAParentsPullRequestIsTheForksCommit(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 6)
	const head, merge = "8080808080808080808080808080808080808080", "8181818181818181818181818181818181818181"
	at := time.Now().Add(-time.Hour)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: parentRepo, Number: 80, HeadSHA: head, HeadRef: "legion/" + issue, BaseRef: "main", State: "merged",
		IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
		URL: parentURL(80), ReadVia: forkRepo, MergeCommitSHA: merge, MergedAt: &at, EventAt: &at, CheckedAt: &at,
	}); err != nil {
		t.Fatalf("store (%s, 80): %v", parentRepo, err)
	}
	newest, found, err := NewestPullRequestHead(ctx, pool, issue, HeadAnswers{})
	if err != nil || !found || newest.Repo != forkRepo || newest.Number != 80 || newest.HeadSHA != head {
		t.Fatalf("the newest head of %s = %+v (found %v, %v), want #80 at %s of %s", issue, newest, found, err, head, forkRepo)
	}
}

func TestTheMoveLeavesARowReplacedDuringItsGuardRead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 7)
	readAt := time.Now().Add(-48 * time.Hour)
	storeForkKeyedRow(t, ctx, pool, 90, "https://github.com/acme/widgets/pull/90", "open", issue, readAt)
	reconcile := NewReconcile(pool, nil, events.NewBroker(), NewAttributor())
	if moved, err := reconcile.moveParentRow(ctx, parentRowCandidate{repo: forkRepo, number: 90, urlRepo: parentRepo}); err != nil || moved {
		t.Fatalf("move (%s, 90) = %v, %v; want no move and no error", forkRepo, moved, err)
	}
	if _, held := readParentRow(t, ctx, pool, parentRepo, 90); held {
		t.Fatalf("(%s, 90) was moved to %s, though its url names its own repository", forkRepo, parentRepo)
	}
	if row, held := readParentRow(t, ctx, pool, forkRepo, 90); !held || row.readVia != nil {
		t.Fatalf("(%s, 90) = %+v (held %v), want it as stored", forkRepo, row, held)
	}
}

// A move takes the link-read keys of its two repositories in one statement, in the order of the
// keys, as the walk of stored pull requests takes its pairs (lockStoredPullRequestHeads), so the
// two never wait on each other in a cycle: while another transaction holds the lower key, the move
// waits for it holding neither, and while another holds the higher key, the move waits for it
// holding the lower one, which it took first.
func TestAMoveTakesTheLinkReadKeysOfBothRepositoriesInTheirOrder(t *testing.T) {
	t.Parallel()
	const number = 91
	for _, holdsLower := range []bool{true, false} {
		name := "the higher key held"
		if holdsLower {
			name = "the lower key held"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			var forkFirst bool
			if err := pool.QueryRow(ctx, `select hashtextextended('pull-request-link-read:' || lower($1) || '#' || $3::bigint::text, 0)
				< hashtextextended('pull-request-link-read:' || lower($2) || '#' || $3::bigint::text, 0)`, forkRepo, parentRepo, number).Scan(&forkFirst); err != nil {
				t.Fatal(err)
			}
			lower, higher := parentRepo, forkRepo
			if forkFirst {
				lower, higher = forkRepo, parentRepo
			}
			held, other := higher, lower
			if holdsLower {
				held, other = lower, higher
			}
			holder, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			if _, err := advisorystore.LockPullRequestLinkReads(held, []int64{int64(number)}).Exec(ctx, holder); err != nil {
				t.Fatalf("hold the link-read key of %s#%d: %v", held, number, err)
			}
			reconcile := NewReconcile(pool, nil, events.NewBroker(), NewAttributor())
			done := make(chan error, 1)
			go func() {
				_, err := reconcile.moveParentRow(ctx, parentRowCandidate{repo: higher, number: number, urlRepo: lower})
				done <- err
			}()
			testwait.Eventually(t, "the move to wait for the held key", func() bool { return advisoryWaiter(t, ctx, pool) })
			free, err := advisorystore.TryPullRequestLinkReadShared(other, number).Try(ctx, holder)
			if err != nil {
				t.Fatal(err)
			}
			if holdsLower && !free {
				t.Errorf("the move holds the link-read key of %s#%d while it waits for %s#%d's", higher, number, lower, number)
			}
			if !holdsLower && free {
				t.Errorf("the move waits for the link-read key of %s#%d without the lower key of %s#%d, want it taken first", higher, number, lower, number)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatalf("move (%s, %d): %v", higher, number, err)
			}
		})
	}
}

func TestAParentsMergeIsNoMergeOfTheForkAndNoLinkedHead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	holder, linker := seedHeadIssue(t, ctx, pool, 8), seedHeadIssue(t, ctx, pool, 9)
	const head, merge = "9595959595959595959595959595959595959595", "9696969696969696969696969696969696969696"
	at := time.Now().Add(-time.Hour)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: parentRepo, Number: 95, HeadSHA: head, HeadRef: "legion/" + holder, BaseRef: "main", State: "merged",
		IssueKey: &holder, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
		URL: parentURL(95), ReadVia: forkRepo, MergeCommitSHA: merge, MergedAt: &at, EventAt: &at, CheckedAt: &at,
	}); err != nil {
		t.Fatalf("store (%s, 95): %v", parentRepo, err)
	}
	if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, linker, parentURL(95)); err != nil {
		t.Fatalf("link %s to %s#95: %v", linker, parentRepo, err)
	}
	merges, err := NewAttributor().MergeOfIssue(ctx, pool, holder, store.RepositoryWalk{}, HeadAnswers{})
	if err != nil || len(merges) != 0 {
		t.Fatalf("the merges of %s = %+v, %v; want none: the merge is the parent's", holder, merges, err)
	}
	heads, err := NewAttributor().HeadsAttributedTo(ctx, pool, linker, HeadAnswers{}, nil, nil)
	if err != nil {
		t.Fatalf("read the heads of %s: %v", linker, err)
	}
	for _, held := range heads {
		if held.Number == 95 {
			t.Fatalf("%s holds %+v, a head of the parent's pull request it links, want none", linker, held)
		}
	}
}

func storeParentRow(t *testing.T, ctx context.Context, pool *store.Pool, number int, head, issue string, readAt time.Time) {
	t.Helper()
	updated := time.Date(2026, 12, 10, 5, 13, 17, 0, time.UTC)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: parentRepo, Number: number, HeadSHA: head, HeadRef: "legion/" + issue, BaseRef: "main", State: "open",
		IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
		URL: parentURL(number), ReadVia: forkRepo, EventAt: &updated, CheckedAt: &readAt,
	}); err != nil {
		t.Fatalf("store (%s, %d): %v", parentRepo, number, err)
	}
}

func TestTheHeadPassLeavesOutAParentsPullRequest(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	stamped := time.Now().Add(-2 * time.Hour)
	rows := []struct {
		repo    string
		number  int
		state   string
		readVia string
		read    *time.Time
		rule    int
	}{
		{parentRepo, 80, "open", forkRepo, nil, AttributionRuleVersion},
		{parentRepo, 81, "merged", forkRepo, nil, AttributionRuleVersion},
		{parentRepo, 82, "open", forkRepo, &stamped, AttributionRuleVersion - 1},
		{forkRepo, 83, "open", "", nil, AttributionRuleVersion},
		{forkRepo, 84, "merged", "", nil, AttributionRuleVersion},
		{forkRepo, 85, "open", "", &stamped, AttributionRuleVersion - 1},
	}
	for _, row := range rows {
		if _, err := pool.Exec(ctx, `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key,
				attribution_source, title, url, read_via, event_at, checked_at, attribution_rule)
			values ($1, $2, $3, 'legion/work', 'main', $4, $5, 'branch', 'the work', $6, nullif($7, ''), $8, $9, $10)
		`, row.repo, row.number, fmt.Sprintf("%040x", row.number), row.state, issue,
			fmt.Sprintf("https://github.com/%s/pull/%d", row.repo, row.number), row.readVia, stamped, row.read, row.rule); err != nil {
			t.Fatalf("store (%s, %d): %v", row.repo, row.number, err)
		}
	}

	stale, err := ListStalePullRequestHeads(ctx, pool, 100)
	if err != nil {
		t.Fatalf("list the stale heads: %v", err)
	}
	offered := map[int]bool{}
	for _, head := range stale {
		offered[head.Number] = true
	}
	for _, number := range []int{83, 84, 85} {
		if !offered[number] {
			t.Fatalf("control: the head pass is not offered (%s, %d), which has no read_via; the query sees none of these rows", forkRepo, number)
		}
	}
	for _, number := range []int{80, 81, 82} {
		if offered[number] {
			t.Errorf("the head pass is offered (%s, %d), a parent's pull request read through %s", parentRepo, number, forkRepo)
		}
	}
}

func TestPreReleaseMergedHeadsWithoutIdentityAreOfferedToTheirReader(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	checked := time.Now().Add(-2 * time.Hour)
	for _, row := range []struct {
		repo, via string
		number    int
	}{
		{repo: forkRepo, number: 84},
		{repo: parentRepo, via: forkRepo, number: 85},
	} {
		if _, err := pool.Exec(ctx, `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key,
				attribution_source, title, url, read_via, checked_at, attribution_rule, attribution_complete)
			values ($1, $2, $3, 'legion/work', 'main', 'merged', $4, 'branch', 'the work', $5, nullif($6, ''), $7, 18, true)
		`, row.repo, row.number, fmt.Sprintf("%040x", row.number), issue,
			fmt.Sprintf("https://github.com/%s/pull/%d", row.repo, row.number), row.via, checked); err != nil {
			t.Fatal(err)
		}
	}

	heads, err := ListStalePullRequestHeads(ctx, pool, 100)
	if err != nil || len(heads) != 1 || heads[0].Repo != forkRepo || heads[0].Number != 84 {
		t.Errorf("head pass got %+v, %v, want only %s#84", heads, err, forkRepo)
	}
	parents, err := listDueParentPullRequests(ctx, pool, checked.Add(ParentPullRequestReadEvery), ParentPullRequestReadEvery, 100)
	if err != nil || len(parents) != 1 || parents[0].Repo != parentRepo || parents[0].Number != 85 {
		t.Errorf("parent pass got %+v, %v, want only %s#85", parents, err, parentRepo)
	}
}

func TestAFailedInstallationLookupOfAParentSkipsOnlyItsAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		suspended    bool
		status       int
		parentStatus int
		wantKey      string
		wantVia      string
	}{
		{name: "a failed lookup", status: http.StatusInternalServerError},
		{name: "a failed read of the fork's parent", parentStatus: http.StatusInternalServerError},
		{name: "a suspended installation", suspended: true, wantKey: parentRepo, wantVia: forkRepo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 3)
			const sha = "6060606060606060606060606060606060606060"
			fake := newFakeGitHub(t)
			switch {
			case tc.suspended:
				fake.suspendInstallation(parentRepo)
			case tc.status != 0:
				fake.answerInstallation(parentRepo, tc.status)
			default:
				fake.answerInstallation(parentRepo, http.StatusNotFound)
			}
			if tc.parentStatus != 0 {
				fake.handle("GET /repos/"+forkRepo, func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(tc.parentStatus)
					fmt.Fprint(w, `{"message":"Server Error"}`)
				})
			} else {
				serveForkOf(t, fake, forkRepo, parentRepo)
			}
			own := parentPullJSON(61, "the work", "legion/"+issue, sha, "open")
			own["html_url"] = fmt.Sprintf("https://github.com/%s/pull/61", forkRepo)
			own["id"], own["base"].(map[string]any)["repo"] = testPullRequestID(forkRepo, 61), repositoryJSON(forkRepo, testRepositoryID(forkRepo))
			fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{parentPullJSON(60, "the work", "legion/"+issue, sha, "open"), own})
			})

			written, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, fake.newTestClient(), nil, forkRepo, sha, time.Now())
			if tc.wantKey == "" && err == nil {
				t.Fatal("the read-through reported a complete discovery after a transient lookup failure")
			}
			if tc.wantKey != "" && err != nil {
				t.Fatalf("the read-through answered %v for a suspended installation, want no error", err)
			}
			if row, held := readParentRow(t, ctx, pool, forkRepo, 61); !held || creditedTo(row.issueKey) != issue {
				t.Fatalf("the fork's own (%s, 61) = %+v (held %v), want it stored as %s", forkRepo, row, held, issue)
			}
			if tc.wantKey == "" {
				if written != 1 {
					t.Fatalf("the read-through wrote %d rows, want 1: the parent's answer is skipped", written)
				}
				for _, repo := range []string{forkRepo, parentRepo} {
					if row, held := readParentRow(t, ctx, pool, repo, 60); held {
						t.Fatalf("a row is stored as (%s, 60): %+v; want none, its lookup failed", repo, row)
					}
				}
				return
			}
			if written != 2 {
				t.Fatalf("the read-through wrote %d rows, want 2", written)
			}
			row, held := readParentRow(t, ctx, pool, tc.wantKey, 60)
			if !held || row.readViaText() != tc.wantVia {
				t.Fatalf("(%s, 60) = %+v (held %v), want it read via %q", tc.wantKey, row, held, tc.wantVia)
			}
		})
	}
}

func TestARateLimitOnTheParentsReadsStopsTheReadThrough(t *testing.T) {
	t.Parallel()
	limit := func(w http.ResponseWriter) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
	}
	for _, tc := range []struct {
		name          string
		limitsParent  bool
		limitsInstall bool
	}{
		{name: "the read of the fork's parent", limitsParent: true},
		{name: "the installation lookup of the parent", limitsInstall: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 3)
			const sha = "6262626262626262626262626262626262626262"
			fake := newFakeGitHub(t)
			var parentReads, lookups atomic.Int32
			fake.handle("GET /repos/"+forkRepo, func(w http.ResponseWriter, _ *http.Request) {
				parentReads.Add(1)
				if tc.limitsParent {
					limit(w)
					return
				}
				mustEncode(t, w, map[string]any{"full_name": forkRepo, "fork": true, "parent": map[string]any{"full_name": parentRepo}})
			})
			fake.handle("GET /repos/"+parentRepo+"/installation", func(w http.ResponseWriter, _ *http.Request) {
				lookups.Add(1)
				if tc.limitsInstall {
					limit(w)
					return
				}
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"Not Found"}`))
			})
			own := parentPullJSON(61, "the work", "legion/"+issue, sha, "open")
			own["html_url"] = fmt.Sprintf("https://github.com/%s/pull/61", forkRepo)
			own["id"], own["base"].(map[string]any)["repo"] = testPullRequestID(forkRepo, 61), repositoryJSON(forkRepo, testRepositoryID(forkRepo))
			fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{own,
					parentPullJSON(66, "the work", "legion/"+issue, sha, "open"),
					parentPullJSON(67, "the work", "legion/"+issue, sha, "open")})
			})

			_, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, fake.newTestClient(), nil, forkRepo, sha, time.Now())
			if _, limited := githubapp.AsRateLimit(err); !limited {
				t.Fatalf("the read-through answered %v; want the rate limit, so its caller does not complete its claim", err)
			}
			if row, held := readParentRow(t, ctx, pool, forkRepo, 61); !held || creditedTo(row.issueKey) != issue {
				t.Fatalf("control: the fork's own (%s, 61), named before the limit, = %+v (held %v), want it stored as %s", forkRepo, row, held, issue)
			}
			for _, number := range []int{66, 67} {
				for _, repo := range []string{forkRepo, parentRepo} {
					if row, held := readParentRow(t, ctx, pool, repo, number); held {
						t.Errorf("a row is stored as (%s, %d): %+v; want none, the read stopped at the limit", repo, number, row)
					}
				}
			}
			if got := parentReads.Load(); got != 1 {
				t.Errorf("the read asked for the parent of %s %d times, want once: it stops at the limit", forkRepo, got)
			}
			if want := map[bool]int32{true: 1, false: 0}[tc.limitsInstall]; lookups.Load() != want {
				t.Errorf("the read looked up the installation of %s %d times, want %d", parentRepo, lookups.Load(), want)
			}
		})
	}
}

func TestAParentPullRequestIsCreditedByNoTextItsMaintainersEdit(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	branched, cited := seedHeadIssue(t, ctx, pool, 3), seedHeadIssue(t, ctx, pool, 5)
	const citedIssue = "https://github.com/acme/widgets/issues/77"
	if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')`, cited, citedIssue); err != nil {
		t.Fatalf("link %s to %s: %v", cited, citedIssue, err)
	}
	const parentHead, ownHead = "4040404040404040404040404040404040404040", "4141414141414141414141414141414141414141"
	edited := func(pull map[string]any) map[string]any {
		pull["title"], pull["body"] = cited+": the popup", "Fixes "+citedIssue+"\n\nDispatch: "+cited
		return pull
	}
	own := edited(parentPullJSON(41, "", "legion/"+branched, ownHead, "open"))
	own["html_url"] = fmt.Sprintf("https://github.com/%s/pull/41", forkRepo)
	own["id"], own["base"].(map[string]any)["repo"] = testPullRequestID(forkRepo, 41), repositoryJSON(forkRepo, testRepositoryID(forkRepo))
	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	serveForkOf(t, fake, forkRepo, parentRepo)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("sha") {
		case parentHead:
			mustEncode(t, w, []any{edited(parentPullJSON(40, "", "legion/"+branched, parentHead, "open"))})
		case ownHead:
			mustEncode(t, w, []any{own})
		default:
			mustEncode(t, w, []any{})
		}
	})
	reads := &parentReads{}
	servePulls(t, fake, reads, map[string]map[string]any{parentRepo + "#40": edited(parentPullJSON(40, "", "legion/"+branched, parentHead, "open"))})
	client := fake.newTestClient()
	for _, commit := range []string{parentHead, ownHead} {
		if _, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, client, nil, forkRepo, commit, time.Now()); err != nil {
			t.Fatalf("read through the fork's commit %s: %v", commit, err)
		}
	}
	if row, held := readParentRow(t, ctx, pool, forkRepo, 41); !held || creditedTo(row.issueKey) != cited || row.source != string(sourceGitHubIssueLink) {
		t.Fatalf("control: the fork's own (%s, 41) = %+v (held %v), want %s by the body's citation (%s)", forkRepo, row, held, cited, sourceGitHubIssueLink)
	}
	if row, held := readParentRow(t, ctx, pool, parentRepo, 40); !held || creditedTo(row.issueKey) != branched || row.source != string(sourceBranch) {
		t.Fatalf("the read-through stored (%s, 40) = %+v (held %v), want %s by its branch", parentRepo, row, held, branched)
	}

	if _, err := pool.Exec(ctx, `update pull_request_heads set checked_at = $3 where repo = $1 and number = $2`,
		parentRepo, 40, time.Now().Add(-2*time.Hour)); err != nil {
		t.Fatalf("age the read of (%s, 40): %v", parentRepo, err)
	}
	if err := NewReconcile(pool, client, nil, NewAttributor()).ReadParentPullRequests(ctx, time.Now()); err != nil {
		t.Fatalf("read the parent pull requests: %v", err)
	}
	if got := reads.of(parentRepo + "#40"); len(got) != 1 {
		t.Fatalf("the timer read %s#40 %d times, want once", parentRepo, len(got))
	}
	if row, _ := readParentRow(t, ctx, pool, parentRepo, 40); creditedTo(row.issueKey) != branched || row.source != string(sourceBranch) {
		t.Fatalf("after the timer's read (%s, 40) = %s by %q, want %s by its branch", parentRepo, creditedTo(row.issueKey), row.source, branched)
	}
}

func TestAnEventOfTheParentClearsItsReadVia(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	readAgo := time.Now().Add(-2 * time.Hour)
	headOf := func(number int) string { return fmt.Sprintf("%040x", number) }
	for _, number := range []int{70, 71} {
		storeParentRow(t, ctx, pool, number, headOf(number), issue, readAgo)
	}
	eventAt := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	event := func(number int) error {
		return UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: parentRepo, Number: number, HeadSHA: headOf(number), HeadRef: "legion/" + issue, BaseRef: "main", State: "open",
			AttributionSource: string(sourceNone), AttributionComplete: true, Title: "the work", URL: parentURL(number),
			EventAt: &eventAt, CheckedAt: &eventAt, FromEvent: true,
		})
	}

	if err := event(70); err != nil {
		t.Fatalf("write the parent's event of #70: %v", err)
	}
	if row, held := readParentRow(t, ctx, pool, parentRepo, 70); !held || row.readVia != nil {
		t.Fatalf("after the parent's event (%s, 70) = %+v (held %v), want it read via none", parentRepo, row, held)
	}

	fake := newFakeGitHub(t)
	reads := &parentReads{}
	answered := parentPullJSON(71, "the work", "legion/"+issue, headOf(71), "open")
	answered["updated_at"] = "2026-12-14T00:00:01Z"
	fake.handle("GET /repos/upstream/widgets/pulls/71", func(w http.ResponseWriter, r *http.Request) {
		reads.add(parentRepo+"#71", installationIDFromToken(r))
		if err := event(71); err != nil {
			t.Errorf("write the parent's event of #71 during the refresh's read: %v", err)
		}
		mustEncode(t, w, answered)
	})
	if err := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor()).ReadParentPullRequests(ctx, time.Now()); err != nil {
		t.Fatalf("read the parent pull requests: %v", err)
	}
	if got := reads.of(parentRepo + "#71"); len(got) != 1 || got[0] != 1 {
		t.Fatalf("control: the timer read %s#71 with installations %v, want once with the fork's, 1", parentRepo, got)
	}
	row, held := readParentRow(t, ctx, pool, parentRepo, 71)
	if !held || row.readVia != nil {
		t.Fatalf("after a refresh the parent's event overtook, (%s, 71) = %+v (held %v), want it read via none", parentRepo, row, held)
	}
	if row.checkedAt != nil {
		t.Fatalf("a refresh the parent's event overtook left (%s, 71) read at %v, want it unread for the next pass", parentRepo, row.checkedAt)
	}
}

func TestARenamedForkKeepsItsParentPullRequestsIssue(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	const head = "7272727272727272727272727272727272727272"
	storeParentRow(t, ctx, pool, 72, head, issue, time.Now().Add(-2*time.Hour))
	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	renamed := parentPullJSON(72, "the work", "legion/"+issue, head, "open")
	renamed["head"].(map[string]any)["repo"] = repositoryJSON("acme/omp", testRepositoryID(forkRepo))
	renamed["updated_at"] = "2026-12-14T00:00:00Z"
	reads := &parentReads{}
	servePulls(t, fake, reads, map[string]map[string]any{parentRepo + "#72": renamed})

	if err := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor()).ReadParentPullRequests(ctx, time.Now()); err != nil {
		t.Fatalf("read the parent pull requests: %v", err)
	}
	if got := reads.of(parentRepo + "#72"); len(got) != 1 {
		t.Fatalf("control: the timer read %s#72 %d times, want once", parentRepo, len(got))
	}
	row, held := readParentRow(t, ctx, pool, parentRepo, 72)
	if !held || creditedTo(row.issueKey) != issue || row.source != string(sourceBranch) || row.readViaText() != forkRepo {
		t.Fatalf("after the read of the renamed fork's head (%s, 72) = %s by %q, read via %q (held %v); want %s by its branch, read via %s",
			parentRepo, creditedTo(row.issueKey), row.source, row.readViaText(), held, issue, forkRepo)
	}
}

func TestAParentsPullRequestAndTheForksOwnOfOneNumberAreTwoHeadsInOneOrder(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	at := time.Date(2026, 12, 10, 5, 13, 17, 0, time.UTC)
	const low, high = "a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0", "b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0"
	for _, tc := range []struct {
		name                string
		number              int
		ownHead, parentHead string
	}{
		{"one head", 50, low, low},
		{"the parent's head sorts first", 51, high, low},
		{"the fork's head sorts first", 52, low, high},
	} {
		issue := seedHeadIssue(t, ctx, pool, tc.number)
		for _, row := range []struct{ repo, readVia, head string }{{forkRepo, "", tc.ownHead}, {parentRepo, forkRepo, tc.parentHead}} {
			merge := fmt.Sprintf("%038x%02d", tc.number, len(row.readVia))
			if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
				Repo: row.repo, Number: tc.number, HeadSHA: row.head, HeadRef: "legion/" + issue, BaseRef: "main", State: "merged",
				IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
				URL: fmt.Sprintf("https://github.com/%s/pull/%d", row.repo, tc.number), ReadVia: row.readVia,
				MergeCommitSHA: merge, MergedAt: &at, EventAt: &at, CheckedAt: &at,
			}); err != nil {
				t.Fatalf("%s: store (%s, %d): %v", tc.name, row.repo, tc.number, err)
			}
		}
		heads, err := NewAttributor().HeadsAttributedTo(ctx, pool, issue, HeadAnswers{}, nil, nil)
		if err != nil {
			t.Fatalf("%s: read the heads of %s: %v", tc.name, issue, err)
		}
		ranks := map[string]int{}
		for _, head := range heads {
			ranks[head.PullRepo] = head.MergeRank
		}
		if len(heads) != 2 || ranks[""] != 1 || ranks[parentRepo] != 2 {
			t.Errorf("%s: the heads of %s = %+v, want the fork's own #%d ranked 1 and the parent's ranked 2", tc.name, issue, heads, tc.number)
		}
	}
}

// parentHeadCase is one head repository a parent's pull request names, by GitHub's id of it.
type parentHeadCase struct {
	name     string
	headID   int64
	credited bool
}

// parentHeadCases are the heads a parent's pull request read through the fork can name: in the
// fork whose id the fork's project recorded, in another repository that took the fork's name and
// so has another id, and with no id at all. Only the first holds the fork's issue.
func parentHeadCases() []parentHeadCase {
	forkID := testRepositoryID(forkRepo)
	return []parentHeadCase{
		{name: "a head in the fork its project recorded", headID: forkID, credited: true},
		{name: "a head in another repository of the fork's name", headID: forkID + 1},
		{name: "a head GitHub names no repository id of"},
	}
}

// heldRepositoryIDOf is the repository id the head row of repo#number holds its pull request by
// (held_repository_id), 0 where it stores none.
func heldRepositoryIDOf(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(ctx, `select coalesce(held_repository_id, 0) from pull_request_heads where repo = $1 and number = $2`,
		repo, number).Scan(&id); err != nil {
		t.Fatalf("read the held repository id of (%s, %d): %v", repo, number, err)
	}
	return id
}

// TestAParentPullRequestIsHeldByItsHeadRepositorysID shows the read of a parent's pull request
// through its fork holding the fork's issue by GitHub's id of the pull request's head repository:
// the pull request's own repository id is the parent's, which the fork's project does not record.
// The read-through of the fork's commit and the reconcile's read of the row each credit the issue
// by its branch where the head repository's id is the one the fork's project recorded, and credit
// nobody where another repository took the fork's name or GitHub names no id of the head. The row
// stores the id it is held by (held_repository_id).
func TestAParentPullRequestIsHeldByItsHeadRepositorysID(t *testing.T) {
	t.Parallel()
	for _, tc := range parentHeadCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 3)
			const number = 73
			head := fmt.Sprintf("%040x", number)
			pull := parentPullJSON(number, "the work", "legion/"+issue, head, "open")
			headRepo := map[string]any{"full_name": forkRepo}
			if tc.headID != 0 {
				headRepo["id"] = tc.headID
			}
			pull["head"].(map[string]any)["repo"] = headRepo
			fake := newFakeGitHub(t)
			fake.answerInstallation(parentRepo, http.StatusNotFound)
			serveForkOf(t, fake, forkRepo, parentRepo)
			fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{pull})
			})
			var pullReads atomic.Int32
			fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d", parentRepo, number), func(w http.ResponseWriter, _ *http.Request) {
				pullReads.Add(1)
				mustEncode(t, w, pull)
			})
			fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d/commits", parentRepo, number), func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{map[string]any{"sha": head, "commit": map[string]any{"message": "the work"}}})
			})
			client := fake.newTestClient()
			check := func(read string) {
				t.Helper()
				row, stored := readParentRow(t, ctx, pool, parentRepo, number)
				if !stored || row.readViaText() != forkRepo || !row.complete {
					t.Fatalf("after %s (%s, %d) = %+v (stored %v), want it read via %s and complete", read, parentRepo, number, row, stored, forkRepo)
				}
				want, wantSource := "", string(sourceNone)
				if tc.credited {
					want, wantSource = issue, string(sourceBranch)
				}
				if creditedTo(row.issueKey) != want || row.source != wantSource {
					t.Fatalf("after %s (%s, %d) credits %q by %q, want %q by %q: its head repository's id is %d, the fork's project recorded %d",
						read, parentRepo, number, creditedTo(row.issueKey), row.source, want, wantSource, tc.headID, testRepositoryID(forkRepo))
				}
				if got := heldRepositoryIDOf(t, ctx, pool, parentRepo, number); got != tc.headID {
					t.Fatalf("after %s (%s, %d) stores held_repository_id %d, want its head repository's id %d", read, parentRepo, number, got, tc.headID)
				}
			}

			if written, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, client, nil, forkRepo, head, time.Now()); err != nil || written != 1 {
				t.Fatalf("the read-through wrote %d rows, %v; want 1 and no error", written, err)
			}
			check("the read-through of the fork's commit")

			if _, err := pool.Exec(ctx, `update pull_request_heads set checked_at = $3 where repo = $1 and number = $2`,
				parentRepo, number, time.Now().Add(-2*time.Hour)); err != nil {
				t.Fatalf("age the read of (%s, %d): %v", parentRepo, number, err)
			}
			if err := NewReconcile(pool, client, nil, NewAttributor()).ReadParentPullRequests(ctx, time.Now()); err != nil {
				t.Fatalf("read the parent pull requests: %v", err)
			}
			if reads := pullReads.Load(); reads != 1 {
				t.Fatalf("control: the reconcile read %s#%d %d times, want once", parentRepo, number, reads)
			}
			check("the reconcile's read")
		})
	}
}

// TestTheStoredPassHoldsAParentPullRequestByItsHeadRepositorysID shows the pass over stored rows
// (AttributePullRequests) holding a parent's pull request by the head repository id its head row
// stores (held_repository_id), not by the pull request's own repository id (pull_repository_id,
// the parent's). The row is the one a read-through keys under the fork where the App is installed
// on the parent (readThroughRowKey): its head is in the fork, its pull request is the parent's.
// Where the stored id is the one the fork's project recorded, the pass keeps the head's issue and
// gives it to the stored row; where it is another repository's, or the head named none, the pass
// holds nothing and moves the head's issue off.
func TestTheStoredPassHoldsAParentPullRequestByItsHeadRepositorysID(t *testing.T) {
	t.Parallel()
	for _, tc := range parentHeadCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 3)
			const number = 74
			merged := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
			if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
				Repo: forkRepo, Number: number, HeadSHA: fmt.Sprintf("%040x", number), HeadRef: "legion/" + issue, BaseRef: "main",
				State: "merged", IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
				URL: parentURL(number), MergeCommitSHA: fmt.Sprintf("%040x", 0xa000+number), MergedAt: &merged,
				EventAt: &merged, CheckedAt: &merged,
				PullRepositoryID: testRepositoryID(parentRepo), PullRequestID: testPullRequestID(parentRepo, number),
				HeldRepositoryID: tc.headID,
			}); err != nil {
				t.Fatalf("store (%s, %d): %v", forkRepo, number, err)
			}
			if got := heldRepositoryIDOf(t, ctx, pool, forkRepo, number); got != tc.headID {
				t.Fatalf("premise: (%s, %d) stores held_repository_id %d, want %d", forkRepo, number, got, tc.headID)
			}
			headRepo := forkRepo
			if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
				Repo: forkRepo, Number: number, Title: "the work", URL: parentURL(number), Author: "octocat",
				CreatedAt: &merged, MergedAt: &merged,
				Attribution: &AttributionInputs{BranchKeys: []string{issue}, HeadRepo: &headRepo},
			}); err != nil {
				t.Fatalf("store the delivery row of (%s, %d): %v", forkRepo, number, err)
			}

			if _, err := NewAttributor().AttributePullRequests(ctx, pool, nil, AttributionResolveBatch); err != nil {
				t.Fatalf("attribute the stored rows: %v", err)
			}
			want := ""
			if tc.credited {
				want = issue
			}
			if row, _ := readParentRow(t, ctx, pool, forkRepo, number); creditedTo(row.issueKey) != want {
				t.Fatalf("after the stored pass the head of (%s, %d) credits %q, want %q: its held repository id is %d, the fork's project recorded %d",
					forkRepo, number, creditedTo(row.issueKey), want, tc.headID, testRepositoryID(forkRepo))
			}
			var stored *string
			if err := pool.QueryRow(ctx, `select issue_key from delivery_pull_requests where repo = $1 and number = $2`,
				forkRepo, number).Scan(&stored); err != nil {
				t.Fatalf("read the delivery row of (%s, %d): %v", forkRepo, number, err)
			}
			if creditedTo(stored) != want {
				t.Fatalf("after the stored pass the delivery row of (%s, %d) credits %q, want %q", forkRepo, number, creditedTo(stored), want)
			}
		})
	}
}

// TestAParentPullRequestReadThroughTheForkIsJudgedByTheParentsCheck shows the privacy gate of the
// project hold reading the repository whose merge window check shows a parent's pull request read
// through its fork: the parent, whose row it is, not the fork, which the read names the pull
// request under and holds it by the id of (attributionColumns.CheckRepo). PRIV records the fork's
// id and names the fork, and the head branch names PRIV-1, an issue of another repository of PRIV.
// Where PRIV is private and the parent's check public, PRIV's hold refuses the key: the read
// credits nobody, the window owes the row no read for a hidden credit (hiddenCreditReadsOwed), and
// a second read of the unchanged head credits nobody and is owed no read either. A gate that read
// the fork credited PRIV-1, and each window read owed the row a read whose answer credited it
// again. Where PRIV is public, its hold credits PRIV-1: the control that the reads show a credit.
func TestAParentPullRequestReadThroughTheForkIsJudgedByTheParentsCheck(t *testing.T) {
	t.Parallel()
	public := false
	for _, tc := range []struct {
		name       string
		visibility string
		want       string
	}{
		{name: "a private project's key, the parent's check public", visibility: "private"},
		{name: "control: a public project's key, the parent's check public", visibility: "public", want: "PRIV-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			// PRIV names the fork through PRIV-2 and records its id; PRIV-1 resolves to acme/tools.
			seedProjectRepository(t, ctx, pool, "PRIV", "Private", "acme/tools")
			seedProjectRepositoryID(t, ctx, pool, "PRIV", forkRepo, testRepositoryID(forkRepo))
			for _, issue := range []struct {
				key    string
				number int
				repo   *string
			}{{"PRIV-1", 1, nil}, {"PRIV-2", 2, new(forkRepo)}} {
				if _, err := pool.Exec(ctx, `
					insert into issues (key, project_key, number, title, status, created_by, rank, repo)
					values ($1, 'PRIV', $2, $1, 'todo', '{"kind":"system","id":"test"}'::jsonb, $1, $3)`,
					issue.key, issue.number, issue.repo); err != nil {
					t.Fatalf("seed issue %s: %v", issue.key, err)
				}
			}
			if _, err := pool.Exec(ctx, `update projects set visibility = $1 where key = 'PRIV'`, tc.visibility); err != nil {
				t.Fatalf("make PRIV %s: %v", tc.visibility, err)
			}
			seedWindowRepositoryRow(t, ctx, pool, parentRepo, &public)
			const number = 75
			head := fmt.Sprintf("%040x", number)
			pull := parentPullJSON(number, "the work", "legion/PRIV-1", head, "open")
			fake := newFakeGitHub(t)
			fake.answerInstallation(parentRepo, http.StatusNotFound)
			serveForkOf(t, fake, forkRepo, parentRepo)
			fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{pull})
			})
			var pullReads atomic.Int32
			fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d", parentRepo, number), func(w http.ResponseWriter, _ *http.Request) {
				pullReads.Add(1)
				mustEncode(t, w, pull)
			})
			fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d/commits", parentRepo, number), func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{map[string]any{"sha": head, "commit": map[string]any{"message": "the work"}}})
			})
			client := fake.newTestClient()
			windowRead := func() bool {
				t.Helper()
				if _, err := pool.Exec(ctx, hiddenCreditReadsOwed, parentRepo, false, MergeWindowRefreshChannel, "dispatch_test_window"); err != nil {
					t.Fatalf("owe the reads a merge window read of %s owes: %v", parentRepo, err)
				}
				return linkReadOwed(t, ctx, pool, parentRepo, number)
			}
			check := func(read string) {
				t.Helper()
				row, stored := readParentRow(t, ctx, pool, parentRepo, number)
				if !stored || row.readViaText() != forkRepo || !row.complete {
					t.Fatalf("after %s (%s, %d) = %+v (stored %v), want it read via %s and complete", read, parentRepo, number, row, stored, forkRepo)
				}
				if creditedTo(row.issueKey) != tc.want {
					t.Fatalf("after %s (%s, %d) credits %q by %q, want %q: PRIV is %s and the check of %s, whose row it is, public",
						read, parentRepo, number, creditedTo(row.issueKey), row.source, tc.want, tc.visibility, parentRepo)
				}
				if got := heldRepositoryIDOf(t, ctx, pool, parentRepo, number); got != testRepositoryID(forkRepo) {
					t.Fatalf("after %s (%s, %d) stores held_repository_id %d, want the fork's id %d", read, parentRepo, number, got, testRepositoryID(forkRepo))
				}
				if windowRead() {
					t.Fatalf("after %s a merge window read of %s owes (%s, %d) a read, want none: its credit is the one the parent's check reads", read, parentRepo, parentRepo, number)
				}
			}

			if written, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, client, nil, forkRepo, head, time.Now()); err != nil || written != 1 {
				t.Fatalf("the read-through wrote %d rows, %v; want 1 and no error", written, err)
			}
			check("the read-through of the fork's commit")
			if _, err := pool.Exec(ctx, `update pull_request_heads set checked_at = $3 where repo = $1 and number = $2`,
				parentRepo, number, time.Now().Add(-2*time.Hour)); err != nil {
				t.Fatalf("age the read of (%s, %d): %v", parentRepo, number, err)
			}
			if err := NewReconcile(pool, client, nil, NewAttributor()).ReadParentPullRequests(ctx, time.Now()); err != nil {
				t.Fatalf("read the parent pull requests: %v", err)
			}
			if reads := pullReads.Load(); reads != 1 {
				t.Fatalf("control: the reconcile read %s#%d %d times, want once", parentRepo, number, reads)
			}
			check("the reconcile's read of the unchanged head")

			if tc.visibility != "private" {
				return
			}
			// Control: the window owes the row a read for the credit a gate that read the fork gave.
			if _, err := pool.Exec(ctx, `update pull_request_heads set issue_key = 'PRIV-1', attribution_source = 'branch' where repo = $1 and number = $2`, parentRepo, number); err != nil {
				t.Fatalf("credit (%s, %d) to PRIV-1: %v", parentRepo, number, err)
			}
			if !windowRead() {
				t.Fatalf("control: a merge window read of %s owes (%s, %d), credited to PRIV-1, no read", parentRepo, parentRepo, number)
			}
		})
	}
}

// storeParentPullUnderTheFork stores the parent's open pull request number, whose branch names
// issue, as a read-through of the fork's commit stores it where the App is installed on the parent
// (readThroughRowKey): under the fork's key, with the parent's url and no read_via, the row the
// parent pull requests' move checks (pull_request_heads_moves_to). GitHub has no pull request of
// that number in the fork.
func storeParentPullUnderTheFork(t *testing.T, ctx context.Context, pool *store.Pool, number int, issue string) {
	t.Helper()
	head := fmt.Sprintf("%040x", number)
	fake := newFakeGitHub(t)
	serveForkOf(t, fake, forkRepo, parentRepo)
	pull := parentPullJSON(number, "the work", "legion/"+issue, head, "open")
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{pull})
	})
	if written, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, fake.newTestClient(), nil, forkRepo, head, time.Now()); err != nil || written != 1 {
		t.Fatalf("the read-through wrote %d rows, %v; want 1 and no error", written, err)
	}
	row, stored := readParentRow(t, ctx, pool, forkRepo, number)
	if !stored || row.readViaText() != "" || row.url != parentURL(number) || row.state != "open" {
		t.Fatalf("setup: (%s, %d) = %+v (stored %v), want the parent's open pull request keyed under the fork with no read_via", forkRepo, number, row, stored)
	}
	var movesTo *string
	if err := pool.QueryRow(ctx, `select pull_request_heads_moves_to(repo, number, url, read_via) from pull_request_heads where repo = $1 and number = $2`,
		forkRepo, number).Scan(&movesTo); err != nil || movesTo == nil || *movesTo != parentRepo {
		t.Fatalf("setup: the move checks (%s, %d) for %v (%v), want %s", forkRepo, number, movesTo, err, parentRepo)
	}
}

// storeForksOwnPull stores the fork's own open pull request number, credited to issue.
func storeForksOwnPull(t *testing.T, ctx context.Context, pool *store.Pool, number int, issue string) {
	t.Helper()
	at := time.Now()
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: forkRepo, Number: number, HeadSHA: fmt.Sprintf("%040x", 0xf000+number), HeadRef: "legion/" + issue, BaseRef: "main",
		State: "open", IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", forkRepo, number), EventAt: &at, CheckedAt: &at,
		PullRepositoryID: testRepositoryID(forkRepo), PullRequestID: testPullRequestID(forkRepo, number),
	}); err != nil {
		t.Fatalf("store (%s, %d): %v", forkRepo, number, err)
	}
}

func linkReadDueIn(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) (bool, time.Duration) {
	t.Helper()
	var owed bool
	var seconds float64
	if err := pool.QueryRow(ctx, `select count(*) > 0, coalesce(max(extract(epoch from due_at - clock_timestamp())), 0)::float8
		from pull_request_link_reads where repo = lower($1) and number = $2`, repo, number).Scan(&owed, &seconds); err != nil {
		t.Fatalf("read when %s#%d's link read is due: %v", repo, number, err)
	}
	return owed, time.Duration(seconds * float64(time.Second))
}

func wantLinkReadDueInAMinute(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) {
	t.Helper()
	owed, in := linkReadDueIn(t, ctx, pool, repo, number)
	switch {
	case !owed:
		t.Fatalf("after GitHub answered 404 for %s#%d, it owes no link read, want its read still owed", repo, number)
	case in <= 0 || in > 2*time.Minute:
		t.Fatalf("after GitHub answered 404 for %s#%d, its read is due in %s, want in about a minute", repo, number, in)
	}
}

func loggedFor(logs *logtest.Buffer, level slog.Level, message string, number int) int {
	n := 0
	for line := range strings.Lines(logs.Lines(message)) {
		if !strings.Contains(line, fmt.Sprintf(`"level":%q`, level.String())) {
			continue
		}
		if strings.Contains(line, fmt.Sprintf(`"number":%d,`, number)) || strings.Contains(line, fmt.Sprintf(`"number":%d}`, number)) {
			n++
		}
	}
	return n
}

// TestTheWindowLogsTheExpected404OfAParentsPullRequestAtInfo shows the merge window's read that a
// link to the fork's pull request owes (readLinkedHeads) where the row under that key is the
// parent's pull request #76, keyed under the fork, acme/widgets, by a read-through where the App is
// installed on the parent. The window asks GitHub for the fork's own #76, which the fork does not
// have and of which the window holds no facts: GitHub answers 404. That answer is what the window
// expects of such a row, so it logs one info line, not the warning it logs for a pull request with
// nothing to attribute. The read stays owed, so the window holds the pull request unread, and comes due again
// in a minute, as before. The controls log the warning, as before: the fork's own row of #77, which
// GitHub also answers 404 for, and the parent's pull request #78 under the fork's key where the window
// holds facts of #78, whose 404 can hide lost access to the fork's own #78.
func TestTheWindowLogsTheExpected404OfAParentsPullRequestAtInfo(t *testing.T) {
	t.Parallel()
	const (
		info    = "GitHub answered not found for a pull request whose row holds the parent's pull request"
		warning = "GitHub answered a pull request an issue link changed with nothing to attribute"
	)
	for _, tc := range []struct {
		name     string
		number   int
		seed     func(t *testing.T, ctx context.Context, pool *store.Pool, number int, issue string)
		expected bool
		listed   bool
	}{
		{name: "the parent's pull request under the fork's key", number: 76, seed: storeParentPullUnderTheFork, expected: true},
		{name: "control: the fork's own pull request", number: 77, seed: storeForksOwnPull},
		{name: "control: the parent's pull request under the fork's key, where the window lists the number", number: 78, seed: storeParentPullUnderTheFork, listed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			var logs logtest.Buffer
			r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
			ctx, pool := t.Context(), r.pool
			issue := seedHeadIssue(t, ctx, pool, 3)
			tc.seed(t, ctx, pool, tc.number, issue)
			if tc.listed {
				recordWindowPayload(t, ctx, pool, map[string]any{"kind": "pr", "action": "opened", "number": strconv.Itoa(tc.number),
					"head_sha": fmt.Sprintf("head-%d", tc.number), "base_ref": "main", "draft": "false"})
			}
			url := fmt.Sprintf("https://github.com/%s/pull/%d", forkRepo, tc.number)
			markLinks(t, ctx, pool, windowAttributor(), url)
			if !linkReadOwed(t, ctx, pool, forkRepo, tc.number) {
				t.Fatalf("setup: a link to %s owes the window no read", url)
			}
			if err := r.Refresh(ctx); err != nil {
				t.Fatalf("the refresh after the link: %v", err)
			}
			if reads := windowRESTReads(fake)[fmt.Sprintf("%s#%d", forkRepo, tc.number)]; reads != 1 {
				t.Fatalf("the refresh read %s#%d %d times, want once", forkRepo, tc.number, reads)
			}
			wantLinkReadDueInAMinute(t, ctx, pool, forkRepo, tc.number)
			wantInfo, wantWarning := 0, 1
			if tc.expected {
				wantInfo, wantWarning = 1, 0
			}
			if got, gotWarning := loggedFor(&logs, slog.LevelInfo, info, tc.number), loggedFor(&logs, slog.LevelWarn, warning, tc.number); got != wantInfo || gotWarning != wantWarning {
				t.Fatalf("after GitHub answered 404 for %s#%d, the window logged %d info lines and %d warnings for it, want %d and %d; logs:\n%s",
					forkRepo, tc.number, got, gotWarning, wantInfo, wantWarning, logs.String())
			}
		})
	}
}

// TestAReadOfTheForksWindowOwesNoReadOfItsParentsPullRequestKeyedUnderIt shows a read of the
// fork's merge window repository owing no read of the parent's pull request #76 that a
// read-through keyed under the fork, where the App is installed on the parent
// (hiddenCreditReadsOwed). The window's read of that row asks GitHub for the fork's own #76, which
// is none: GitHub answers 404, and a read owed it would be retried without end. The fork's own #77
// is owed its read: by a read that turns the fork's check, and by one with no turn where its
// credit is one the public check hides, PRIV-1, an issue of the private project PRIV that
// resolves to another repository.
func TestAReadOfTheForksWindowOwesNoReadOfItsParentsPullRequestKeyedUnderIt(t *testing.T) {
	t.Parallel()
	public := false
	for _, tc := range []struct {
		name   string
		turned bool
	}{
		{name: "a read that turns the fork's check", turned: true},
		{name: "a read with no turn, both credits hidden"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 3)
			seedWindowRepositoryRow(t, ctx, pool, forkRepo, &public)
			const parents, own = 76, 77
			storeParentPullUnderTheFork(t, ctx, pool, parents, issue)
			storeForksOwnPull(t, ctx, pool, own, issue)
			if !tc.turned {
				seedProjectRepository(t, ctx, pool, "PRIV", "Private", "acme/tools")
				if _, err := pool.Exec(ctx, `
					insert into issues (key, project_key, number, title, status, created_by, rank)
					values ('PRIV-1', 'PRIV', 1, 'PRIV-1', 'todo', '{"kind":"system","id":"test"}'::jsonb, 'PRIV-1')`); err != nil {
					t.Fatalf("seed PRIV-1: %v", err)
				}
				if _, err := pool.Exec(ctx, `update projects set visibility = 'private' where key = 'PRIV'`); err != nil {
					t.Fatalf("make PRIV private: %v", err)
				}
				if _, err := pool.Exec(ctx, `update pull_request_heads set issue_key = 'PRIV-1' where repo = $1 and number in ($2, $3)`, forkRepo, parents, own); err != nil {
					t.Fatalf("credit (%s, %d) and (%s, %d) to PRIV-1: %v", forkRepo, parents, forkRepo, own, err)
				}
			}
			if _, err := pool.Exec(ctx, hiddenCreditReadsOwed, forkRepo, tc.turned, MergeWindowRefreshChannel, "dispatch_test_window"); err != nil {
				t.Fatalf("owe the reads a merge window read of %s owes: %v", forkRepo, err)
			}
			if linkReadOwed(t, ctx, pool, forkRepo, parents) {
				t.Errorf("the read of %s owes (%s, %d) a read, want none: the row is the parent's pull request, and the window's read of it asks GitHub for the fork's", forkRepo, forkRepo, parents)
			}
			if !linkReadOwed(t, ctx, pool, forkRepo, own) {
				t.Errorf("control: the read of %s owes its own (%s, %d) no read", forkRepo, forkRepo, own)
			}
		})
	}
}

func forkRowBesideItsParents(t *testing.T, ctx context.Context, pool *store.Pool, number int, at time.Time) (surviving, dropped string) {
	t.Helper()
	for _, repo := range []string{parentRepo, forkRepo} {
		if _, err := pool.Exec(ctx, `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, url)
			values ($1, $2, $3, 'legion/work', 'main', 'open', $4, $5)
		`, repo, number, formerH1, at, parentURL(number)); err != nil {
			t.Fatalf("store %s#%d: %v", repo, number, err)
		}
	}
	return parentRepo, forkRepo
}

func moveOntoTheParentsRow(t *testing.T, ctx context.Context, pool *store.Pool, number int) {
	t.Helper()
	reconcile := NewReconcile(pool, nil, events.NewBroker(), NewAttributor())
	if moved, err := reconcile.moveParentRow(ctx, parentRowCandidate{repo: forkRepo, number: number, urlRepo: parentRepo}); err != nil || !moved {
		t.Fatalf("move %s#%d onto %s#%d = %v, %v; want a move", forkRepo, number, parentRepo, number, moved, err)
	}
}

func TestARekeyKeepsTheLaterCutoffOfTheTwoRows(t *testing.T) {
	t.Parallel()
	t0, t1, t2, t3 := formerHeadsAt(0), formerHeadsAt(10), formerHeadsAt(20), formerHeadsAt(30)
	for _, row := range []struct {
		name                           string
		droppedOpened, survivingOpened *time.Time
		droppedFormer                  []string
	}{
		{"the reopen on the dropped row", &t2, nil, nil},
		{"the reopen on the surviving row", nil, &t2, []string{formerH0}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			const number = 540
			surviving, dropped := forkRowBesideItsParents(t, ctx, pool, number, t0)
			for repo, opened := range map[string]*time.Time{dropped: row.droppedOpened, surviving: row.survivingOpened} {
				if _, err := pool.Exec(ctx, `update pull_request_heads set opened_at = $3 where repo = $1 and number = $2`, repo, number, opened); err != nil {
					t.Fatalf("reopen %s#%d: %v", repo, number, err)
				}
			}
			for _, former := range row.droppedFormer {
				if _, err := pool.Exec(ctx, `select pull_request_commit_left($1, $2, $3, $4, now())`,
					dropped, number, former, t1); err != nil {
					t.Fatalf("store the former head %.7s of %s#%d: %v", former, dropped, number, err)
				}
			}
			moveOntoTheParentsRow(t, ctx, pool, number)
			lifetime := lifetimeOf(t, ctx, pool, surviving, number)
			if lifetime.repo != surviving || !sameMoment(lifetime.openedAt, &t2) {
				t.Fatalf("#%d after the rekey = %+v, want one row under %s reopened at %s", number, lifetime, surviving, t2.Format(time.TimeOnly))
			}
			if got := formerHeadsOf(t, ctx, pool, surviving, number); len(got) != 0 {
				t.Fatalf("#%d keeps the former heads %v after the rekey, want none: each is from before the reopen", number, got)
			}
			delayed := foldHead(surviving, number, formerH1)
			delayed.EventAt, delayed.FromEvent, delayed.Before = &t1, true, formerH0
			if err := UpsertPullRequestHead(ctx, pool, nil, delayed); err != nil {
				t.Fatalf("deliver the delayed push of #%d: %v", number, err)
			}
			if got := formerHeadsOf(t, ctx, pool, surviving, number); len(got) != 0 {
				t.Fatalf("#%d keeps the former heads %v after a push from before the reopen, want none", number, got)
			}
			after := foldHead(surviving, number, formerH2)
			after.EventAt, after.FromEvent, after.Before = &t3, true, formerH1
			if err := UpsertPullRequestHead(ctx, pool, nil, after); err != nil {
				t.Fatalf("deliver the push of #%d after the reopen: %v", number, err)
			}
			if got, want := formerHeadsOf(t, ctx, pool, surviving, number), []string{formerAt(formerH1, t3)}; !slices.Equal(got, want) {
				t.Fatalf("#%d keeps the former heads %v after a push after the reopen, want %v", number, got, want)
			}
		})
	}
}

func TestARekeyPrunesAnUndatedFormerHeadOnlyUnderACutoff(t *testing.T) {
	t.Parallel()
	t0, bound := formerHeadsAt(0), formerHeadsAt(10)
	for _, row := range []struct {
		name                           string
		droppedClosed, survivingClosed *time.Time
		want                           []string
	}{
		{"neither row holds a bound", nil, nil, []string{formerH0 + "@-"}},
		{"the dropped row was closed", &bound, nil, nil},
		{"the surviving row was closed", nil, &bound, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			const number = 541
			surviving, dropped := forkRowBesideItsParents(t, ctx, pool, number, t0)
			if _, err := pool.Exec(ctx, `select pull_request_commit_left($1, $2, $3, null, now())`,
				dropped, number, formerH0); err != nil {
				t.Fatalf("store the former head %.7s of %s#%d with no time: %v", formerH0, dropped, number, err)
			}
			for repo, closed := range map[string]*time.Time{dropped: row.droppedClosed, surviving: row.survivingClosed} {
				if _, err := pool.Exec(ctx, `update pull_request_heads set closed_at = $3 where repo = $1 and number = $2`, repo, number, closed); err != nil {
					t.Fatalf("bound %s#%d: %v", repo, number, err)
				}
			}
			moveOntoTheParentsRow(t, ctx, pool, number)
			if repos := headRepos(t, ctx, pool, number); !slices.Equal(repos, []string{surviving}) {
				t.Fatalf("#%d is stored under %v after the rekey, want %s alone", number, repos, surviving)
			}
			if got := formerHeadsOf(t, ctx, pool, surviving, number); !slices.Equal(got, row.want) {
				t.Fatalf("#%d keeps the former heads %v after the rekey, want %v", number, got, row.want)
			}
			if got := formerHeadsKeyedUnder(t, ctx, pool, number); len(row.want) > 0 && !slices.Equal(got, []string{surviving + "@" + formerH0}) {
				t.Fatalf("the former heads of #%d after the rekey are %v, want %.7s under %s, the exact key of the row that stays", number, got, formerH0, surviving)
			}
		})
	}
}

func TestARekeyKeepsFormerHeadsOfTheMergedLifetime(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const number = 542
	t0, reopened, pushed, merged := formerHeadsAt(0), formerHeadsAt(10), formerHeadsAt(20), formerHeadsAt(30)
	surviving, dropped := forkRowBesideItsParents(t, ctx, pool, number, t0)

	write := func(head PullRequestHead) {
		t.Helper()
		if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
			t.Fatalf("write %s#%d: %v", head.Repo, number, err)
		}
	}

	reopen := foldHead(surviving, number, formerH1)
	reopen.EventAt, reopen.FromEvent, reopen.Reopened = &reopened, true, true
	write(reopen)
	push := foldHead(surviving, number, formerH2)
	push.EventAt, push.FromEvent, push.Before = &pushed, true, formerH1
	write(push)

	if _, err := pool.Exec(ctx, `
		select pull_request_commit_left($1, $2, head, event_at, now())
		from (values ($3::text, $4::timestamptz), ($5, $6)) former(head, event_at)
	`, dropped, number, formerH0, pushed, formerH3, t0); err != nil {
		t.Fatalf("store former heads under %s#%d: %v", dropped, number, err)
	}

	merge := foldHead(surviving, number, formerH2)
	merge.State, merge.EventAt, merge.FromEvent = "merged", &merged, true
	write(merge)
	if got, want := formerHeadsKeyedUnder(t, ctx, pool, number), []string{
		dropped + "@" + formerH0, dropped + "@" + formerH3, surviving + "@" + formerH1,
	}; !slices.Equal(got, want) {
		t.Fatalf("former heads after the merge, before the rekey = %v, want %v", got, want)
	}

	moveOntoTheParentsRow(t, ctx, pool, number)
	if row := lifetimeOf(t, ctx, pool, surviving, number); row.repo != surviving || row.state != "merged" || row.head != formerH2 {
		t.Fatalf("#%d after the rekey = %+v, want one merged row at %.7s under %s", number, row, formerH2, surviving)
	}
	if got, want := formerHeadsOf(t, ctx, pool, surviving, number), []string{
		formerAt(formerH0, pushed), formerAt(formerH1, pushed),
	}; !slices.Equal(got, want) {
		t.Fatalf("former heads after the rekey = %v, want %v", got, want)
	}
}

func TestARekeyCopiesFormerHeadsFromTheDroppedMergedRow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const number = 543
	t0, pushed, merged := formerHeadsAt(0), formerHeadsAt(10), formerHeadsAt(20)
	surviving, dropped := forkRowBesideItsParents(t, ctx, pool, number, t0)

	if _, err := pool.Exec(ctx, `select pull_request_commit_left($1, $2, $3, $4, now())`,
		dropped, number, formerH0, pushed); err != nil {
		t.Fatalf("store former head under %s#%d: %v", dropped, number, err)
	}
	if _, err := pool.Exec(ctx, `update pull_request_heads set state = 'merged', event_at = $3 where repo = $1 and number = $2`,
		dropped, number, merged); err != nil {
		t.Fatalf("merge %s#%d: %v", dropped, number, err)
	}

	moveOntoTheParentsRow(t, ctx, pool, number)
	if repos := headRepos(t, ctx, pool, number); !slices.Equal(repos, []string{surviving}) {
		t.Fatalf("#%d is stored under %v after the rekey, want %s alone", number, repos, surviving)
	}
	if got, want := formerHeadsKeyedUnder(t, ctx, pool, number), []string{surviving + "@" + formerH0}; !slices.Equal(got, want) {
		t.Fatalf("former heads after the rekey = %v, want %v", got, want)
	}
}

func formerHeadsKeyedUnder(t *testing.T, ctx context.Context, pool *store.Pool, number int) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select distinct h.repo || '@' || i.head_sha from pull_request_item_heads i
		join pull_request_heads h on lower(h.repo) = i.repo and h.number = i.number
		where i.number = $1 and i.left_at is not null order by 1`, number)
	if err != nil {
		t.Fatalf("read the former heads of #%d: %v", number, err)
	}
	heads, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the former heads of #%d: %v", number, err)
	}
	return heads
}

func resultReadMarkKeys(t *testing.T, ctx context.Context, pool *store.Pool, number int) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `select repo from pull_request_commit_read_heads where number = $1 order by repo`, number)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

func TestAResultReadMarkFollowsAParentPullsStoredKey(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	const (
		number = 22415
		sha    = "38a8ce3c5f0000000000000000000000000000a1"
	)
	payload := parentPullJSON(number, issue+": Fix the popup", "legion/"+issue, sha, "open")
	before := newFakeGitHub(t)
	serveForkOf(t, before, forkRepo, parentRepo)
	before.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{payload})
	})
	attributor := NewAttributor()
	written, _, err := attributor.ReadThroughCommitPulls(ctx, pool, before.newTestClient(), nil, forkRepo, sha, time.Now())
	if err != nil || written != 1 {
		t.Fatalf("result read-through stored %d heads, want one: %v", written, err)
	}
	forkHead, held := readParentRow(t, ctx, pool, forkRepo, number)
	beforeKeys := resultReadMarkKeys(t, ctx, pool, number)
	if !held || forkHead.url != parentURL(number) || !slices.Equal(beforeKeys, []string{forkRepo}) {
		t.Fatalf("before move: fork head=%+v held=%t marks=%v", forkHead, held, beforeKeys)
	}
	if _, present := readParentRow(t, ctx, pool, parentRepo, number); present {
		t.Fatal("a parent row already exists before the move")
	}
	t.Logf("before installation removal: stored=%s pull=%s mark_keys=%v", forkHead.repo, forkHead.url, beforeKeys)

	after := newFakeGitHub(t)
	after.answerInstallation(parentRepo, http.StatusNotFound)
	serveForkOf(t, after, forkRepo, parentRepo)
	servePulls(t, after, &parentReads{}, map[string]map[string]any{
		fmt.Sprintf("%s#%d", parentRepo, number): payload,
	})
	reconcile := NewReconcile(pool, after.newTestClient(), events.NewBroker(), attributor)
	moves, err := reconcile.moveParentPullRequests(ctx)
	if err != nil || moves != 1 {
		t.Fatalf("reconcile moved %d rows, want one: %v", moves, err)
	}
	parentHead, present := readParentRow(t, ctx, pool, parentRepo, number)
	if _, stillFork := readParentRow(t, ctx, pool, forkRepo, number); stillFork || !present || parentHead.headSHA != sha || parentHead.readViaText() != forkRepo {
		t.Fatalf("after move: fork exists=%t parent present=%t parent=%+v", stillFork, present, parentHead)
	}
	afterKeys := resultReadMarkKeys(t, ctx, pool, number)
	t.Logf("after reconcile without signed intake: movers=%d stored=%s read_via=%s mark_keys=%v", moves, parentHead.repo, parentHead.readViaText(), afterKeys)
	if !slices.Equal(afterKeys, []string{parentRepo}) {
		t.Errorf("moving the pull head to %s left result-read marks at %v, want %s", parentRepo, afterKeys, parentRepo)
	}
}

func TestADroppedForkRowTakesItsResultReadMark(t *testing.T) {
	t.Parallel()
	for i, tc := range []struct {
		name          string
		keptMarked    bool
		wantMarkedFor []string
	}{
		{name: "the kept row has no mark", wantMarkedFor: nil},
		{name: "the kept row has its own mark", keptMarked: true, wantMarkedFor: []string{parentRepo}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			number := 545 + i
			surviving, dropped := forkRowBesideItsParents(t, ctx, pool, number, formerHeadsAt(0))
			marked := []string{dropped}
			if tc.keptMarked {
				marked = append(marked, surviving)
			}
			for _, repo := range marked {
				if _, err := pool.Exec(ctx, `insert into pull_request_commit_read_heads (repo, number) values (lower($1), $2)`, repo, number); err != nil {
					t.Fatalf("mark %s#%d as read from a result's commit: %v", repo, number, err)
				}
			}

			moveOntoTheParentsRow(t, ctx, pool, number)
			if repos := headRepos(t, ctx, pool, number); !slices.Equal(repos, []string{surviving}) {
				t.Fatalf("#%d is stored under %v after the rekey, want %s alone", number, repos, surviving)
			}
			if got := resultReadMarkKeys(t, ctx, pool, number); !slices.Equal(got, tc.wantMarkedFor) {
				t.Errorf("result-read marks after dropping %s#%d for %s#%d = %v, want %v", dropped, number, surviving, number, got, tc.wantMarkedFor)
			}
		})
	}
}
