package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	readVia, issueKey, headRepo            *string
	headRepoID                             *int64
	source                                 string
	complete                               bool
	checkedAt, mergedAt                    *time.Time
}

func readParentRow(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) (parentRow, bool) {
	t.Helper()
	var row parentRow
	err := pool.QueryRow(ctx, `
		select repo, head_sha, state, url, merge_commit_sha, read_via, issue_key, attribution_source,
			attribution_complete, checked_at, merged_at, head_repo, head_repo_id
		from pull_request_heads where repo = $1 and number = $2
	`, repo, number).Scan(&row.repo, &row.headSHA, &row.state, &row.url, &row.mergeCommit, &row.readVia, &row.issueKey,
		&row.source, &row.complete, &row.checkedAt, &row.mergedAt, &row.headRepo, &row.headRepoID)
	if errors.Is(err, pgx.ErrNoRows) {
		return parentRow{}, false
	}
	if err != nil {
		t.Fatalf("read the row of %s#%d: %v", repo, number, err)
	}
	return row, true
}

func (r parentRow) headRepoText() string {
	if r.headRepo == nil {
		return ""
	}
	return *r.headRepo
}

func holdByHeadRepo(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) {
	t.Helper()
	if _, err := pool.Exec(ctx, `update pull_request_heads set head_repo = $3, head_repo_id = $4 where repo = $1 and number = $2`,
		repo, number, forkRepo, writerForkID); err != nil {
		t.Fatalf("hold (%s, %d) by its head repository: %v", repo, number, err)
	}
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
		{name: "an installed parent", installed: true, wantKey: parentRepo},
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
			if row.headRepoText() != forkRepo {
				t.Fatalf("(%s, 22415).head_repo = %q, want %s, the repository of its head commit", tc.wantKey, row.headRepoText(), forkRepo)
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

// TestAnInstalledParentsPullRequestIsReadWithTheParentsToken shows that the history read of a
// parent's pull request the App is installed on, and the refresh of its row, use the parent's
// installation token: the parent is installation 2, the fork installation 1. The refresh pages no
// commit list where the read-through stored the head's commit keys, which credit the issue, and
// pages it with the parent's token where the read-through stored none, as main's refresh of the
// row it kept under the fork paged it. The close step's and the merge window's reads of the row's
// own pull request (ownPullRequest) page no commit list and leave the row as it stood, stamped:
// its issue, its completeness and its rule. Main's read of that number under the fork was refused
// and left the row so (Gemini's finding 2 on 9344f880; blockers B2 and B3 of its review of
// 77ff78bc).
func TestAnInstalledParentsPullRequestIsReadWithTheParentsToken(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 10)
	const sha = "2241622416224162241622416224162241622416"
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/upstream/widgets/installation", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"id": 2, "app_slug": "delivery-test", "permissions": fake.permissions})
	})
	serveForkOf(t, fake, forkRepo, parentRepo)
	pull := parentPullJSON(22416, "Fix the popup", "popup-fix", sha, "open")
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{pull})
	})
	var mu sync.Mutex
	reads := map[string][]int64{}
	record := func(route string, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		reads[route] = append(reads[route], installationIDFromToken(r))
	}
	fake.handle("GET /repos/upstream/widgets/pulls/22416/commits", func(w http.ResponseWriter, r *http.Request) {
		record("commits", r)
		mustEncode(t, w, []any{map[string]any{"sha": sha, "commit": map[string]any{"message": "Draw the popup\n\nDispatch: " + issue}}})
	})
	fake.handle("GET /repos/upstream/widgets/pulls/22416", func(w http.ResponseWriter, r *http.Request) {
		record("pull", r)
		mustEncode(t, w, pull)
	})
	fake.handle("GET /repos/acme/widgets/pulls/22416/commits", func(w http.ResponseWriter, r *http.Request) {
		record("fork commits", r)
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	client := fake.newTestClient()

	if _, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, client, nil, forkRepo, sha, time.Now()); err != nil {
		t.Fatalf("read through the fork's commit: %v", err)
	}
	mu.Lock()
	readThrough := fmt.Sprint(reads)
	mu.Unlock()
	if want := fmt.Sprint(map[string][]int64{"commits": {2}}); readThrough != want {
		t.Fatalf("the read-through read %s (route: installations of its tokens), want %s: the parent's commits with the parent's token", readThrough, want)
	}
	if row, stored := readParentRow(t, ctx, pool, parentRepo, 22416); !stored || row.readVia != nil || row.headRepoText() != forkRepo {
		t.Fatalf("(%s, 22416) = %+v (stored %v), want it stored with no read_via and head_repo %s, whose branch its head is", parentRepo, row, stored, forkRepo)
	}
	refresh := func(step, clear, wantPulls, wantCommits string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `update pull_request_heads set checked_at = null`+clear+` where repo = $1 and number = 22416`, parentRepo); err != nil {
			t.Fatalf("%s: leave (%s, 22416) unread: %v", step, parentRepo, err)
		}
		if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, nil, nil, parentRepo, 22416, time.Now()); err != nil {
			t.Fatalf("%s: refresh (%s, 22416): %v", step, parentRepo, err)
		}
		mu.Lock()
		pulls, commits, forkCommits := fmt.Sprint(reads["pull"]), fmt.Sprint(reads["commits"]), reads["fork commits"]
		mu.Unlock()
		if pulls != wantPulls || commits != wantCommits {
			t.Fatalf("%s: the parent's #22416 was read with installations %s and its commits with %s, want %s and %s: the parent's token",
				step, pulls, commits, wantPulls, wantCommits)
		}
		if len(forkCommits) != 0 {
			t.Fatalf("%s: the fork's commits route of #22416 was read with installations %v, want never", step, forkCommits)
		}
		if row, _ := readParentRow(t, ctx, pool, parentRepo, 22416); creditedTo(row.issueKey) != issue ||
			row.source != string(sourceCommitMessage) || row.readVia != nil || row.headRepoText() != forkRepo {
			t.Fatalf("%s: (%s, 22416) = %q by %q, read via %q, head %q; want %s by its commit trailer, no read_via, head %s",
				step, parentRepo, creditedTo(row.issueKey), row.source, row.readViaText(), row.headRepoText(), issue, forkRepo)
		}
	}
	refresh("the refresh at the read-through's commit keys", "", "[2]", "[2]")
	refresh("the refresh after a read-through that stored no commit keys",
		", commit_keys_head = null, commit_keys_base = null, commit_keys = null, commit_trailer_keys = null", "[2 2]", "[2 2]")
	var rule int
	if err := pool.QueryRow(ctx, `select attribution_rule from pull_request_heads where repo = $1 and number = 22416`, parentRepo).Scan(&rule); err != nil {
		t.Fatalf("read the attribution rule of (%s, 22416): %v", parentRepo, err)
	}
	for i, own := range []struct {
		step string
		read func() error
	}{
		{"the close step's read", func() error {
			_, _, err := NewAttributor().FreshPullRequestHead(ctx, pool, client, nil, parentRepo, 22416, time.Now())
			return err
		}},
		{"the merge window's owed read", func() error {
			a := NewAttributor()
			_, err := a.refreshPullRequestHead(ctx, a.waits, pool, client, nil, parentRepo, 22416, time.Now())
			return err
		}},
	} {
		if _, err := pool.Exec(ctx, `update pull_request_heads set checked_at = null, commit_keys_head = null, commit_keys_base = null,
			commit_keys = null, commit_trailer_keys = null where repo = $1 and number = 22416`, parentRepo); err != nil {
			t.Fatalf("%s: leave (%s, 22416) unread with no commit keys: %v", own.step, parentRepo, err)
		}
		if err := own.read(); err != nil {
			t.Fatalf("%s of (%s, 22416): %v", own.step, parentRepo, err)
		}
		mu.Lock()
		pulls, commits := len(reads["pull"]), fmt.Sprint(reads["commits"])
		mu.Unlock()
		if pulls != 3+i || commits != "[2 2]" {
			t.Fatalf("%s: the parent's #22416 was read %d times and its commits with %s, want %d and [2 2]: no commit list where main's read was refused",
				own.step, pulls, commits, 3+i)
		}
		row, _ := readParentRow(t, ctx, pool, parentRepo, 22416)
		var after int
		if err := pool.QueryRow(ctx, `select attribution_rule from pull_request_heads where repo = $1 and number = 22416`, parentRepo).Scan(&after); err != nil {
			t.Fatalf("%s: read the attribution rule of (%s, 22416): %v", own.step, parentRepo, err)
		}
		if creditedTo(row.issueKey) != issue || row.checkedAt == nil || !row.complete || after != rule {
			t.Fatalf("%s: (%s, 22416) = %q, read %v, complete %v, rule %d; want %s kept, the row stamped, complete and at rule %d, as main's refused read left it",
				own.step, parentRepo, creditedTo(row.issueKey), row.checkedAt != nil, row.complete, after, issue, rule)
		}
	}
}

// TestAForkKeptRowPagesItsCommitListOnlyWhereMainsRowPagedIt: a refresh of the pull request main
// kept under its fork (forkKeptRow) pages the commit list only where main's refresh of that row
// paged it. Main attributed the row as a pull request of its own head, so a title that names the
// issue credits it and no commit list is paged (titled). A row a parent webhook also made (only_fork
// false) is the parent's own row, which main did not keep under the fork, so its refresh pages no
// fork list either. The control, an untitled row only the fork's read made, pages the list once and
// credits the trailer, as main did.
//
// Mutants: drop forkKeptFacts (titled pages the list, Gemini's r18 measure: 2 requests to main's 1);
// drop the only_fork condition from forkKeptRow (not only the fork's pages the list, blocker B1).
func TestAForkKeptRowPagesItsCommitListOnlyWhereMainsRowPagedIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		number      int
		titled      bool
		parentMade  bool
		wantCommits int
		wantSource  attributionSource
	}{
		{name: "control: untitled, only the fork's read", number: 22430, wantCommits: 1, wantSource: sourceCommitMessage},
		{name: "titled", number: 22431, titled: true, wantSource: sourceTitleBody},
		{name: "not only the fork's read", number: 22432, parentMade: true, wantSource: sourceNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 10)
			sha := fmt.Sprintf("%040d", tc.number)
			fake := newFakeGitHub(t)
			fake.handle("GET /repos/upstream/widgets/installation", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, map[string]any{"id": 2, "app_slug": "delivery-test", "permissions": fake.permissions})
			})
			serveForkOf(t, fake, forkRepo, parentRepo)
			title := "Fix the popup"
			if tc.titled {
				title += " " + issue
			}
			pull := parentPullJSON(tc.number, title, "popup-fix", sha, "open")
			fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{pull})
			})
			var commitReads, forkCommitReads atomic.Int32
			fake.handle(fmt.Sprintf("GET /repos/upstream/widgets/pulls/%d/commits", tc.number), func(w http.ResponseWriter, _ *http.Request) {
				commitReads.Add(1)
				mustEncode(t, w, []any{map[string]any{"sha": sha, "commit": map[string]any{"message": "Draw the popup\n\nDispatch: " + issue}}})
			})
			fake.handle(fmt.Sprintf("GET /repos/upstream/widgets/pulls/%d", tc.number), func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, pull)
			})
			fake.handle(fmt.Sprintf("GET /repos/acme/widgets/pulls/%d/commits", tc.number), func(w http.ResponseWriter, _ *http.Request) {
				forkCommitReads.Add(1)
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"message":"Not Found"}`)
			})
			client := fake.newTestClient()
			if _, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, client, nil, forkRepo, sha, time.Now()); err != nil {
				t.Fatalf("read through the fork's commit: %v", err)
			}
			var onlyFork bool
			if err := pool.QueryRow(ctx, `select coalesce(ci_fork_repair->>'only_fork' = 'true', false) from pull_request_heads
				where repo = $1 and number = $2`, parentRepo, tc.number).Scan(&onlyFork); err != nil || !onlyFork {
				t.Fatalf("the read-through stored (%s, %d) with a CI repair naming the fork alone %v, %v; want true", parentRepo, tc.number, onlyFork, err)
			}
			clear := `checked_at = null, commit_keys_head = null, commit_keys_base = null, commit_keys = null, commit_trailer_keys = null`
			if tc.parentMade {
				clear += `, ci_fork_repair = ci_fork_repair || '{"only_fork":false}'`
			}
			if _, err := pool.Exec(ctx, `update pull_request_heads set `+clear+` where repo = $1 and number = $2`, parentRepo, tc.number); err != nil {
				t.Fatalf("leave (%s, %d) unread with no commit keys: %v", parentRepo, tc.number, err)
			}
			commitReads.Store(0)
			if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, nil, nil, parentRepo, tc.number, time.Now()); err != nil {
				t.Fatalf("refresh (%s, %d): %v", parentRepo, tc.number, err)
			}
			if got := int(commitReads.Load()); got != tc.wantCommits {
				t.Errorf("the refresh paged the commits of #%d %d times, want %d", tc.number, got, tc.wantCommits)
			}
			if got := forkCommitReads.Load(); got != 0 {
				t.Errorf("the fork's commits route of #%d was read %d times, want never", tc.number, got)
			}
			row, _ := readParentRow(t, ctx, pool, parentRepo, tc.number)
			wantIssue := issue
			if tc.wantSource == sourceNone {
				wantIssue = ""
			}
			if creditedTo(row.issueKey) != wantIssue || row.source != string(tc.wantSource) {
				t.Errorf("(%s, %d) = %q by %q, want %q by %q", parentRepo, tc.number, creditedTo(row.issueKey), row.source, wantIssue, tc.wantSource)
			}
		})
	}
}

// TestTheMergeWindowsReadsKeepAForkKeptRowAsItStood: main's merge window read the fork's own number,
// which GitHub refused, and left the row main kept under the fork as it stood. The window's reads
// of that row keep it so (keepStored): a title that now names the issue does not credit it by title
// and body, as it would for the reconcile's refresh (forkKeptFacts), and no commit list is paged.
// A write that credits another issue while the window's read is at GitHub is what stands, and the
// read keeps it: no write overtook the read, so the read stamps the row and leaves it complete.
//
// Mutants: apply forkKeptFacts to the window's reads too (Gemini r19 finding 1); judge whether a
// write overtook the read before the read's kept attribution is filled in (Gemini r19 finding 2).
func TestTheMergeWindowsReadsKeepAForkKeptRowAsItStood(t *testing.T) {
	t.Parallel()
	const number = 22433
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 10)
	sha := fmt.Sprintf("%040d", number)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/upstream/widgets/installation", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"id": 2, "app_slug": "delivery-test", "permissions": fake.permissions})
	})
	serveForkOf(t, fake, forkRepo, parentRepo)
	var mu sync.Mutex
	title := "Fix the popup"
	pull := func() map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return parentPullJSON(number, title, "popup-fix", sha, "open")
	}
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{pull()})
	})
	var commitReads atomic.Int32
	fake.handle(fmt.Sprintf("GET /repos/upstream/widgets/pulls/%d/commits", number), func(w http.ResponseWriter, _ *http.Request) {
		commitReads.Add(1)
		mustEncode(t, w, []any{map[string]any{"sha": sha, "commit": map[string]any{"message": "Draw the popup\n\nDispatch: " + issue}}})
	})
	var during func()
	fake.handle(fmt.Sprintf("GET /repos/upstream/widgets/pulls/%d", number), func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		write := during
		during = nil
		mu.Unlock()
		if write != nil {
			write()
		}
		mustEncode(t, w, pull())
	})
	fake.handle(fmt.Sprintf("GET /repos/acme/widgets/pulls/%d/commits", number), func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	client := fake.newTestClient()
	if _, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, client, nil, forkRepo, sha, time.Now()); err != nil {
		t.Fatalf("read through the fork's commit: %v", err)
	}
	unread := `update pull_request_heads set checked_at = null, commit_keys_head = null, commit_keys_base = null,
		commit_keys = null, commit_trailer_keys = null where repo = $1 and number = $2`
	if _, err := pool.Exec(ctx, unread, parentRepo, number); err != nil {
		t.Fatal(err)
	}
	if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, nil, nil, parentRepo, number, time.Now()); err != nil {
		t.Fatalf("refresh (%s, %d): %v", parentRepo, number, err)
	}
	if row, _ := readParentRow(t, ctx, pool, parentRepo, number); creditedTo(row.issueKey) != issue || row.source != string(sourceCommitMessage) {
		t.Fatalf("control: the refresh left (%s, %d) = %q by %q, want %s by its commit trailer", parentRepo, number, creditedTo(row.issueKey), row.source, issue)
	}
	var rule int
	if err := pool.QueryRow(ctx, `select attribution_rule from pull_request_heads where repo = $1 and number = $2`, parentRepo, number).Scan(&rule); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	title += " " + issue
	mu.Unlock()
	commitReads.Store(0)
	for _, own := range []struct {
		step string
		mode headReadMode
	}{
		{"the merge window's owed read", headReadMode{owedRead: true, ownPullRequest: true}},
		{"the merge window's own read", headReadMode{ownPullRequest: true}},
	} {
		if _, err := pool.Exec(ctx, unread, parentRepo, number); err != nil {
			t.Fatal(err)
		}
		a := NewAttributor()
		if _, err := a.freshPullRequestHead(ctx, a.waits, pool, client, nil, nil, parentRepo, number, time.Now(), own.mode); err != nil {
			t.Fatalf("%s of (%s, %d): %v", own.step, parentRepo, number, err)
		}
		row, _ := readParentRow(t, ctx, pool, parentRepo, number)
		var after int
		if err := pool.QueryRow(ctx, `select attribution_rule from pull_request_heads where repo = $1 and number = $2`, parentRepo, number).Scan(&after); err != nil {
			t.Fatal(err)
		}
		if creditedTo(row.issueKey) != issue || row.source != string(sourceCommitMessage) || !row.complete || row.checkedAt == nil || after != rule {
			t.Errorf("%s: (%s, %d) = %q by %q, complete %v, read %v, rule %d; want %s by its commit trailer, complete, stamped, at rule %d: as main's refused read left it",
				own.step, parentRepo, number, creditedTo(row.issueKey), row.source, row.complete, row.checkedAt != nil, after, issue, rule)
		}
		if got := commitReads.Load(); got != 0 {
			t.Errorf("%s: the commits of #%d were paged %d times, want none", own.step, number, got)
		}
	}
	other := seedHeadIssue(t, ctx, pool, 11)
	if _, err := pool.Exec(ctx, unread, parentRepo, number); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	during = func() {
		if _, err := pool.Exec(ctx, `update pull_request_heads set issue_key = $3 where repo = $1 and number = $2`, parentRepo, number, other); err != nil {
			t.Errorf("credit %s during the read: %v", other, err)
		}
	}
	mu.Unlock()
	a := NewAttributor()
	if _, err := a.freshPullRequestHead(ctx, a.waits, pool, client, nil, nil, parentRepo, number, time.Now(), headReadMode{ownPullRequest: true}); err != nil {
		t.Fatalf("the merge window's own read during another write: %v", err)
	}
	if row, _ := readParentRow(t, ctx, pool, parentRepo, number); creditedTo(row.issueKey) != other || !row.complete || row.checkedAt == nil {
		t.Errorf("the merge window's own read during another write left (%s, %d) = %q, complete %v, read %v; want %s, the write's, complete and stamped",
			parentRepo, number, creditedTo(row.issueKey), row.complete, row.checkedAt != nil, other)
	}
}

// TestAReadThroughAskedUnderTheParentKeepsTheForksCredit shows that a read of a commit asked under
// the parent, whose pull request's head is the fork a stored row holds as its head repository,
// answers the attribution held to that fork from the commit keys a read of the fork's commits
// stored at the head, for the writer and for the read-only caller alike, and pages no commit list:
// main's read asked under the parent paged none. Control: a row whose stored head repository has
// another GitHub id is another repository's, and the same answer credits nobody (row A6).
func TestAReadThroughAskedUnderTheParentKeepsTheForksCredit(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 14)
	const sha = "2242022420224202242022420224202242022420"
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for number, id := range map[int]int64{22420: writerForkID, 22421: writerOtherID} {
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: parentRepo, Number: number, HeadSHA: sha, HeadRef: "popup-fix", BaseRef: "main", State: "open",
			IssueKey: &issue, AttributionSource: string(sourceCommitMessage), AttributionComplete: true, Title: "Fix the popup",
			URL: parentURL(number), EventAt: &at, CheckedAt: &at,
		}); err != nil {
			t.Fatalf("store (%s, %d): %v", parentRepo, number, err)
		}
		if _, err := pool.Exec(ctx, `update pull_request_heads set head_repo = $3, head_repo_id = $4 where repo = $1 and number = $2`,
			parentRepo, number, forkRepo, id); err != nil {
			t.Fatalf("hold (%s, %d) by its head repository: %v", parentRepo, number, err)
		}
		storeTestCommitKeys(t, ctx, pool, parentRepo, number, sha, "main", "Draw the popup\n\nDispatch: "+issue)
	}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/upstream/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{
			parentPullJSON(22420, "Fix the popup", "popup-fix", sha, "open"),
			parentPullJSON(22421, "Fix the popup", "popup-fix", sha, "open"),
		})
	})
	var commitReads atomic.Int32
	fake.handle("GET /repos/upstream/widgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		commitReads.Add(1)
		mustEncode(t, w, []any{map[string]any{"sha": sha, "commit": map[string]any{"message": "Draw the popup\n\nDispatch: " + issue}}})
	})
	client := fake.newTestClient()

	pulls, err := NewAttributor().ReadCommitPulls(ctx, pool, client, nil, parentRepo, sha, time.Now())
	if err != nil || len(pulls.Heads) != 2 {
		t.Fatalf("the read-only read answered %+v, %v; want two heads and no error", pulls.Heads, err)
	}
	for _, head := range pulls.Heads {
		switch head.Number {
		case 22420:
			if creditedTo(head.IssueKey) != issue || head.HeadRepo != forkRepo || !head.AttributionComplete {
				t.Errorf("the read-only read answers #22420 credited to %q, head %q, complete %v; want %s, head %s, complete",
					creditedTo(head.IssueKey), head.HeadRepo, head.AttributionComplete, issue, forkRepo)
			}
		case 22421:
			if head.IssueKey != nil {
				t.Errorf("control: the read-only read answers #22421 credited to %q, want nobody: its stored head repository is another", *head.IssueKey)
			}
		}
	}
	if _, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, client, nil, parentRepo, sha, time.Now()); err != nil {
		t.Fatalf("the writer's read: %v", err)
	}
	if row, _ := readParentRow(t, ctx, pool, parentRepo, 22420); creditedTo(row.issueKey) != issue || row.headRepoText() != forkRepo {
		t.Fatalf("after the writer's read (%s, 22420) = %q, head %q; want %s, head %s",
			parentRepo, creditedTo(row.issueKey), row.headRepoText(), issue, forkRepo)
	}
	if row, _ := readParentRow(t, ctx, pool, parentRepo, 22421); row.issueKey != nil {
		t.Fatalf("control: after the writer's read (%s, 22421) = %q, want nobody", parentRepo, creditedTo(row.issueKey))
	}
	if reads := commitReads.Load(); reads != 0 {
		t.Fatalf("the reads asked under the parent paged a commit list %d times, want none", reads)
	}
}

// TestAParentTokenAReadThroughCannotMintSkipsOnlyThatPullRequest shows that where the App is
// installed on the parent but the parent's installation token cannot be minted, the read-through
// stores nothing for that pull request and answers the failure, and that a rate limit on the mint
// is answered as a rate limit.
func TestAParentTokenAReadThroughCannotMintSkipsOnlyThatPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		status  int
		limited bool
	}{
		{"a refused mint", http.StatusInternalServerError, false},
		{"a rate-limited mint", http.StatusForbidden, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			const sha = "2242522425224252242522425224252242522425"
			fake := newFakeGitHub(t)
			fake.handle("GET /repos/upstream/widgets/installation", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, map[string]any{"id": 2, "app_slug": "delivery-test", "permissions": fake.permissions})
			})
			fake.handle("POST /app/installations/2/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
				if tc.limited {
					w.Header().Set("X-RateLimit-Remaining", "0")
					w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, `{"message":"no token"}`)
			})
			serveForkOf(t, fake, forkRepo, parentRepo)
			fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{parentPullJSON(22425, "Fix the popup", "popup-fix", sha, "open")})
			})
			written, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, fake.newTestClient(), nil, forkRepo, sha, time.Now())
			if err == nil || written != 0 {
				t.Fatalf("the read-through wrote %d rows, %v; want none and the mint's failure", written, err)
			}
			if _, limited := githubapp.AsRateLimit(err); limited != tc.limited {
				t.Fatalf("the read-through's error %v reads as a rate limit: %v, want %v", err, limited, tc.limited)
			}
			if row, stored := readParentRow(t, ctx, pool, parentRepo, 22425); stored {
				t.Fatalf("(%s, 22425) = %+v is stored, want nothing", parentRepo, row)
			}
		})
	}
}

// TestAMergeOfAForkHeldParentPullRequestLeavesItsInputsFresh shows that storing a merged parent's
// pull request whose head row holds the issue a read held to the fork gave it does not mark the
// delivery row's inputs stale: the stored inputs, held to the head row's fork (head_repo), judge
// the same issue. A head row credited to nobody, whose inputs name no issue, stays fresh as well.
func TestAMergeOfAForkHeldParentPullRequestLeavesItsInputsFresh(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 17)
	at := time.Now().Add(-time.Hour)
	for number, credited := range map[int]*string{22426: &issue, 22427: nil} {
		branch := "popup-fix"
		if credited != nil {
			branch = "legion/" + issue
		}
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: parentRepo, Number: number, HeadSHA: fmt.Sprintf("%040d", number), HeadRef: branch, BaseRef: "main",
			State: "merged", IssueKey: credited, AttributionSource: string(sourceCommitMessage), AttributionComplete: true,
			Title: "Fix the popup", URL: parentURL(number), MergedAt: &at, EventAt: &at, CheckedAt: &at,
		}); err != nil {
			t.Fatalf("store (%s, %d): %v", parentRepo, number, err)
		}
		holdByHeadRepo(t, ctx, pool, parentRepo, number)
		inputs := attributionInputsFrom(attributionFacts{Repo: parentRepo, URL: parentURL(number), Title: "Fix the popup", HeadRef: branch})
		inputs.HeadRepo = new(forkRepo)
		if _, err := NewAttributor().storeCompletedPullRequest(ctx, pool, DeliveryPullRequest{
			Repo: parentRepo, Number: number, Title: "Fix the popup", URL: parentURL(number), Author: "octocat",
			CreatedAt: &at, MergedAt: &at, Attribution: &inputs,
		}, &at); err != nil {
			t.Fatalf("store the merge of #%d: %v", number, err)
		}
	}
	for number, want := range map[int]bool{22426: false, 22427: false} {
		var stale bool
		if err := pool.QueryRow(ctx, `select attribution_inputs_stale from delivery_pull_requests where repo = $1 and number = $2`,
			parentRepo, number).Scan(&stale); err != nil {
			t.Fatalf("read #%d's stale mark: %v", number, err)
		}
		if stale != want {
			t.Errorf("#%d's inputs stale = %v, want %v", number, stale, want)
		}
	}
}

// The stored pass keeps the credit on both rows of a merged parent's pull request when the fork's
// stored ID matches the project's ID for the issue's repository. It clears credit on both rows
// when the IDs disagree.
func TestAStoredPassLeavesTheIssueOfAMergedParentPullRequestItsForkGave(t *testing.T) {
	t.Parallel()
	const (
		number   = 2120
		headRepo = "someone/gadgets"
	)
	for _, tc := range []struct {
		name    string
		id      int64
		matches bool
	}{
		{"the project recorded the fork's ID", writerForkID, true},
		{"the project recorded a different ID", writerOtherID, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newEveryMove(t)
			issue := m.issues.own
			if _, err := m.pool.Exec(m.ctx, `update issues set repo = $2 where key = $1`, issue, headRepo); err != nil {
				t.Fatalf("set the issue's repository to %s: %v", headRepo, err)
			}
			seedProjectRepositoryID(t, m.ctx, m.pool, "GDGT", headRepo, tc.id)
			pull := firstSourcePull{
				title: "Fix the popup", branch: "popup-fix", commits: []string{"Tidy the popup\n\nDispatch: " + issue}, merged: true, headRepo: headRepo,
			}
			at := firstSourceMerged
			if err := UpsertPullRequestHead(m.ctx, m.pool, nil, PullRequestHead{
				Repo: "acme/gadgets", Number: number, HeadSHA: firstSourceHead(number), HeadRef: pull.branch, BaseRef: "main",
				State: "merged", IssueKey: &issue, AttributionSource: string(sourceCommitMessage), AttributionComplete: true,
				Title: pull.title, URL: firstSourceURL(number), MergedAt: &at, EventAt: &at, CheckedAt: &at,
				HeadRepo: headRepo, HeadRepoID: writerForkID,
			}); err != nil {
				t.Fatalf("store (acme/gadgets, %d): %v", number, err)
			}
			var storedIssue *string
			if !tc.matches {
				storedIssue = &issue
			}
			storeFirstSourceDelivery(t, m.ctx, m.pool, number, pull, storedIssue)
			before := m.moves()
			m.stored()
			want := ""
			if tc.matches {
				want = issue
				if after := m.moves(); !sameCounts(after, before) {
					t.Errorf("the stored pass appended attribution moves: %v before, %v after; want none", before, after)
				}
			}
			m.credited(number, "the stored pass", want)
		})
	}
}

type parentRowShape struct {
	name     string
	readVia  string
	headRepo bool
}

var parentRowShapes = []parentRowShape{
	{name: "installed", headRepo: true},
	{name: "uninstalled", readVia: forkRepo, headRepo: true},
	{name: "uninstalled-legacy", readVia: forkRepo},
}

func (s parentRowShape) store(t *testing.T, ctx context.Context, pool *store.Pool, head PullRequestHead) {
	t.Helper()
	head.ReadVia = s.readVia
	if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatalf("%s: store (%s, %d): %v", s.name, head.Repo, head.Number, err)
	}
	if s.headRepo {
		holdByHeadRepo(t, ctx, pool, head.Repo, head.Number)
	}
}

func TestAForksCIRecordMarksTheIssueOfTheParentsPullRequestItReads(t *testing.T) {
	t.Parallel()
	for _, shape := range parentRowShapes {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 5)
			const sha = "7070707070707070707070707070707070707070"
			readAt := time.Now()
			shape.store(t, ctx, pool, PullRequestHead{
				Repo: parentRepo, Number: 70, HeadSHA: sha, HeadRef: "legion/" + issue, BaseRef: "main", State: "open",
				IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
				URL: parentURL(70), EventAt: &readAt, CheckedAt: &readAt,
			})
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
				t.Errorf("the settlement of other/fork#70 marked %s %d times, want none: the row's head is %s", issue, got, forkRepo)
			}
			if got := marks(recordWatchWrite, forkRepo, 70, sha, readAt.Add(time.Hour), false, readAt); got != 0 {
				t.Errorf("a write of the fork's record of #70 that owes no mark marked %s %d times, want none", issue, got)
			}
			if got := marks(oweCommit, "other/fork", sha); got != 0 {
				t.Errorf("a change of other/fork's record at %s marked %s %d times, want none: the row's head is %s", sha, issue, got, forkRepo)
			}
			if got := marks(oweCommit, forkRepo, "7171717171717171717171717171717171717171"); got != 0 {
				t.Errorf("a change of the fork's record at another commit marked %s %d times, want none", issue, got)
			}
		})
	}
}

func TestTheNewestHeadOfAParentsPullRequestIsTheForksCommit(t *testing.T) {
	t.Parallel()
	for _, shape := range parentRowShapes {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 6)
			const head, merge = "8080808080808080808080808080808080808080", "8181818181818181818181818181818181818181"
			at := time.Now().Add(-time.Hour)
			shape.store(t, ctx, pool, PullRequestHead{
				Repo: parentRepo, Number: 80, HeadSHA: head, HeadRef: "legion/" + issue, BaseRef: "main", State: "merged",
				IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
				URL: parentURL(80), MergeCommitSHA: merge, MergedAt: &at, EventAt: &at, CheckedAt: &at,
			})
			newest, found, err := NewestPullRequestHead(ctx, pool, issue, HeadAnswers{})
			if err != nil || !found || newest.Repo != parentRepo || newest.HeadRepo != forkRepo || newest.Number != 80 || newest.HeadSHA != head {
				t.Fatalf("the newest head of %s = %+v (found %v, %v), want #80 of %s at %s of %s", issue, newest, found, err, parentRepo, head, forkRepo)
			}
		})
	}
}

func TestTheMoveLeavesARowReplacedDuringItsGuardRead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 7)
	readAt := time.Now().Add(-48 * time.Hour)
	storeForkKeyedRow(t, ctx, pool, 90, "https://github.com/acme/widgets/pull/90", "open", issue, readAt)
	reconcile := NewReconcile(pool, nil, events.NewBroker(), NewAttributor())
	if moved, err := reconcile.moveParentRow(ctx, parentRowCandidate{repo: forkRepo, number: 90, urlRepo: parentRepo}, false, pullRequestPayload{}); err != nil || moved {
		t.Fatalf("move (%s, 90) = %v, %v; want no move and no error", forkRepo, moved, err)
	}
	if _, held := readParentRow(t, ctx, pool, parentRepo, 90); held {
		t.Fatalf("(%s, 90) was moved to %s, though its url names its own repository", forkRepo, parentRepo)
	}
	if row, held := readParentRow(t, ctx, pool, forkRepo, 90); !held || row.readVia != nil {
		t.Fatalf("(%s, 90) = %+v (held %v), want it as stored", forkRepo, row, held)
	}
}

// TestAnIssueThatLinksAParentsPullRequestHoldsItsHead shows that an issue whose external link names
// a parent's pull request holds that pull request's head, in every shape its row is stored in,
// credited to nobody: the link is matched by the row's own key. Control: an issue whose link names
// another repository's pull request of the same number holds no head of the parent's row.
func TestAnIssueThatLinksAParentsPullRequestHoldsItsHead(t *testing.T) {
	t.Parallel()
	const siblingRepo = "sibling/widgets"
	for _, shape := range parentRowShapes {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			linker, forkLinker := seedHeadIssue(t, ctx, pool, 12), seedHeadIssue(t, ctx, pool, 13)
			const head = "9797979797979797979797979797979797979797"
			at := time.Now().Add(-time.Hour)
			shape.store(t, ctx, pool, PullRequestHead{
				Repo: parentRepo, Number: 97, HeadSHA: head, HeadRef: "popup-fix", BaseRef: "main", State: "open",
				AttributionSource: string(sourceNone), AttributionComplete: true, Title: "Fix the popup",
				URL: parentURL(97), EventAt: &at, CheckedAt: &at,
			})
			for issue, url := range map[string]string{linker: parentURL(97), forkLinker: "https://github.com/" + siblingRepo + "/pull/97"} {
				if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, issue, url); err != nil {
					t.Fatalf("link %s to %s: %v", issue, url, err)
				}
			}
			heads, err := NewAttributor().HeadsAttributedTo(ctx, pool, linker, HeadAnswers{}, nil, nil)
			if err != nil {
				t.Fatalf("read the heads of %s: %v", linker, err)
			}
			if len(heads) != 1 || heads[0].Number != 97 || heads[0].HeadSHA != head || !strings.EqualFold(heads[0].LinkedRepo, parentRepo) ||
				heads[0].Repo != parentRepo || heads[0].HeadRepo != forkRepo {
				t.Fatalf("%s holds %+v, want the one head of %s#97 it links, at %s of %s", linker, heads, parentRepo, head, forkRepo)
			}
			forkHeads, err := NewAttributor().HeadsAttributedTo(ctx, pool, forkLinker, HeadAnswers{}, nil, nil)
			if err != nil {
				t.Fatalf("read the heads of %s: %v", forkLinker, err)
			}
			if len(forkHeads) != 0 {
				t.Fatalf("control: %s holds %+v, want none: its link names %s#97, the same number of another repository, which no row is", forkLinker, forkHeads, siblingRepo)
			}
		})
	}
}

// TestAParentsMergeIsNoMergeOfTheForkAndALinkedHead shows that a parent's merged pull request whose
// head is the fork's is no merge of the issue that holds it, and that an issue linking the parent's
// pull request holds its head in the shape the holder's attributed head has: the parent as the pull
// request's repository and the fork as the commit's. Control: an issue whose link names the fork's
// pull request of the same number holds no head of it.
func TestAParentsMergeIsNoMergeOfTheForkAndALinkedHead(t *testing.T) {
	t.Parallel()
	for _, shape := range parentRowShapes {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			holder, linker, forkLinker := seedHeadIssue(t, ctx, pool, 8), seedHeadIssue(t, ctx, pool, 9), seedHeadIssue(t, ctx, pool, 10)
			const head, merge = "9595959595959595959595959595959595959595", "9696969696969696969696969696969696969696"
			at := time.Now().Add(-time.Hour)
			shape.store(t, ctx, pool, PullRequestHead{
				Repo: parentRepo, Number: 95, HeadSHA: head, HeadRef: "legion/" + holder, BaseRef: "main", State: "merged",
				IssueKey: &holder, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
				URL: parentURL(95), MergeCommitSHA: merge, MergedAt: &at, EventAt: &at, CheckedAt: &at,
			})
			for issue, url := range map[string]string{linker: parentURL(95), forkLinker: "https://github.com/" + forkRepo + "/pull/95"} {
				if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, issue, url); err != nil {
					t.Fatalf("link %s to %s: %v", issue, url, err)
				}
			}
			merges, err := NewAttributor().MergeOfIssue(ctx, pool, holder, store.RepositoryWalk{}, HeadAnswers{})
			if err != nil || len(merges) != 0 {
				t.Fatalf("the merges of %s = %+v, %v; want none: the merge is the parent's", holder, merges, err)
			}
			headsOf := func(issue string) []AttributedHead {
				t.Helper()
				heads, err := NewAttributor().HeadsAttributedTo(ctx, pool, issue, HeadAnswers{}, nil, nil)
				if err != nil {
					t.Fatalf("read the heads of %s: %v", issue, err)
				}
				return heads
			}
			held, linked := headsOf(holder), headsOf(linker)
			if len(held) != 1 || len(linked) != 1 || linked[0].Number != 95 || linked[0].HeadSHA != head {
				t.Fatalf("%s holds %+v and %s holds %+v, want each the one head of %s#95", holder, held, linker, linked, parentRepo)
			}
			if linked[0].Repo != held[0].Repo || linked[0].HeadRepo != held[0].HeadRepo || held[0].Repo != parentRepo || held[0].HeadRepo != forkRepo {
				t.Errorf("the linked head names %q and %q, the attributed one %q and %q; want both %s, the pull request's, and %s, the commit's",
					linked[0].Repo, linked[0].HeadRepo, held[0].Repo, held[0].HeadRepo, parentRepo, forkRepo)
			}
			if heads := headsOf(forkLinker); len(heads) != 0 {
				t.Fatalf("control: %s holds %+v, want none: its link names %s#95, the fork's same number", forkLinker, heads, forkRepo)
			}
		})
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
	holdByHeadRepo(t, ctx, pool, parentRepo, number)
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

	envelope := map[string]string{
		"kind": "pr", "action": "edited", "repo": parentRepo, "number": "40",
		"title": cited + ": the popup", "body": "Fixes " + citedIssue + "\n\nDispatch: " + cited,
		"head_ref": "legion/" + branched, "head_repo": forkRepo, "head_repo_id": strconv.FormatInt(writerForkID, 10),
		"head_sha": parentHead, "base_ref": "main", "state": "open", "merged": "false", "url": parentURL(40),
		"updated_at": "2026-12-11T00:00:00Z",
	}
	intake := newIntake(tuningFor(t), nil, pool, nil, client, events.NewBroker(), nil, NewAttributor())
	if _, err := intake.recordPullRequestHead(ctx, envelope, 40); err != nil {
		t.Fatalf("record the parent's event of #40: %v", err)
	}
	if row, _ := readParentRow(t, ctx, pool, parentRepo, 40); creditedTo(row.issueKey) != branched || row.source != string(sourceBranch) {
		t.Fatalf("after the parent's event (%s, 40) = %s by %q, want %s by its branch", parentRepo, creditedTo(row.issueKey), row.source, branched)
	}
	at := time.Now().Add(-time.Hour)
	if _, err := pool.Exec(ctx, `update pull_request_heads set state = 'merged', merged_at = $3 where repo = $1 and number = $2`, parentRepo, 40, at); err != nil {
		t.Fatalf("merge (%s, 40): %v", parentRepo, err)
	}
	inputs := attributionInputsFrom(attributionFacts{Repo: parentRepo, URL: parentURL(40), Title: envelope["title"], Body: envelope["body"], HeadRef: envelope["head_ref"]})
	inputs.HeadRepo = new(forkRepo)
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: parentRepo, Number: 40, Title: envelope["title"], URL: parentURL(40), Author: "octocat", CreatedAt: &at, MergedAt: &at,
		Attribution: &inputs,
	}); err != nil {
		t.Fatalf("store the delivery row of (%s, 40): %v", parentRepo, err)
	}
	if _, err := NewAttributor().AttributePullRequests(ctx, pool, events.NewBroker(), AttributionResolveBatch); err != nil {
		t.Fatalf("the stored pass: %v", err)
	}
	if row, _ := readParentRow(t, ctx, pool, parentRepo, 40); creditedTo(row.issueKey) != branched {
		t.Fatalf("after the stored pass (%s, 40) = %s, want %s by its branch", parentRepo, creditedTo(row.issueKey), branched)
	}
	if got := storedIssueKey(t, ctx, pool, parentRepo, 40); got != branched {
		t.Fatalf("after the stored pass the delivery row of (%s, 40) = %s, want %s by its branch", parentRepo, got, branched)
	}
}

// TestAnEventOfTheParentClearsItsReadVia: the parent's own event clears a row's read_via, stores
// its head repository and keeps the fork's credit; a refresh the event overtook writes no read_via
// back.
func TestAnEventOfTheParentClearsItsReadVia(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	readAgo := time.Now().Add(-2 * time.Hour)
	headOf := func(number int) string { return fmt.Sprintf("%040x", number) }
	for _, number := range []int{70, 71} {
		storeParentRow(t, ctx, pool, number, headOf(number), issue, readAgo)
	}
	fake := newFakeGitHub(t)
	intake := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
	event := func(number int) error {
		_, err := intake.recordPullRequestHead(ctx, map[string]string{
			"kind": "pr", "action": "edited", "repo": parentRepo, "number": strconv.Itoa(number),
			"title": "the work", "body": "", "head_ref": "legion/" + issue, "head_repo": forkRepo,
			"head_repo_id": strconv.FormatInt(writerForkID, 10), "head_sha": headOf(number), "base_ref": "main",
			"state": "open", "merged": "false", "url": parentURL(number), "updated_at": "2026-12-14T00:00:00Z",
		}, number)
		return err
	}

	if err := event(70); err != nil {
		t.Fatalf("write the parent's event of #70: %v", err)
	}
	if row, held := readParentRow(t, ctx, pool, parentRepo, 70); !held || row.readVia != nil || row.headRepoText() != forkRepo || creditedTo(row.issueKey) != issue {
		t.Fatalf("after the parent's event (%s, 70) = %+v (held %v), want it read via none, head %s, %s kept", parentRepo, row, held, forkRepo, issue)
	}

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
	if !held || row.readVia != nil || row.headRepoText() != forkRepo || creditedTo(row.issueKey) != issue {
		t.Fatalf("after a refresh the parent's event overtook, (%s, 71) = %+v (held %v), want it read via none, head %s, %s kept", parentRepo, row, held, forkRepo, issue)
	}
}

// TestARenamedForkKeepsItsParentPullRequestsIssue is row A3 through the parent pull requests step:
// the fork renamed under the same GitHub id keeps the row's issue over two reads, and the stored
// pass after the merge keeps it too (row S1).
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
	reconcile := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())

	for read := 1; read <= 2; read++ {
		if _, err := pool.Exec(ctx, `update pull_request_heads set checked_at = $3 where repo = $1 and number = $2`, parentRepo, 72, time.Now().Add(-2*time.Hour)); err != nil {
			t.Fatalf("age the read of (%s, 72): %v", parentRepo, err)
		}
		if err := reconcile.ReadParentPullRequests(ctx, time.Now()); err != nil {
			t.Fatalf("read %d of the parent pull requests: %v", read, err)
		}
		if got := reads.of(parentRepo + "#72"); len(got) != read {
			t.Fatalf("control: the timer read %s#72 %d times, want %d", parentRepo, len(got), read)
		}
		row, held := readParentRow(t, ctx, pool, parentRepo, 72)
		if !held || creditedTo(row.issueKey) != issue || row.source != string(sourceBranch) || row.readViaText() != forkRepo ||
			row.headRepoText() != writerRenamed || row.headRepoID == nil || *row.headRepoID != writerForkID {
			t.Fatalf("after read %d of the renamed fork's head (%s, 72) = %+v (held %v); want %s by its branch, read via %s, head %s (id %d)",
				read, parentRepo, row, held, issue, forkRepo, writerRenamed, writerForkID)
		}
	}
	at := time.Now().Add(-time.Hour)
	if _, err := pool.Exec(ctx, `update pull_request_heads set state = 'merged', merged_at = $3 where repo = $1 and number = $2`, parentRepo, 72, at); err != nil {
		t.Fatalf("merge (%s, 72): %v", parentRepo, err)
	}
	inputs := attributionInputsFrom(attributionFacts{Repo: parentRepo, URL: parentURL(72), Title: "the work", HeadRef: "legion/" + issue})
	inputs.HeadRepo = new(writerRenamed)
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: parentRepo, Number: 72, Title: "the work", URL: parentURL(72), Author: "octocat", CreatedAt: &at, MergedAt: &at, Attribution: &inputs,
	}); err != nil {
		t.Fatalf("store the delivery row of (%s, 72): %v", parentRepo, err)
	}
	if _, err := NewAttributor().AttributePullRequests(ctx, pool, events.NewBroker(), AttributionResolveBatch); err != nil {
		t.Fatalf("the stored pass: %v", err)
	}
	if row, _ := readParentRow(t, ctx, pool, parentRepo, 72); creditedTo(row.issueKey) != issue {
		t.Fatalf("after the stored pass (%s, 72) = %s, want %s kept (S1)", parentRepo, creditedTo(row.issueKey), issue)
	}
	if got := storedIssueKey(t, ctx, pool, parentRepo, 72); got != issue {
		t.Fatalf("after the stored pass the delivery row of (%s, 72) = %s, want %s", parentRepo, got, issue)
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
			ranks[head.Repo] = head.MergeRank
		}
		if len(heads) != 2 || ranks[forkRepo] != 1 || ranks[parentRepo] != 2 {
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

// storeParentPullReadThroughTheFork stores the parent's open pull request number, whose branch
// names issue, as a read-through of the fork's commit stores it where the App is installed on the
// parent (readThroughRowKey): on this branch under the parent's key, with the parent's url and no
// read_via, a row no parent pull request move checks (pull_request_heads_moves_to). main keyed it
// under the fork. GitHub has no pull request of that number in the fork.
func storeParentPullReadThroughTheFork(t *testing.T, ctx context.Context, pool *store.Pool, number int, issue string) {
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
	row, stored := readParentRow(t, ctx, pool, parentRepo, number)
	if !stored || row.readViaText() != "" || row.url != parentURL(number) || row.state != "open" {
		t.Fatalf("setup: (%s, %d) = %+v (stored %v), want the parent's open pull request keyed under the parent with no read_via", parentRepo, number, row, stored)
	}
	if _, underFork := readParentRow(t, ctx, pool, forkRepo, number); underFork {
		t.Fatalf("setup: (%s, %d) is stored, want the parent's pull request under the parent's key alone", forkRepo, number)
	}
	var movesTo *string
	if err := pool.QueryRow(ctx, `select pull_request_heads_moves_to(repo, number, url, read_via) from pull_request_heads where repo = $1 and number = $2`,
		parentRepo, number).Scan(&movesTo); err != nil || movesTo != nil {
		t.Fatalf("setup: the move checks (%s, %d) for %v (%v), want no move", parentRepo, number, movesTo, err)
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

// TestAReadOfTheForksWindowOwesNoReadOfItsParentsPullRequestKeyedUnderIt shows a read of the
// fork's merge window repository owing no read of the parent's pull request #76 that a
// read-through stored, where the App is installed on the parent (hiddenCreditReadsOwed). main keyed
// that row under the fork, and the window's read of it asked GitHub for the fork's own #76, which
// is none: GitHub answers 404, and a read owed it would be retried without end. This branch keys it
// under the parent, and the fork's window owes it no read under either key. The fork's own #77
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
			storeParentPullReadThroughTheFork(t, ctx, pool, parents, issue)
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
				if _, err := pool.Exec(ctx, `update pull_request_heads set issue_key = 'PRIV-1' where (repo = $1 and number = $2) or (repo = $3 and number = $4)`,
					parentRepo, parents, forkRepo, own); err != nil {
					t.Fatalf("credit (%s, %d) and (%s, %d) to PRIV-1: %v", parentRepo, parents, forkRepo, own, err)
				}
			}
			if _, err := pool.Exec(ctx, hiddenCreditReadsOwed, forkRepo, tc.turned, MergeWindowRefreshChannel, "dispatch_test_window"); err != nil {
				t.Fatalf("owe the reads a merge window read of %s owes: %v", forkRepo, err)
			}
			if linkReadOwed(t, ctx, pool, forkRepo, parents) {
				t.Errorf("the read of %s owes (%s, %d) a read, want none: the row is the parent's pull request, and the window's read of it asks GitHub for the fork's", forkRepo, forkRepo, parents)
			}
			if linkReadOwed(t, ctx, pool, parentRepo, parents) {
				t.Errorf("the read of %s owes (%s, %d) a read, want none: the window is the fork's, and main's read of it owes none", forkRepo, parentRepo, parents)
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
			insert into pull_request_heads
				(repo, number, head_sha, head_ref, base_ref, state, event_at, url, pull_request_id, head_repo, head_repo_id)
			values ($1, $2, $3, 'legion/work', 'main', 'open', $4, $5, $2::integer, $6, 4242)
		`, repo, number, formerH1, at, parentURL(number), forkRepo); err != nil {
			t.Fatalf("store %s#%d: %v", repo, number, err)
		}
	}
	return parentRepo, forkRepo
}

func moveOntoTheParentsRow(t *testing.T, ctx context.Context, pool *store.Pool, number int) {
	t.Helper()
	reconcile := NewReconcile(pool, nil, events.NewBroker(), NewAttributor())
	row := parentRowCandidate{repo: forkRepo, number: number, urlRepo: parentRepo}
	if moved, err := reconcile.moveParentRow(ctx, row, true, pullRequestPayload{}); err != nil || !moved {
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
				if _, err := pool.Exec(ctx, `insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, $2, $3, $4)`,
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
			if _, err := pool.Exec(ctx, `insert into pull_request_former_heads (repo, number, head_sha) values ($1, $2, $3)`,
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
		head.PullRepositoryID, head.PullRequestID = testRepositoryID(parentRepo), number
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
		insert into pull_request_former_heads (repo, number, head_sha, event_at)
		values ($1, $2, $3, $4), ($1, $2, $5, $6)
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

	if _, err := pool.Exec(ctx, `insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, $2, $3, $4)`,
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
		select repo || '@' || head_sha from pull_request_former_heads where number = $1 order by repo, head_sha`, number)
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

// The branch keys a parent's pull request under the parent when a result's commit read finds it, so
// the mark of that read is the parent's from the start. A row main stored under the fork keeps its
// mark through its move, as on main.
func TestAResultReadMarkFollowsAParentPullsStoredKey(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	const (
		number  = 22415
		sha     = "38a8ce3c5f0000000000000000000000000000a1"
		forkRow = 22416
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
	parentHead, present := readParentRow(t, ctx, pool, parentRepo, number)
	if _, held := readParentRow(t, ctx, pool, forkRepo, number); held || !present || parentHead.url != parentURL(number) {
		t.Fatalf("after the read: fork row %t, parent row %t %+v; want the parent's row alone", held, present, parentHead)
	}
	if keys := resultReadMarkKeys(t, ctx, pool, number); !slices.Equal(keys, []string{parentRepo}) {
		t.Fatalf("the result read of %s#%d left marks at %v, want %s", parentRepo, number, keys, parentRepo)
	}

	storeForkKeyedRow(t, ctx, pool, forkRow, parentURL(forkRow), "open", issue, time.Now().Add(-time.Hour))
	if _, err := pool.Exec(ctx, `insert into pull_request_commit_read_heads (repo, number) values (lower($1), $2)`, forkRepo, forkRow); err != nil {
		t.Fatalf("mark %s#%d as read from a result's commit: %v", forkRepo, forkRow, err)
	}
	after := newFakeGitHub(t)
	after.answerInstallation(parentRepo, http.StatusNotFound)
	serveForkOf(t, after, forkRepo, parentRepo)
	servePulls(t, after, &parentReads{}, map[string]map[string]any{
		fmt.Sprintf("%s#%d", parentRepo, forkRow): parentPullJSON(forkRow, "the work", "legion/work", fmt.Sprintf("%040x", forkRow), "open"),
	})
	reconcile := NewReconcile(pool, after.newTestClient(), events.NewBroker(), attributor)
	moves, _, err := reconcile.moveParentPullRequests(ctx)
	if err != nil || moves != 1 {
		t.Fatalf("reconcile moved %d rows, want one: %v", moves, err)
	}
	moved, present := readParentRow(t, ctx, pool, parentRepo, forkRow)
	if _, stillFork := readParentRow(t, ctx, pool, forkRepo, forkRow); stillFork || !present || moved.readViaText() != forkRepo {
		t.Fatalf("after move: fork exists=%t parent present=%t parent=%+v", stillFork, present, moved)
	}
	if keys := resultReadMarkKeys(t, ctx, pool, forkRow); !slices.Equal(keys, []string{parentRepo}) {
		t.Errorf("moving %s#%d to %s left result-read marks at %v, want %s", forkRepo, forkRow, parentRepo, keys, parentRepo)
	}
	if keys := resultReadMarkKeys(t, ctx, pool, number); !slices.Equal(keys, []string{parentRepo}) {
		t.Errorf("the move pass changed the marks of %s#%d to %v, want %s", parentRepo, number, keys, parentRepo)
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
