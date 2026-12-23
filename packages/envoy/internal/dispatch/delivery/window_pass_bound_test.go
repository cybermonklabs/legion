package delivery

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Each file's confirming GitHub read costs 25 seconds on the fake clock, below windowFileReadTimeout.
const windowSlowRead = 25 * time.Second

// windowCodeOwnersRule is a base rule that requires one approval and a code owner's review.
var windowCodeOwnersRule = codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})

// windowReviewsRead reports, for each of repos, whether a complete read of this release recorded
// its review rules (merge_window_repositories.reviews_read), false for one with no complete read.
func windowReviewsRead(t *testing.T, r *WindowReconcile, repos ...string) map[string]bool {
	t.Helper()
	read := map[string]bool{}
	for _, repo := range repos {
		read[repo] = false
	}
	rows, err := r.pool.Query(t.Context(), `select repo, reviews_read from merge_window_repositories where repo = any($1)`, repos)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var repo string
		var reviews bool
		if err := rows.Scan(&repo, &reviews); err != nil {
			t.Fatal(err)
		}
		read[repo] = reviews
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return read
}

// windowFilesRead is, by "owner/repo#number", the open pull requests of repos whose changed files a
// read recorded at their head row's head and base, with the reason it left them unread, "" for a
// list it read.
func windowFilesRead(t *testing.T, r *WindowReconcile, repos ...string) map[string]string {
	t.Helper()
	rows, err := r.pool.Query(t.Context(), `
		select f.repo, f.number, f.unread from pull_request_window_files f
		join pull_request_heads h on lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open'
			and h.head_sha = f.head_sha and h.base_ref = f.base_ref
		where f.repo = any($1)`, repos)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	read := map[string]string{}
	for rows.Next() {
		var repo, unread string
		var number int
		if err := rows.Scan(&repo, &number, &unread); err != nil {
			t.Fatal(err)
		}
		read[fmt.Sprintf("%s#%d", repo, number)] = unread
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return read
}

// Each repository has six pull requests whose file reads exceed the time one pass leaves them.
// Every pass must record both repositories' reads, since the file reads come after them; the file
// reads must give each repository its turn, and later passes must retain each completed head's
// files rather than list them again.
func TestAPassWhoseFilesOutlastItsDeadlineRecordsEveryRepositoryAndResumesTheFiles(t *testing.T) {
	t.Parallel()
	repos := []string{"acme/widgets", "acme/other"}
	r, g := newSlowFilesReconcile(t, repos, 12, 0)
	clock := r.clock.(*clocktest.Fake)
	g.mu.Lock()
	g.slow = func() { clock.Advance(windowSlowRead) }
	g.mu.Unlock()

	completed := map[string]int{}
	for pass := 1; ; pass++ {
		if err := r.Pass(t.Context()); err != nil {
			t.Fatalf("pass %d failed: %v; want every repository's read complete, the file backlog cut short by the pass's end alone", pass, err)
		}
		if read := windowReviewsRead(t, r, repos...); !read["acme/widgets"] || !read["acme/other"] {
			t.Fatalf("after pass %d reviews_read = %v; want both repositories read", pass, read)
		}
		g.mu.Lock()
		for key, count := range completed {
			if g.listed[key] != count {
				t.Errorf("pass %d re-read the completed file list of %s", pass, key)
			}
		}
		files := windowFilesRead(t, r, repos...)
		for key := range files {
			completed[key] = g.listed[key]
		}
		g.mu.Unlock()
		count := 0
		for key := range files {
			if strings.HasPrefix(key, "acme/other#") {
				count++
			}
		}
		if pass == 2 && count < 3 {
			t.Fatalf("after two passes only %d files of acme/other are recorded; want its turn", count)
		}
		if len(files) == 12 {
			break
		}
		if pass == 4 {
			t.Fatalf("after four passes %d of the twelve file lists are recorded, %d of them acme/other's; want all twelve", len(files), count)
		}
	}
	for _, repo := range repos {
		s, err := windowAttributor().LoadWindowSnapshot(t.Context(), r.pool, repo, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range s.PullRequests {
			requireOwners(t, repo+" after the passes", p, mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}, sjawharOwns("skills/x/SKILL.md"), false)
		}
	}
}

// newSlowFilesReconcile is the reconcile of repos with #7 to #last open on main in each, the base's
// rules requiring a code owner's review: #7 and each pull request not in slow list one owned file
// at once, and each of slow lists 30 pages, the owned file on the last, each page taking page on
// the reconcile's clock.
func newSlowFilesReconcile(t *testing.T, repos []string, last int, page time.Duration, slow ...int) (*WindowReconcile, *codeOwnersGitHub) {
	t.Helper()
	g := &codeOwnersGitHub{rules: []any{windowCodeOwnersRule}, codeOwners: map[string]string{".github/CODEOWNERS": "skills/ @sjawhar\n"},
		files: map[int][]any{}, paged: map[int][]any{}}
	r := newCodeOwnersReconcileOf(t, g, repos...)
	clock := r.clock.(*clocktest.Fake)
	g.mu.Lock()
	defer g.mu.Unlock()
	for n := 9; n <= last; n++ {
		for _, repo := range repos {
			seedWindowHead(t, t.Context(), r.pool, repo, n, "main")
		}
		g.pulls = append(g.pulls, windowTestPull(n, "main"))
	}
	for n := 7; n <= last; n++ {
		g.files[n] = []any{file("skills/x/SKILL.md", "")}
	}
	for _, n := range slow {
		g.paged[n] = append(manyFiles(2969), file("skills/x/SKILL.md", ""))
	}
	g.slowFiles = func(number int) {
		if slices.Contains(slow, number) {
			clock.Advance(page)
		}
	}
	return r, g
}

// requireSlowFilesRead fails t unless repo has a complete read and its window's snapshot holds the
// owned file's owners for each pull request of read and none for each of unread.
func requireSlowFilesRead(t *testing.T, r *WindowReconcile, step, repo string, read, unread []int) {
	t.Helper()
	if complete := windowReviewsRead(t, r, repo); !complete[repo] {
		t.Fatalf("%s: %s has no complete read; want one", step, repo)
	}
	s, err := windowAttributor().LoadWindowSnapshot(t.Context(), r.pool, repo, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	pulls := map[int]mergewindow.PullRequest{}
	for _, p := range s.PullRequests {
		pulls[p.Number] = p
	}
	owned := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	for _, n := range read {
		requireOwners(t, fmt.Sprintf("%s: %s#%d, read", step, repo, n), pulls[n], owned, sjawharOwns("skills/x/SKILL.md"), false)
	}
	for _, n := range unread {
		requireOwners(t, fmt.Sprintf("%s: %s#%d, left unread", step, repo, n), pulls[n], owned, nil, true)
	}
}

// One pull request whose changed files GitHub lists too slowly to read leaves only itself unread,
// never a partial list read as whole: the pass reads the files of the pull request after it, and
// the repository's read is complete. #8's 30 pages take ten seconds each on the reconcile's clock,
// five minutes in all, longer than the pass, and its owned file is on the last page; #7's and #9's
// lists answer at once. Fails at the commit before this change: the pass's deadline in #8's list
// ends the repository's read, so #9's owners stay unread and no complete read is recorded.
func TestASlowFileListLeavesOnlyItsPullRequestUnread(t *testing.T) {
	t.Parallel()
	r, g := newSlowFilesReconcile(t, []string{"acme/widgets"}, 9, 10*time.Second, 8)
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the pass failed: %v; want it to read every repository, with #8's files cut short", err)
	}
	requireSlowFilesRead(t, r, "the pass", "acme/widgets", []int{7, 9}, []int{8})
	g.mu.Lock()
	pages := g.fileReads[8]
	g.mu.Unlock()
	if pages >= 30 {
		t.Fatalf("#8's list was read for %d pages; want it cut short of its 30", pages)
	}
}

// A backlog of slow file lists longer than the pass leaves every repository's read complete in
// that pass: the file reads come after every repository's read and take what time is left, so the
// pass's end cuts them short, which is no failure of the pass. Both repositories list #7 at once,
// #8 to #15 as 30 pages of eight seconds each, and #16 at once. The first pass reads acme/widgets'
// #7, cuts #8 to #14 at windowFileReadTimeout (32 s each, the page that crosses it included) and #15
// at the pass's end, and reaches neither #16 nor acme/other's files; the second gives acme/other's
// files the first turn and lists acme/widgets' #7 no more. Fails at the commit before this change:
// the pass's deadline in acme/widgets' file lists ends that repository's read, and acme/other's is
// not started.
func TestAFileBacklogLeavesEveryRepositorysReadComplete(t *testing.T) {
	t.Parallel()
	repos := []string{"acme/widgets", "acme/other"}
	r, g := newSlowFilesReconcile(t, repos, 16, 8*time.Second, 8, 9, 10, 11, 12, 13, 14, 15)
	unread := []int{8, 9, 10, 11, 12, 13, 14, 15, 16}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the first pass failed: %v; want both repositories read, the file backlog cut short by the pass's end alone", err)
	}
	requireSlowFilesRead(t, r, "the first pass", "acme/widgets", []int{7}, unread)
	requireSlowFilesRead(t, r, "the first pass", "acme/other", nil, append([]int{7}, unread...))
	g.mu.Lock()
	unreached := g.fileReads[16]
	g.mu.Unlock()
	if unreached != 0 {
		t.Fatalf("#16's files were listed %d times in the first pass; want none, the pass ended before it", unreached)
	}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the second pass failed: %v; want both repositories read", err)
	}
	requireSlowFilesRead(t, r, "the second pass", "acme/other", []int{7}, unread)
	requireSlowFilesRead(t, r, "the second pass", "acme/widgets", []int{7}, unread)
	g.mu.Lock()
	widgets7 := g.listed["acme/widgets#7"]
	g.mu.Unlock()
	if widgets7 != 1 {
		t.Fatalf("acme/widgets' #7 was listed %d times over two passes; want once, at its head", widgets7)
	}
}

// A pull request whose own read fails, here cut short by its own bound, goes behind every pull
// request of its part (passFileHeads) whose read never failed at its head, so lists GitHub never
// answers within the bound cannot hold the front of every pass; a list the end of the file reads
// cut keeps its place. Every pull request here is approved with its checks passed, so all are one
// part. The repository's read takes 9 s, a second for each pull request's checks. #7 to #14 list
// 30 pages of five seconds each, longer than windowFileReadTimeout, and the first pass spends its
// four minutes on them: #7 to #13 each meet their own bound at 30 s, and the end of the reads cuts
// #14. #15 lists at once and is not reached. Fails where a failed read keeps its place in number
// order: the second pass tries #7 to #14 again first, and #15 stays unread.
func TestACutFileReadGoesBehindThePullRequestsNotYetTried(t *testing.T) {
	t.Parallel()
	r, g := newSlowFilesReconcile(t, []string{"acme/widgets"}, 15, 5*time.Second, 7, 8, 9, 10, 11, 12, 13, 14)
	r.ci = windowPerHeadCI{clock: r.clock.(*clocktest.Fake), per: time.Second}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the first pass failed: %v; want the repository read, its file reads cut short", err)
	}
	requireSlowFilesRead(t, r, "the first pass", "acme/widgets", nil, []int{7, 8, 9, 10, 11, 12, 13, 14, 15})
	g.mu.Lock()
	reached := g.fileReads[15]
	g.mu.Unlock()
	if reached != 0 {
		t.Fatalf("#15's files were listed %d times in the first pass; want none, the eight slow lists took the pass", reached)
	}
	var failed []int
	if err := r.pool.QueryRow(t.Context(), `select coalesce(array_agg(number order by number), '{}') from merge_window_file_failures where repo = 'acme/widgets'`).Scan(&failed); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(failed, []int{7, 8, 9, 10, 11, 12, 13}) {
		t.Fatalf("after the first pass the failed reads recorded are %v; want #7 to #13, which met their own bound, and not #14, which the end of the reads cut", failed)
	}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the second pass failed: %v", err)
	}
	requireSlowFilesRead(t, r, "the second pass", "acme/widgets", []int{15}, []int{7, 8, 9, 10, 11, 12, 13, 14})
}

// A pull request whose readiness answers its code owners unread has its changed files read before
// those whose owners decide nothing yet, of its own repository and of each the pass reads before
// it, so a backlog of other lists cannot keep its readiness unread. #7 to #15 are approved in each
// repository. #7 to #14 failed their required check, which decides their readiness whatever their
// owners, and each lists 30 pages of five seconds, so acme/widgets' eight, whose turn comes first,
// take the pass's four minutes; the waiting repository's #15 passed its checks and changes no owned
// file, and any other #15 failed them. Fails where the pass reads in number order alone, or one
// repository's lists only after the whole of another's: the end of the reads comes before the
// waiting #15, whose code owners stay unread.
func TestAnApprovedPullRequestWithNoOwnedFileIsJudgedAheadOfTheBacklog(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, waiting string
		repos         []string
	}{
		{"behind its own repository's backlog", "acme/widgets", []string{"acme/widgets"}},
		{"behind an earlier repository's backlog", "acme/other", []string{"acme/widgets", "acme/other"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, g := newSlowFilesReconcile(t, c.repos, 15, 5*time.Second, 7, 8, 9, 10, 11, 12, 13, 14)
			seed := cieventstest.New(t, r.pool)
			for i, repo := range c.repos {
				for n := 7; n <= 15; n++ {
					sha := fmt.Sprintf("head-%d", n)
					id := int64(100*i+n) * 10
					run := cieventstest.Run{Repo: repo, SHA: sha, Name: "ci-ok", ID: id, SuiteID: id,
						Conclusion: "failure", StartedAt: windowRunStart}
					if repo == c.waiting && n == 15 {
						run.Conclusion = "success"
						seed.Head(run, cieventstest.Run{Repo: repo, SHA: sha, Name: "CodeQL", ID: id + 2, SuiteID: id + 2,
							Conclusion: "success", StartedAt: windowRunStart})
					} else {
						seed.Head(run)
					}
				}
			}
			cieventstest.ServeForTest(t, r.pool)
			r.ci = cievents.StoreReader{Queryer: r.pool}
			g.mu.Lock()
			g.files[15] = []any{file("README.md", "")}
			g.mu.Unlock()
			if err := r.Pass(t.Context()); err != nil {
				t.Fatalf("the pass failed: %v", err)
			}
			s, err := windowAttributor().LoadWindowSnapshot(t.Context(), r.pool, c.waiting, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 15 })
			if i < 0 {
				t.Fatalf("the snapshot of %s holds no #15", c.waiting)
			}
			p := s.PullRequests[i]
			requireOwners(t, c.waiting+"#15 after the pass", p, mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}, nil, false)
			if ready := mergewindow.Ready(p, s.RequiredChecks, s.ApprovalCheck); !ready.Ready || ready.Unread != "" {
				t.Fatalf("%s#15 is %+v after the pass; want it ready, approved with no owned file changed", c.waiting, ready)
			}
		})
	}
}

// The file reads have time of their own, which the repositories' reads cannot use up: when the
// pass's deadline cuts a later repository's read, the pull requests of the repository read
// completely before it still get their changed files read in that pass. This is production's shape
// on 2026-12-20 from 12:24Z to 12:59Z, eight passes in eight: the first repository completed, and the
// deadline cut the second at "open pull requests". Here acme/other's open pull request list takes the
// whole pass on the reconcile's clock. Fails where the file reads run only inside the pass's deadline:
// they never start, and acme/widgets' two lists stay unread.
func TestTheFileReadsHaveTimeOfTheirOwnWhenTheDeadlineCutsALaterRepository(t *testing.T) {
	t.Parallel()
	repos := []string{"acme/widgets", "acme/other"}
	r, g := newSlowFilesReconcile(t, repos, 8, 0)
	clock := r.clock.(*clocktest.Fake)
	g.mu.Lock()
	g.slowQuery = func(repo, query string) {
		if repo == "acme/other" && strings.Contains(query, "pullRequests(states:OPEN") {
			clock.Advance(windowPassTimeout)
		}
	}
	g.mu.Unlock()
	err := r.Pass(t.Context())
	if err == nil || !strings.Contains(err.Error(), "merge window acme/other: open pull requests") {
		t.Fatalf("the pass answered %v; want acme/other's read cut at its open pull requests, as in production", err)
	}
	if read := windowReviewsRead(t, r, repos...); !read["acme/widgets"] || read["acme/other"] {
		t.Fatalf("reviews_read = %v; want acme/widgets read and acme/other cut by the deadline", read)
	}
	requireSlowFilesRead(t, r, "the pass whose deadline cut acme/other", "acme/widgets", []int{7, 8}, nil)
}

// A rate limit at a file read ends that repository's file reads and is a failure of the pass,
// named for the repository's changed files, while every repository's read is still recorded and the
// list read before it is kept. #8's list is answered with GitHub's exhausted rate limit, which is
// not #8's own failure, so #8 keeps its place: no failed read is recorded for it.
func TestARateLimitAtAFileReadIsAFailureOfThePassAlone(t *testing.T) {
	t.Parallel()
	repos := []string{"acme/widgets", "acme/other"}
	r, g := newSlowFilesReconcile(t, repos, 9, 0)
	g.mu.Lock()
	g.filesLimited = map[int]bool{8: true}
	g.mu.Unlock()
	err := r.Pass(t.Context())
	if err == nil || !strings.Contains(err.Error(), "merge window acme/widgets: changed files: ") {
		t.Fatalf("the pass whose file read met a rate limit answered %v; want a failure of acme/widgets' changed files", err)
	}
	requireSlowFilesRead(t, r, "the rate-limited pass", "acme/widgets", []int{7}, []int{8, 9})
	if complete := windowReviewsRead(t, r, "acme/other"); !complete["acme/other"] {
		t.Fatal("after the rate-limited pass acme/other has no complete read; want one, since file reads come after every repository's read")
	}
	var failures int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from merge_window_file_failures where repo = 'acme/widgets' and number = 8`).Scan(&failures); err != nil || failures != 0 {
		t.Fatalf("after the rate-limited pass acme/widgets#8 has %d failed reads recorded (%v); want none, a rate limit is not its own failure", failures, err)
	}
}

// A list that fits its own bound, cut by the end of the file reads, keeps its place: the next pass
// reads it, even after another pull request's push. The repository's read takes 35 s of each pass on
// the reconcile's clock, 5 s for each of seven pull requests' checks. #7 to #12 list 30 pages of five
// seconds, so each meets its own bound at 30 s; #13 lists 30 pages of 0.9 s, 27 s, and the pass's end
// at 240 s cuts it 25 s in. Then #7 is pushed, which gives it a head with no failed read. The second
// pass reads #7 (cut again by its bound) and then #13, which completes at 92 s. Fails where a read
// records its attempt before it starts: #13 goes behind #8 to #12, and the pass's end cuts it again.
func TestAListTheEndOfTheReadsCutKeepsItsPlaceAfterAnotherPush(t *testing.T) {
	t.Parallel()
	r, g := newSlowFilesReconcile(t, []string{"acme/widgets"}, 13, 0, 7, 8, 9, 10, 11, 12, 13)
	clock := r.clock.(*clocktest.Fake)
	r.ci = windowPerHeadCI{clock: clock, per: 5 * time.Second}
	g.mu.Lock()
	g.slowFiles = func(number int) {
		switch number {
		case 7, 8, 9, 10, 11, 12:
			clock.Advance(5 * time.Second)
		case 13:
			clock.Advance(900 * time.Millisecond)
		}
	}
	g.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the first pass failed: %v", err)
	}
	requireSlowFilesRead(t, r, "the first pass", "acme/widgets", nil, []int{7, 8, 9, 10, 11, 12, 13})
	g.mu.Lock()
	g.pulls[0]["headRefOid"] = "head-7b"
	g.mu.Unlock()
	if err := UpsertPullRequestHead(t.Context(), r.pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 7, HeadSHA: "head-7b", HeadRef: "branch-7", BaseRef: "main", State: "open"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the second pass failed: %v", err)
	}
	requireSlowFilesRead(t, r, "the second pass, after #7's push", "acme/widgets", []int{13}, []int{7, 8, 9, 10, 11, 12})
}

// When the repository reads fill the pass, the file reads have only their least time
// (windowFileReadsLeast), and a list that needs longer than that must still not hold the front of
// every pass: its own bound, below that least time, cuts it first, so its failed read is recorded
// and the list behind it is read. The repository's read takes 238 s, 119 s for each of two pull
// requests' checks; #7 lists 30 pages of 1.7 s, 51 s, and #8 lists at once. Review11175Final found
// it at 768c5d05: with a bound above the least time, the end of the file reads cuts #7 in every
// pass, records nothing, and #8 is never read.
func TestAListLongerThanTheLeastFileTimeLetsTheNextBeRead(t *testing.T) {
	t.Parallel()
	r, g := newSlowFilesReconcile(t, []string{"acme/widgets"}, 8, 0, 7)
	clock := r.clock.(*clocktest.Fake)
	r.ci = windowPerHeadCI{clock: clock, per: 119 * time.Second}
	g.mu.Lock()
	g.slowFiles = func(number int) {
		if number == 7 {
			clock.Advance(1700 * time.Millisecond)
		}
	}
	g.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the pass failed: %v", err)
	}
	requireSlowFilesRead(t, r, "the pass whose repository read took 238 s", "acme/widgets", []int{8}, []int{7})
	var failed []int
	if err := r.pool.QueryRow(t.Context(), `select coalesce(array_agg(number order by number), '{}') from merge_window_file_failures where repo = 'acme/widgets'`).Scan(&failed); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(failed, []int{7}) {
		t.Fatalf("the failed reads recorded are %v; want #7's, cut by its own bound", failed)
	}
}

// The order TestAListLongerThanTheLeastFileTimeLetsTheNextBeRead rests on: one file read's own bound
// is below the file reads' least time, so the first read of every pass meets its own bound before
// their end. And a pass at its longest, its repository reads, its choosing and its file reads,
// leaves at least 15 s before the next pass is due, what #11175 left, so a pass that starts a little
// late still ends before the next begins.
func TestAFileReadsBoundIsBelowTheFileReadsLeastTime(t *testing.T) {
	t.Parallel()
	if windowFileReadTimeout >= windowFileReadsLeast {
		t.Fatalf("windowFileReadTimeout %s is not below windowFileReadsLeast %s: a list that never fits would hold the front of every pass", windowFileReadTimeout, windowFileReadsLeast)
	}
	if windowPassMargin < 15*time.Second {
		t.Fatalf("a pass takes %s at its longest (windowPassMost), which leaves %s before the next pass is due %s after the last; want at least 15s",
			windowPassMost, windowPassMargin, WindowReconcileInterval)
	}
}

// windowPerHeadCI answers every head green and moves the reconcile's clock by per on each read,
// so a repository's read takes per for each open pull request whose checks it reads.
type windowPerHeadCI struct {
	clock *clocktest.Fake
	per   time.Duration
}

func (c windowPerHeadCI) Read(context.Context, string, string) (cievents.Head, error) {
	c.clock.Advance(c.per)
	return windowGreenRecord, nil
}

// Review11175Final's control: two repositories that require a code owner's review, three open pull
// requests each, every file list answered at once; only the time of the repository reads changes
// between the rows. Where the two reads fill the whole pass, the file reads still record lists
// within four passes. Fails at 45f7fb01, where the file reads run only inside the pass's deadline
// (run 20261220T130629Z-45f7fb01c2a1-d044), and passes on main's code.
func TestFileReadsRecordListsWhenTheRepositoryReadsFillThePass(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		per  time.Duration
	}{
		{"repository reads leave a minute", 30 * time.Second},
		{"repository reads fill the pass", 45 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			repos := []string{"acme/widgets", "acme/other"}
			r, _ := newSlowFilesReconcile(t, repos, 9, 0)
			r.ci = windowPerHeadCI{clock: r.clock.(*clocktest.Fake), per: row.per}
			for pass := 1; pass <= 4; pass++ {
				err := r.Pass(t.Context())
				t.Logf("pass %d: error %v; complete reads %v; file lists recorded %v", pass, err, windowReviewsRead(t, r, repos...), windowFilesRead(t, r, repos...))
			}
			if files := windowFilesRead(t, r, repos...); len(files) == 0 {
				t.Fatalf("after four passes no pull request's file list is recorded in either repository; complete reads %v", windowReviewsRead(t, r, repos...))
			}
		})
	}
}

// A repository whose read always exhausts the deadline must not starve another, even when the
// next pass is run by a new replica taking the same lease. The attempt record, not process-local
// state or a successful read of the first repository, orders the second pass. A repository the
// deadline left unstarted is a named failure of the pass, never a silent success.
func TestEachRepositoryTakesItsTurnAtTheHeadOfAPass(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true}, "acme/widgets", "acme/other")
	onInstallationTwo(t, r, fake)
	clock := r.clock.(*clocktest.Fake)
	fake.mu.Lock()
	fake.beforeQueueOf = func(repo string) {
		if repo == "acme/widgets" {
			clock.Advance(windowPassTimeout)
		}
	}
	fake.mu.Unlock()
	replica := NewWindowReconcile(r.pool, r.github, r.ci, r.repos, nil)
	replica.clock = r.clock
	leasesA, leasesB := storetest.Leases(t, r.pool), storetest.Leases(t, r.pool)
	for i, instance := range []*WindowReconcile{r, replica} {
		leases := leasesA
		if i == 1 {
			leases = leasesB
		}
		var passErr error
		if !duty.Exclusive(t.Context(), instance.logger, leases, windowReconcileLease, time.Time{}, 0, func(ctx context.Context) {
			passErr = instance.Pass(ctx)
		}) {
			t.Fatalf("replica %d did not take the lease", i+1)
		}
		err := ""
		if passErr != nil {
			err = passErr.Error()
		}
		widgets := strings.Contains(err, "merge window acme/widgets: ") && strings.Contains(err, "queue") && strings.Contains(err, "POST /graphql")
		otherSkipped := strings.Contains(err, "merge window acme/other: not started")
		if want := i == 0; !widgets || otherSkipped != want || (!want && strings.Contains(err, "acme/other")) {
			t.Fatalf("pass %d = %v; want the deadline at acme/widgets' queue POST /graphql, and acme/other not started %t", i+1, passErr, want)
		}
	}
	if read := windowReviewsRead(t, r, "acme/widgets", "acme/other"); read["acme/widgets"] || !read["acme/other"] {
		t.Fatalf("after two passes the complete reads are %v; want acme/other's recorded and acme/widgets' none", read)
	}
}

// windowSlowCI answers every head green and moves the clock by 237 seconds on each read of an
// acme/widgets head, and by 5 seconds on each read of another repository's.
type windowSlowCI struct{ clock *clocktest.Fake }

func (c windowSlowCI) Read(_ context.Context, repo, _ string) (cievents.Head, error) {
	if repo == "acme/widgets" {
		c.clock.Advance(237 * time.Second)
	} else {
		c.clock.Advance(5 * time.Second)
	}
	return windowGreenRecord, nil
}

// A repository entered with only seconds left must lead the next pass, even if the first
// repository completed. A new reconcile instance shares only the database and its lease.
func TestRepositoryStartedAtDeadlineGetsFirstTurnAfterHandoff(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(windowTestStart)
	r, fake := newWindowTestReconcile(t, windowSlowCI{clock}, "acme/widgets", "acme/other")
	r.clock = clock
	onInstallationTwo(t, r, fake)
	for pass := 1; pass <= 2; pass++ {
		_ = r.Pass(t.Context())
		if pass == 1 {
			var started bool
			var first *time.Time
			if err := r.pool.QueryRow(t.Context(), `select attempted_at is not null, first_at from merge_window_reconcile_attempts where repo = 'acme/other'`).Scan(&started, &first); err != nil {
				t.Fatalf("acme/other's attempt after pass 1: %v; want it started", err)
			}
			if read := windowReviewsRead(t, r, "acme/widgets", "acme/other"); !started || first != nil || !read["acme/widgets"] || read["acme/other"] {
				t.Fatalf("after pass 1 acme/other started %t with first turn %v, complete reads %v; want acme/widgets read and acme/other started, unread, with no first turn", started, first, read)
			}
			next := NewWindowReconcile(r.pool, r.github, r.ci, r.repos, nil)
			next.clock = clock
			r = next
		}
	}
	if read := windowReviewsRead(t, r, "acme/widgets", "acme/other"); !read["acme/other"] {
		t.Fatalf("after two passes, reviews_read = %v; acme/other must finish when it takes the first turn", read)
	}
}

// A repository whose repair batch takes the repair's whole minute must not keep another
// repository's stale head from its turn: the next repair sends first the batch whose head it
// selected first, the one nobody tried since.
func TestARepairThatTakesItsMinuteLeavesTheOtherRepositoryItsTurn(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true}, "acme/widgets", "acme/other")
	onInstallationTwo(t, r, fake)
	clock := r.clock.(*clocktest.Fake)
	for _, repo := range []string{"acme/widgets", "acme/other"} {
		if _, err := r.pool.Exec(t.Context(), `insert into pull_request_window_facts (repo, number, head_sha) values ($1, 7, 'head-7')
			on conflict (repo, number) do update set head_sha = excluded.head_sha`, repo); err != nil {
			t.Fatal(err)
		}
	}
	r.WithMergeableReadSince(time.Now().Add(time.Hour), time.Minute)
	fake.mu.Lock()
	fake.beforeDirectOf = func(repo string) {
		if repo == "acme/other" {
			clock.Advance(time.Minute)
		}
	}
	fake.mu.Unlock()
	for range 2 {
		ctx, cancel := r.clock.WithTimeout(t.Context(), time.Minute)
		_ = r.readStaleMergeability(ctx, &windowPassCost{})
		cancel()
	}
	var attempted bool
	if err := r.pool.QueryRow(t.Context(), `select exists (select from merge_window_mergeable_attempts where repo = 'acme/widgets' and number = 7)`).Scan(&attempted); err != nil {
		t.Fatal(err)
	}
	if !attempted {
		t.Fatal("after two repairs acme/widgets' stale head was never attempted; want its turn after acme/other's slow batch")
	}
}

// A slow mergeability repair must not take the time a repository needs: a repository whose read
// takes 3m20s, inside the four-minute pass alone, completes though the repair would take its
// whole minute and more.
func TestMergeabilityRepairLeavesTimeForTheRepository(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	clock := r.clock.(*clocktest.Fake)
	if _, err := r.pool.Exec(t.Context(), `insert into pull_request_window_facts (repo, number, head_sha) values ('acme/widgets', 7, 'head-7') on conflict do nothing`); err != nil {
		t.Fatal(err)
	}
	r.WithMergeableReadSince(time.Now().Add(time.Hour), time.Minute)
	entered := make(chan struct{})
	fake.mu.Lock()
	fake.beforeDirectContext = func(ctx context.Context) {
		timer := clock.NewTimer(239 * time.Second)
		defer timer.Stop()
		close(entered)
		select {
		case <-timer.C():
		case <-ctx.Done():
		}
	}
	fake.beforeQueueOf = func(string) { clock.Advance(200 * time.Second) }
	fake.mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- r.Pass(t.Context()) }()
	testwait.Receive(t, "mergeability query", entered)
	armed := clock.Armed()
	if len(armed) == 0 {
		t.Fatal("no deadline or GitHub timer armed")
	}
	clock.Set(armed[0])
	_ = testwait.Receive(t, "bounded reconcile", done)
	if read := windowReviewsRead(t, r, "acme/widgets"); !read["acme/widgets"] {
		t.Fatalf("slow mergeability query left repository unread: %v", read)
	}
}

// Missing aliases do not advance mergeability freshness. They must not monopolize the batch and
// keep a later stale head from ever being attempted.
func TestMissingMergeabilityAliasesDoNotStarveLaterHeads(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	for n := 1; n <= windowMergeableReads+1; n++ {
		seedWindowHead(t, t.Context(), r.pool, "acme/widgets", n, "main")
		if _, err := r.pool.Exec(t.Context(), `insert into pull_request_window_facts (repo, number, head_sha)
			values ('acme/widgets', $1, $2) on conflict (repo, number) do update set head_sha = excluded.head_sha`,
			n, fmt.Sprintf("head-%d", n)); err != nil {
			t.Fatal(err)
		}
	}
	r.WithMergeableReadSince(time.Now().Add(time.Hour), time.Minute)
	fake.mu.Lock()
	fake.omitDirect = map[int]bool{}
	for n := 1; n <= windowMergeableReads; n++ {
		fake.omitDirect[n] = true
	}
	fake.direct[windowMergeableReads+1] = windowTestPull(windowMergeableReads+1, "main")
	fake.mu.Unlock()
	for range 2 {
		if err := r.readStaleMergeability(t.Context(), &windowPassCost{}); err != nil {
			t.Fatal(err)
		}
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if count := fake.initialReads[windowMergeableReads+1]; count != 1 {
		t.Fatalf("later head attempted %d times; want once after the missing aliases", count)
	}
}

// The repair treats every spelling of a pull request's repository in its head rows alike, as
// main does and as the evaluator does. With a legacy second head row (acme/WIDGETS) beside the
// first, both at the facts' head: where the row a sort by spelling puts first (whichever that is
// under the database's collation) is closed, the other open row is read once and stamps the
// observation fresh; where both are open, both are read and the batch's one attempt record does
// not fail the repository's batch.
func TestARepairTreatsEverySpellingOfAPullRequestAlike(t *testing.T) {
	t.Parallel()
	for _, firstOpen := range []bool{false, true} {
		t.Run(fmt.Sprintf("first spelling open %t", firstOpen), func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			if _, err := r.pool.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state)
				values ('acme/WIDGETS', 7, 'head-7', 'branch-7', 'main', 'open')`); err != nil {
				t.Fatal(err)
			}
			wantReads := 2
			if !firstOpen {
				var first string
				if err := r.pool.QueryRow(ctx, `select repo from pull_request_heads where lower(repo) = 'acme/widgets' and number = 7 order by repo limit 1`).Scan(&first); err != nil {
					t.Fatal(err)
				}
				if _, err := r.pool.Exec(ctx, `update pull_request_heads set state = 'closed' where repo = $1 and number = 7`, first); err != nil {
					t.Fatal(err)
				}
				wantReads = 1
			}
			if _, err := r.pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha) values ('acme/widgets', 7, 'head-7')
				on conflict (repo, number) do update set head_sha = excluded.head_sha`); err != nil {
				t.Fatal(err)
			}
			r.WithMergeableReadSince(time.Now().Add(time.Hour), time.Minute)
			fake.mu.Lock()
			fake.direct[7] = windowTestPull(7, "main")
			fake.mu.Unlock()
			if err := r.readStaleMergeability(ctx, &windowPassCost{}); err != nil {
				t.Fatalf("the repair = %v; want no failure", err)
			}
			var stamped bool
			if err := r.pool.QueryRow(ctx, `select mergeable_read_at is not null from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&stamped); err != nil {
				t.Fatal(err)
			}
			fake.mu.Lock()
			reads := fake.initialReads[7]
			fake.mu.Unlock()
			if !stamped || reads != wantReads {
				t.Fatalf("the repair read #7 %d times and stamped it fresh %t; want %d reads, one per open spelling, and the stamp, as main does", reads, stamped, wantReads)
			}
		})
	}
}

// A repository whose attempt record cannot be written is still read and logs its outcome; the
// pass names the failed record, and the rotation of the other repositories goes on.
func TestAPassReadsARepositoryWhoseAttemptWriteFails(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true}, "acme/widgets", "acme/other")
	onInstallationTwo(t, r, fake)
	if _, err := r.pool.Exec(t.Context(), `
		create function refuse_other_attempt() returns trigger language plpgsql as $$
		begin
			if new.repo = 'acme/other' then raise exception 'attempt refused for the test'; end if;
			return new;
		end $$;
		create trigger refuse_other_attempt before insert or update on merge_window_reconcile_attempts
			for each row execute function refuse_other_attempt()`); err != nil {
		t.Fatal(err)
	}
	err := r.Pass(t.Context())
	if err == nil || !strings.Contains(err.Error(), "merge window acme/other: record attempt") {
		t.Fatalf("the pass = %v; want acme/other's attempt record named as failed", err)
	}
	if read := windowReviewsRead(t, r, "acme/widgets", "acme/other"); !read["acme/widgets"] || !read["acme/other"] {
		t.Fatalf("after a failed attempt record the complete reads are %v; want both repositories read", read)
	}
}
