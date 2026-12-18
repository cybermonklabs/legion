package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The rows of these tests: acme/widgets, the repository seedHeadIssue's issues resolve to, is the
// fork, whose installation is the fake's one; upstream/widgets is its parent, on which the App is
// installed nowhere, so its installation lookup answers 404 (answerInstallation). GitHub lists the
// parent's pull request whose head is a fork's commit among that commit's pull requests
// (GET /repos/<fork>/commits/{sha}/pulls), with the parent as its base repository and the fork as
// its head's.
const (
	parentRepo = "upstream/widgets"
	forkRepo   = "acme/widgets"
)

// parentPullJSON is pull request number of the parent whose head branch headRef lives in the fork
// at headSHA, in state (open, or closed with mergedAt for a merge), as GitHub answers it in the list
// form of a commit's pull requests and in the single read alike: its base names the parent and its
// head the fork.
func parentPullJSON(number int, title, headRef, headSHA, state string) map[string]any {
	return map[string]any{
		"number": number, "title": title, "body": "",
		"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", parentRepo, number),
		"state":    state, "merged": false, "updated_at": "2026-12-10T05:13:17Z",
		"head": map[string]any{"ref": headRef, "sha": headSHA, "repo": map[string]any{"full_name": forkRepo}},
		"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": parentRepo}},
	}
}

// parentRow is one pull_request_heads row as these tests read it, with the columns the parent's
// rows carry beside the ones readHead reads.
type parentRow struct {
	repo, headSHA, state, url, mergeCommit string
	readVia, issueKey                      *string
	source                                 string
	complete                               bool
	checkedAt, mergedAt                    *time.Time
}

// readParentRow is the row stored exactly under (repo, number), and false where none is.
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

// readViaText is the row's read_via, "" for none.
func (r parentRow) readViaText() string {
	if r.readVia == nil {
		return ""
	}
	return *r.readVia
}

// A fork's commit read names its parent's pull request, whose head branch lives in the fork. Where
// the App is installed on no repository that covers the parent, no event of the parent reaches
// Dispatch, so the read-through stores the pull request under the parent's own repository, as
// GitHub names it, with read_via naming the fork it was learned through: the row's installation and
// the repository its attribution is held to. The attribution is the one the fork's own pull request
// would get (by its branch, against the fork). Where the App is installed on the parent, the
// parent's own events keep the row, and the read-through keys it under the fork, as before; and a
// renamed repository, which GitHub answers under its new name for both the head and the base,
// names no parent and costs no installation lookup.
//
// Mutants: keying every answer under the repository asked (a: the row is the fork's); no
// installation test (b: the row moves to the installed parent); a parent test of the base alone
// (c: the renamed repository's installation is looked up).
func TestAForkCommitsParentPullRequestIsStoredUnderItsOwnRepository(t *testing.T) {
	t.Parallel()
	const sha = "38a8ce3c5f0000000000000000000000000000a1"
	for _, tc := range []struct {
		name string
		// installed is whether the App is installed on the parent.
		installed bool
		// renamed names the repository GitHub answers both the head and the base under, "" for
		// the fork and its parent.
		renamed string
		wantKey string
		wantVia string
	}{
		{name: "an uninstalled parent", wantKey: parentRepo, wantVia: forkRepo},
		{name: "an installed parent", installed: true, wantKey: forkRepo},
		{name: "a renamed repository", installed: true, renamed: "acme/renamed", wantKey: forkRepo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 3)
			fake := newFakeGitHub(t)
			if !tc.installed {
				fake.answerInstallation(parentRepo, http.StatusNotFound)
			}
			var renamedLookups atomic.Int32
			fake.handle("GET /repos/acme/renamed/installation", func(w http.ResponseWriter, _ *http.Request) {
				renamedLookups.Add(1)
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"message":"Not Found"}`)
			})
			pull := parentPullJSON(22415, "Fix the popup", "legion/HEAD-3", sha, "open")
			if tc.renamed != "" {
				pull["html_url"] = "https://github.com/" + tc.renamed + "/pull/22415"
				pull["head"].(map[string]any)["repo"] = map[string]any{"full_name": tc.renamed}
				pull["base"].(map[string]any)["repo"] = map[string]any{"full_name": tc.renamed}
			}
			fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{pull})
			})

			written, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, fake.newTestClient(), nil, forkRepo, sha, time.Now())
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

// A parent's pull request that no source above commit trailers attributes is attributed by its
// commit messages, which live in the parent's pull request: the read pages
// GET /repos/<parent>/pulls/{n}/commits with the fork's token, never the fork's own route, where
// GitHub has no such pull request (404) and the row would stay incomplete for good.
//
// Mutant: the commit read splits the repository the attribution is held to, the fork's.
func TestAParentPullRequestsCommitTrailersAreReadFromItsOwnRepository(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 4)
	const sha = "31313131313131313131313131313131313131a2"
	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{parentPullJSON(31, "Tidy the popup", "fix", sha, "open")})
	})
	var parentCommitReads, forkCommitReads atomic.Int32
	fake.handle("GET /repos/upstream/widgets/pulls/31/commits", func(w http.ResponseWriter, r *http.Request) {
		parentCommitReads.Add(1)
		if id := installationIDFromToken(r); id != 1 {
			t.Errorf("the parent's commits were read with installation %d's token, want the fork's, 1", id)
		}
		mustEncode(t, w, []any{map[string]any{"commit": map[string]any{"message": "fix: the popup\n\nDispatch: " + issue}}})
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

// The fork's CI record of a commit that heads a parent's pull request is keyed by the fork, the
// commit's repository, and the pull request's number, as GitHub's runs of the fork's commit name
// it, while Dispatch keeps the pull request under the parent (read_via the fork). So a write of the
// record (the CI record watch's) and the listener's settlement of it mark the issue that holds the
// parent's pull request read through the record's repository, as they marked it while the row was
// keyed under the fork; a record of another number marks nothing.
//
// Mutant: either statement marks by the record's repository alone (no mark).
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
	if got := marks(recordWatchWrite, forkRepo, 70, sha, readAt.Add(time.Hour), true); got != 1 {
		t.Errorf("a write of the fork's record of #70 marked %s %d times, want once", issue, got)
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
	if got := marks(recordWatchWrite, forkRepo, 70, sha, readAt.Add(time.Hour), false); got != 0 {
		t.Errorf("a write of the fork's record of #70 that owes no mark marked %s %d times, want none", issue, got)
	}
}

// The newest pull request head of an issue whose only pull request merged upstream is the parent's
// head as a commit of the fork it was learned through: the results read reads that head's check
// runs from its repository (api/results_ci.go), and the App is installed on the parent nowhere.
//
// Mutant: the statement answers the row's own repository.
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

// A row the guard read passed moves only while it still names the parent: a write that replaced it
// during the read (the fork's own pull request of that number, by its webhook) is left as it is.
//
// Mutant: the move rechecks the row's key and read_via alone.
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

// A parent's pull request merged upstream is no merge of its issue's work in the repository the
// issue resolves to, the fork, so MergeOfIssue leaves it out, as main did while such a row never
// read merged; and an issue that links the parent's pull request by its URL while another issue
// holds it gets no head of it, which it could not satisfy (its commit is the fork's).
//
// Mutants: MergeOfIssue reads every merged row of the issue; the linked arm joins a parent's row.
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
	merges, err := NewAttributor().MergeOfIssue(ctx, pool, holder, HeadAnswers{})
	if err != nil || len(merges) != 0 {
		t.Fatalf("the merges of %s = %+v, %v; want none: the merge is the parent's", holder, merges, err)
	}
	heads, err := NewAttributor().HeadsAttributedTo(ctx, pool, linker, HeadAnswers{})
	if err != nil {
		t.Fatalf("read the heads of %s: %v", linker, err)
	}
	for _, held := range heads {
		if held.Number == 95 {
			t.Fatalf("%s holds %+v, a head of the parent's pull request it links, want none", linker, held)
		}
	}
}
