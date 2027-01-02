package mergewindow_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// waitClock is a fake clock on which a wait ends at once: Sleep notes the wait, runs during, and
// moves the clock on by the wait.
type waitClock struct {
	*clocktest.Fake
	mu     sync.Mutex
	waits  []time.Duration
	during func()
}

func (c *waitClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	c.waits = append(c.waits, d)
	during := c.during
	c.mu.Unlock()
	if during != nil {
		during()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if d > 0 {
		c.Advance(d)
	}
	return nil
}

func (c *waitClock) Waits() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.waits)
}

// onWaitClock gives h's evaluator a fake clock that starts now and on which a wait ends at once.
func onWaitClock(h *mergewindowtest.Harness) (*waitClock, time.Time) {
	start := time.Now().UTC().Truncate(time.Microsecond)
	h.Clock = clocktest.New(start)
	clk := &waitClock{Fake: h.Clock}
	h.Evaluator.Clock = clk
	return clk, start
}

var groupHeadPrefix = map[string]string{"o/q": "a", "o/r": "b"}

func groupHead(repo string, n int) string {
	return fmt.Sprintf("%s%039x", groupHeadPrefix[repo], n)
}

// repositoryGroups loads counts[repo] merge groups in each repository, at heads groupHead names.
func repositoryGroups(counts map[string]int) func(context.Context, string, time.Time) (mergewindow.Snapshot, error) {
	return func(_ context.Context, repo string, _ time.Time) (mergewindow.Snapshot, error) {
		s := mergewindow.Snapshot{Repo: repo}
		for n := 1; n <= counts[repo]; n++ {
			s.MergeGroups = append(s.MergeGroups, groupHead(repo, n))
		}
		return s, nil
	}
}

// requirePostedInOrder fails the test unless the harness's GitHub took exactly the creates of the
// first count of want's heads, in want's order.
func requirePostedInOrder(t *testing.T, h *mergewindowtest.Harness, want []string, count int) {
	t.Helper()
	var got []string
	for _, p := range h.Posted() {
		got = append(got, p.Head)
	}
	if !slices.Equal(got, want[:count]) {
		t.Fatalf("the pass posted %d runs:\n  %s\nwant the first %d of the planned order:\n  %s",
			len(got), strings.Join(got, "\n  "), count, strings.Join(want[:count], "\n  "))
	}
}

func retryAt(t *testing.T, h *mergewindowtest.Harness, repo string) time.Time {
	t.Helper()
	var at time.Time
	if err := h.Store.Pool.QueryRow(t.Context(), `select coalesce(retry_at, 'epoch') from merge_window_passes where repo = $1`, repo).Scan(&at); err != nil {
		t.Fatalf("read %s's pass: %v", repo, err)
	}
	return at
}

// A pass whose create meets the installation's minute bound while the hour has room waits for the
// minute to free an attempt and goes on in the order it planned, in every repository of the
// installation, for at most a minute in all; after that it ends its writes at the next
// refusal, as before. Here o/q and o/r have 70 merge groups each: the pass posts o/q's 70 and o/r's
// first 50 over two minutes with one wait, and o/r retries when the second minute frees.
//
// On 2027-01-02 from 11:40Z to 12:29Z, each pass of theorem-labs/agent-infra posted 60 creates,
// met the minute bound with 298 to 420 of the hour's 480 attempts spent, and deferred 229 to 303
// writes to its next pass about nine minutes later. Negative control: a pass that ends its writes
// at the minute's refusal posts o/q's first 60 alone, and the test fails.
func TestAPassWaitsForTheMinuteBoundInThePlannedOrder(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	clk, start := onWaitClock(h)
	h.Evaluator.Repos = []string{"o/q", "o/r"}
	h.Evaluator.Load = repositoryGroups(map[string]int{"o/q": 70, "o/r": 70})
	var planned []string
	for _, repo := range h.Evaluator.Repos {
		for n := 1; n <= 70; n++ {
			planned = append(planned, groupHead(repo, n))
		}
	}
	h.Pass()
	requirePostedInOrder(t, h, planned, 2*mergewindow.PostsPerMinute)
	if waits := clk.Waits(); !slices.Equal(waits, []time.Duration{time.Minute}) {
		t.Fatalf("the pass waited %v, want one wait of a minute", waits)
	}
	if at, want := retryAt(t, h, "o/r"), start.Add(2*time.Minute); !at.Equal(want) {
		t.Fatalf("o/r retries at %v, want %v, when the second minute frees an attempt", at, want)
	}
}

// A pass does not wait where the hour's bound refuses the create: it ends its writes, as before,
// and retries when the hour frees an attempt. Here the hour has 100 attempts left: the pass posts
// 60, waits for the minute, posts 40 more, and stops at the hour's refusal with no second wait.
// Negative control: a pass that never waits posts 60, and the test fails; a pass that waits for
// the hour as for the minute waits twice.
func TestAPassDoesNotWaitForTheHourBound(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	clk, start := onWaitClock(h)
	h.Evaluator.Repos = []string{"o/q", "o/r"}
	h.Evaluator.Load = repositoryGroups(map[string]int{"o/q": 70, "o/r": 70})
	h.Exec(`insert into merge_window_post_attempts (installation, attempted_at)
		select 'installation:1', $1 from generate_series(1, $2)`, start.Add(-30*time.Minute), mergewindow.PostsPerHour-100)
	var planned []string
	for _, repo := range h.Evaluator.Repos {
		for n := 1; n <= 70; n++ {
			planned = append(planned, groupHead(repo, n))
		}
	}
	h.Pass()
	requirePostedInOrder(t, h, planned, 100)
	if waits := clk.Waits(); !slices.Equal(waits, []time.Duration{time.Minute}) {
		t.Fatalf("the pass waited %v, want one wait of a minute, for the minute's bound alone", waits)
	}
	if at, want := retryAt(t, h, "o/r"), start.Add(30*time.Minute); !at.Equal(want) {
		t.Fatalf("o/r retries at %v, want %v, when the hour frees an attempt", at, want)
	}
}

// A write held to half of each bound does not wait for the minute: the wait serves new verdicts.
// Here two runs of a repository that gives way get a title patch when the unread time moves, and
// the minute's half is spent: the pass patches nothing and does not wait. Negative control: a pass
// that waits for every write's minute waits here, and the test fails.
func TestAPassDoesNotWaitForTheMinuteForAPatchHeldToHalf(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	clk, start := onWaitClock(h)
	w := &writes{h: h}
	one, two := strings.Repeat("a", 40), strings.Repeat("b", 40)
	since := start.Add(-time.Hour).Truncate(time.Second)
	givesWay := func(at time.Time) mergewindow.Snapshot {
		s := windowAt(h.Origin.SHA("main"), pull(1, issueAt("ACME", 30), atHead(one)), pull(2, issueAt("ACME", 20), atHead(two)))
		s.Repo, s.Unread, s.GiveWay = mergewindowtest.Repo, "GitHub not read since "+at.UTC().Format(time.RFC3339), true
		return s
	}
	s := givesWay(since)
	h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return s, nil }
	h.Pass()
	requireReadGapWrites(t, w, "the repository gives way", http.MethodPost, since, one, two)
	h.Exec(`insert into merge_window_post_attempts (installation, attempted_at)
		select 'installation:1', $1 from generate_series(1, $2)`, h.Clock.Now(), mergewindow.CapWaitPostsPerMinute-2)
	s = givesWay(since.Add(10 * time.Minute))
	h.Pass()
	w.require(t, "the unread time moves with the minute's half spent")
	if waits := clk.Waits(); len(waits) != 0 {
		t.Fatalf("the pass waited %v for title patches held to half, want no wait", waits)
	}
}

// A merge group destroyed while the pass waits for the minute is no longer a subject: after the
// wait the pass reads which groups it plans runs for have been destroyed, and posts none of their
// runs. Negative control: a pass that does not wait posts nothing and the test fails on its waits;
// a pass that waits and does not read the groups again posts the destroyed group's success.
func TestAPassPostsNoRunOfAGroupDestroyedWhileItWaitsForTheMinute(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	clk, start := onWaitClock(h)
	w := &writes{h: h}
	group := strings.Repeat("f", 40)
	h.MergeGroup(group)
	h.Exec(`insert into merge_window_post_attempts (installation, attempted_at)
		select 'installation:1', $1 from generate_series(1, $2)`, start, mergewindow.PostsPerMinute)
	clk.mu.Lock()
	clk.during = func() {
		h.Deliver(map[string]any{"kind": "merge_group", "action": "destroyed", "head_sha": group,
			"head_ref": "gh-readonly-queue/main/pr-1", "base_sha": h.Origin.SHA("main")})
	}
	clk.mu.Unlock()
	h.Pass()
	if waits := clk.Waits(); !slices.Equal(waits, []time.Duration{time.Minute}) {
		t.Fatalf("the pass waited %v, want one wait of a minute for the minute's bound", waits)
	}
	w.require(t, "the group destroyed while the pass waited")
	if latest, posted := h.GitHub.LatestCheckRun(group); posted || h.GitHub.Attempts() != 0 {
		t.Fatalf("the destroyed group received run %+v in %d attempts", latest, h.GitHub.Attempts())
	}
}
