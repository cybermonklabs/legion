package delivery

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const windowSlowRead = 25 * time.Second

var windowCodeOwnersRule = codeOwnersRule(map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true})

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

type windowPerHeadCI struct {
	clock *clocktest.Fake
	per   time.Duration
}

func (c windowPerHeadCI) Read(context.Context, string, string) (cievents.Head, error) {
	c.clock.Advance(c.per)
	return windowGreenRecord, nil
}

func TestTheLongestPassEndsBeforeTheNextIsDue(t *testing.T) {
	t.Parallel()
	const choosing = windowFileChooseTimeout - 100*time.Millisecond
	r, g := newSlowFilesReconcile(t, []string{"acme/widgets", "acme/other"}, 8, time.Second, 7, 8)
	clock := r.clock.(*clocktest.Fake)
	r.fileChoosing = func() { clock.Advance(choosing) }

	sweepCtx, stop := context.WithCancel(t.Context())
	held, release, swept := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var sweeping atomic.Bool
	var named atomic.Int32
	t.Cleanup(func() {
		stop()
		close(release)
		if sweeping.Load() {
			<-swept
		}
	})
	g.mu.Lock()
	g.beforeSlot = func(ctx context.Context, bulk bool) {
		var cut bool
		if err := r.pool.QueryRow(t.Context(), `select exists (select from merge_window_reconcile_attempts where repo = 'acme/other')`).Scan(&cut); err != nil {
			t.Error(err)
		}
		if !bulk || !cut || ctx.Err() != nil {
			return
		}
		if sweeping.CompareAndSwap(false, true) {
			r.WithGitHubReadiness([]string{"acme/widgets"})
			go func() {
				defer close(swept)
				_ = r.sweepGitHubReadiness(sweepCtx)
			}()
			select {
			case <-held:
			case <-swept:
				t.Error("the readiness sweep ended before it held the bulk slot")
			}
		}
		select {
		case <-held:
			clock.Advance(windowPassTimeout)
		default:
		}
	}
	g.slowQuery = func(_, query string) {
		switch {
		case strings.Contains(query, "files(first:"):
			named.Add(1)
			clock.Advance(windowFileNamesTimeout)
		case sweeping.Load():
			close(held)
			<-release
		}
	}
	g.mu.Unlock()

	begin := clock.Now()
	err := r.Pass(t.Context())
	took := clock.Now().Sub(begin)
	if err == nil || !strings.Contains(err.Error(), "merge window acme/other: queue") {
		t.Fatalf("the pass answered %v; want acme/other's read cut while the readiness sweep held the bulk slot", err)
	}
	if named.Load() != 1 {
		t.Fatalf("GitHub was asked for names of changed files %d times while the readiness sweep held the bulk slot, want once", named.Load())
	}
	if want := windowPassTimeout + choosing + windowFileReadsLeast; took != want {
		t.Fatalf("a pass that used all of its bounds took %s, want %s", took, want)
	}
	if took >= WindowReconcileInterval {
		t.Fatalf("a pass that used all of its bounds took %s; want it to end before the next is due after %s", took, WindowReconcileInterval)
	}
	requireSlowFilesRead(t, r, "the longest pass", "acme/widgets", nil, []int{7, 8})
	var failed []int
	if err := r.pool.QueryRow(t.Context(), `select coalesce(array_agg(number order by number), '{}') from merge_window_file_failures where repo = 'acme/widgets'`).Scan(&failed); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(failed, []int{7}) {
		t.Fatalf("the failed reads recorded are %v; want #7's, cut by its own bound, and not #8's, cut by the end of the pass", failed)
	}
}

func TestEachRepositoryTakesItsTurnAtTheHeadOfAPass(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true}, "acme/widgets", "acme/other")
	onInstallationTwo(t, r, fake)
	clock := r.clock.(*clocktest.Fake)
	fake.mu.Lock()
	fake.beforeQueueOf = func(ctx context.Context, repo string) {
		if repo == "acme/widgets" {
			clock.Advance(windowPassTimeout)
			<-ctx.Done()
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

type windowSlowCI struct{ clock *clocktest.Fake }

func (c windowSlowCI) Read(_ context.Context, repo, _ string) (cievents.Head, error) {
	if repo == "acme/widgets" {
		c.clock.Advance(237 * time.Second)
	} else {
		c.clock.Advance(5 * time.Second)
	}
	return windowGreenRecord, nil
}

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
	fake.beforeQueueOf = func(context.Context, string) { clock.Advance(200 * time.Second) }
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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
