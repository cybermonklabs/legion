package mergewindow_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// shareRepos are the two repositories of one installation in these tests, in the order the
// evaluator serves them. o/q's heads start with a and o/r's with b, so a posted run names its
// repository.
var shareRepos = []string{"o/q", "o/r"}

// shareHead is the head of pull request n of repo.
func shareHead(repo string, n int) string {
	return fmt.Sprintf("%s%039x", map[string]string{"o/q": "a", "o/r": "b"}[repo], n)
}

// shareRepo is the repository of a posted run, read from its head.
func shareRepo(head string) string {
	if strings.HasPrefix(head, "a") {
		return "o/q"
	}
	return "o/r"
}

// sharePulls is counts[repo] pull requests of repo with no Dispatch issue, at the heads shareHead
// names. Pull requests of equal rank ask no conflict question of each other.
func sharePulls(repo string, counts map[string]int) []mergewindow.PullRequest {
	prs := make([]mergewindow.PullRequest, 0, counts[repo])
	for n := 1; n <= counts[repo]; n++ {
		prs = append(prs, pull(n, mergewindow.DeliveryRank{Known: true}, atHead(shareHead(repo, n))))
	}
	return prs
}

// inTurns is the heads of counts' pull requests in turns: each repository's first head, in the
// order of shareRepos, then each one's second, and so on, past a repository whose heads ran out.
func inTurns(counts map[string]int) []string {
	var heads []string
	for n := 1; ; n++ {
		took := false
		for _, repo := range shareRepos {
			if n <= counts[repo] {
				heads = append(heads, shareHead(repo, n))
				took = true
			}
		}
		if !took {
			return heads
		}
	}
}

// requireWrittenInOrder fails the test unless the harness's GitHub took exactly want's heads since
// w's last read, each by method, in want's order.
func requireWrittenInOrder(t *testing.T, w *writes, method string, want []string) {
	t.Helper()
	perRepository := func(heads []string) map[string]int {
		counts := map[string]int{}
		for _, head := range heads {
			counts[shareRepo(head)]++
		}
		return counts
	}
	var got []string
	for _, p := range w.since() {
		if p.Method != method {
			t.Fatalf("the pass wrote %s %s, want only %s writes", p.Method, p.Head, method)
		}
		got = append(got, p.Head)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the pass wrote %d runs, by repository %v:\n  %s\nwant %d, by repository %v, in turns:\n  %s",
			len(got), perRepository(got), strings.Join(got, "\n  "), len(want), perRepository(want), strings.Join(want, "\n  "))
	}
}

// The repositories of one installation take its check writes in turns: a pass posts each
// repository's next create in turn, so a repository with a few runs to post gets them while another
// has more than the minute allows. Each repository keeps its own order. Here o/q has 70 pull
// requests with no run and o/r has 5, all of equal rank: the pass posts the first five of o/q and
// of o/r in turns, then o/q's next 50, and stops at the minute's 60.
//
// On 2027-01-02 a rehearsal's small repository got none of its 26 runs for more than 40 minutes
// while the other repositories of its installation posted their backlogs (ProofRehearsals2,
// 13:39Z). Negative control: the order before this change sorts o/q's 70 before o/r's by the
// repository's name, posts o/q's first 60, and the test fails.
func TestRepositoriesOfAnInstallationTakeItsCreatesInTurns(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	counts := map[string]int{"o/q": 70, "o/r": 5}
	base, at := h.Origin.SHA("main"), h.Clock.Now()
	h.Evaluator.Repos = shareRepos
	h.Evaluator.Load = func(_ context.Context, repo string, _ time.Time) (mergewindow.Snapshot, error) {
		return liveWindow(repo, base, at, sharePulls(repo, counts)...), nil
	}
	h.Pass()
	requireWrittenInOrder(t, &writes{h: h}, http.MethodPost, inTurns(counts)[:mergewindow.PostsPerMinute])
}

// Title patches held to half of each bound also go in turns by repository. Here the runs of o/q's
// 40 and o/r's 5 pull requests, in repositories that give way, each get a title patch when the time
// GitHub was last read moves: the pass patches the first five of o/q and of o/r in turns, then
// o/q's next 20, and stops at the minute's half, 30. Negative control: the order before this change
// patches by the repository's place after the time each run was posted, which is one time here,
// patches o/q's first 30, and the test fails.
func TestRepositoriesOfAnInstallationTakeItsTitlePatchesInTurns(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	start := time.Now().UTC().Truncate(time.Microsecond)
	h.Clock = clocktest.New(start)
	h.Evaluator.Clock = h.Clock
	w := &writes{h: h}
	counts := map[string]int{"o/q": 40, "o/r": 5}
	base := h.Origin.SHA("main")
	since := start.Add(-time.Hour).Truncate(time.Second)
	h.Evaluator.Repos = shareRepos
	h.Evaluator.Load = func(_ context.Context, repo string, _ time.Time) (mergewindow.Snapshot, error) {
		s := windowAt(base, sharePulls(repo, counts)...)
		s.Repo, s.Unread, s.GiveWay = repo, "GitHub not read since "+since.UTC().Format(time.RFC3339), true
		return s, nil
	}
	h.Pass()
	if created := w.since(); len(created) != counts["o/q"]+counts["o/r"] {
		t.Fatalf("the first pass wrote %d runs, want one create for each of the %d pull requests", len(created), counts["o/q"]+counts["o/r"])
	}
	h.Clock.Set(start.Add(2 * time.Minute))
	since = since.Add(10 * time.Minute)
	h.Pass()
	requireWrittenInOrder(t, w, http.MethodPatch, inTurns(counts)[:mergewindow.CapWaitPostsPerMinute])
}
