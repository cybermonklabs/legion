package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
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

// serveForkOf makes the stand-in answer GET /repos/<fork> as GitHub answers a fork: its name, and
// parent naming the repository it was forked from, which the read of a fork's commit's pull
// requests and the move's guard read before they take a pull request of another repository as
// the parent's (parentRepositoryOf). It answers how many times the fork was read.
func serveForkOf(t *testing.T, fake *fakeGitHub, fork, parent string) *atomic.Int32 {
	t.Helper()
	reads := &atomic.Int32{}
	fake.handle("GET /repos/"+fork, func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		mustEncode(t, w, map[string]any{"full_name": fork, "fork": true, "parent": map[string]any{"full_name": parent}})
	})
	return reads
}

// A fork's commit read names its parent's pull request, whose head branch lives in the fork. Where
// the App is installed on no repository that covers the parent, no event of the parent reaches
// Dispatch, so the read-through stores the pull request under the parent's own repository, as
// GitHub names it, with read_via naming the fork it was learned through: the row's installation and
// the repository its attribution is held to. The attribution is the one the fork's own pull request
// would get (by its branch, against the fork). Where the App is installed on the parent, the
// parent's own events keep the row, and the read-through keys it under the fork, as before; a
// renamed repository, which GitHub answers under its new name for both the head and the base,
// names no parent and costs no installation lookup; and a pull request of another fork of the
// parent (a sibling) whose head branch lives in the fork is neither the fork's nor its parent's,
// since GitHub names another repository as the fork's parent: it is stored nowhere and costs no
// installation lookup.
//
// Mutants: keying every answer under the repository asked (a: the row is the fork's); no
// installation test (b: the row moves to the installed parent); a parent test of the base alone
// (c: the renamed repository's installation is looked up); a parent test that does not read the
// fork's parent (d: the sibling's pull request is stored under the sibling, read via the fork).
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
		// sibling names the repository GitHub answers as the base, another fork of the parent,
		// "" for the parent.
		sibling string
		wantKey string
		wantVia string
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
				pull["html_url"] = "https://github.com/" + tc.renamed + "/pull/22415"
				pull["head"].(map[string]any)["repo"] = map[string]any{"full_name": tc.renamed}
				pull["base"].(map[string]any)["repo"] = map[string]any{"full_name": tc.renamed}
			}
			if tc.sibling != "" {
				pull["html_url"] = "https://github.com/" + tc.sibling + "/pull/22415"
				pull["base"].(map[string]any)["repo"] = map[string]any{"full_name": tc.sibling}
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
// commit's repository, as GitHub's runs of the fork's commit name it, while Dispatch keeps the pull
// request under the parent (read_via the fork). So a change of the record at the commit
// (check_states_owe_commit, which the CI-lane intake calls) and the listener's settlement of the
// pull request mark the issue that holds the parent's pull request read through the record's
// repository; a record of another repository or commit, and a settlement of another number, mark
// nothing.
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
	if got := marks(oweCommit, "other/fork", sha); got != 0 {
		t.Errorf("a change of other/fork's record at %s marked %s %d times, want none: the row is read through %s", sha, issue, got, forkRepo)
	}
	if got := marks(oweCommit, forkRepo, "7171717171717171717171717171717171717171"); got != 0 {
		t.Errorf("a change of the fork's record at another commit marked %s %d times, want none", issue, got)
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

// storeParentRow writes the open pull request number of the parent read through the fork, at head,
// credited to issue by its branch, last read at readAt, through UpsertPullRequestHead, as the
// read-through leaves a parent's pull request.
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

// A row with a read_via, a parent's pull request, is no row of the head pass: the parent pull
// requests step reads it, with the fork's installation token and under its own caller kind, once
// its last read is a period old, and the head pass would read it under delivery_reconcile with
// the parent's own token, which no installation holds. The head pass leaves out such a row both
// unread and awaiting a new attribution rule, open and merged alike. Control: the same rows with
// no read_via are offered.
//
// Mutants: the unread arm reads no read_via (the unread parent row is offered); the rule arm
// reads none (the stamped parent row is offered).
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

// A failed installation lookup of a parent (a 500), or a failed read of the fork's parent (a 500),
// leaves only that answer unstored: the commit's other pull requests, the fork's own among them,
// are stored, and the read answers no error, so the results read that made it goes on. The next
// read of the commit asks again. A suspended installation, which GitHub lists and mints no token
// for, counts as not installed: the row is stored under the parent, read through the fork, as one
// on a repository the App was never installed on is.
//
// Mutants: a failed lookup fails the whole read (the fork's own row is not stored); a suspended
// installation counts as installed (the row is keyed under the fork); a failed read of the fork's
// parent keys the parent's pull request under the fork (the original defect, for that one pull
// request).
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
			own["base"].(map[string]any)["repo"] = map[string]any{"full_name": forkRepo}
			fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{parentPullJSON(60, "the work", "legion/"+issue, sha, "open"), own})
			})

			written, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, fake.newTestClient(), nil, forkRepo, sha, time.Now())
			if err != nil {
				t.Fatalf("the read-through answered %v; want no error: one answer's installation lookup is not the read's", err)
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

// A rate limit on a read the read-through makes to key a parent's pull request, the read of the
// fork's parent or the installation lookup of the parent, is the read's own failure, not the
// answer's: the read-through answers it as a rate limit githubapp.AsRateLimit names, with the
// rows attributed before it, so the results read that made it fails its claim rather than
// completing it (api's storeClaimed), and the next read asks GitHub again. The read stops at the
// limit, so it reads the fork's parent once, and nothing about the second parent's pull request.
// The fork's own pull request, named first, is stored.
//
// Mutant: readThroughRowKey skips the answer on a rate limit as on any other failure (the read
// answers no error, and goes on to the next answer).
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
			own["base"].(map[string]any)["repo"] = map[string]any{"full_name": forkRepo}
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

// A parent's pull request is the parent's: its maintainers edit its title and its body, while its
// head branch and its commits live in the fork, which only the fork's writers push to. So no source
// read from a parent's pull request's title or body credits its row (a GitHub issue the body cites,
// a body trailer, a mention): neither the read-through that learns it nor the timer's hourly read of
// it takes the issue a body citation names, and the row keeps the issue its branch names. The
// control is the fork's own pull request with the same title and body, which the citation credits.
//
// Mutants: the parent's attribution reads its title and body (the citation credits the cited issue);
// a cited issue is credited under another source (the control's source).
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
	own["base"].(map[string]any)["repo"] = map[string]any{"full_name": forkRepo}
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

// Once the App is installed on the parent, the parent's own `pull_request` events reach Dispatch and
// write its row as an event's copy (FromEvent): the row is no longer one no event reaches, so the
// event's write clears read_via, and the later reads take the row's own repository's token and hold
// its attribution to it, as the events do (a). A refresh that read the row through the fork before
// such an event and writes after it writes no read_via back and stamps nothing: the event overtook
// the fork its attribution was held to, so the write leaves the row unread, and the next pass reads
// it as the parent's (b).
//
// Mutants: an event's copy keeps read_via (a); a refresh writes the read_via it read (b, read_via
// back); the refresh's recheck reads no read_via (b, the row stamped read).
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

// A fork renamed after Dispatch learned a parent's pull request through it is still the repository
// the pull request's head lives in: GitHub answers the head under the fork's new name, while the
// row's read_via, and the repository its issue resolves to, keep the old one, which GitHub follows
// to the new. A pull request's head repository never changes, so the hourly read holds the head
// GitHub names to read_via, and the row keeps its issue.
//
// Mutant: the read compares the head GitHub names with read_via by name (the issue is cleared).
func TestARenamedForkKeepsItsParentPullRequestsIssue(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	const head = "7272727272727272727272727272727272727272"
	storeParentRow(t, ctx, pool, 72, head, issue, time.Now().Add(-2*time.Hour))
	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	renamed := parentPullJSON(72, "the work", "legion/"+issue, head, "open")
	renamed["head"].(map[string]any)["repo"] = map[string]any{"full_name": "acme/omp"}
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

// A parent's pull request and the fork's own pull request of the same number are two pull requests,
// and HeadsAttributedTo answers both, whatever head and times they share; where both merged at one
// moment, the fork's own ranks as the newer merge (merge_rank 1), so every read takes the same one
// as the issue's newest merged head, whichever of the two heads sorts first.
//
// Mutants: `distinct on` without the pull request's own repository (one head answers for the two);
// the merge rank without its tie-break by it (the parent's ranks first where its head sorts first).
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
		heads, err := NewAttributor().HeadsAttributedTo(ctx, pool, issue, HeadAnswers{})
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
