package mergewindow_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// newCapHarness is the harness with pull requests #1 (ACME-1 at P2), #2 (ACME-2 at P1) and #3
// (ACME-3 at P3), each on main with a change of its own, approved and settled, and setting, which
// gives the evaluator the queue caps DISPATCH_MERGE_WINDOW_QUEUE_CAPS's value names.
func newCapHarness(t *testing.T) (*mergewindowtest.Harness, *writes, map[int]string, func(string)) {
	t.Helper()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	base := h.Origin.SHA("main")
	heads := map[int]string{}
	for n, issue := range map[int]string{1: "ACME-1", 2: "ACME-2", 3: "ACME-3"} {
		heads[n] = h.Commit(base, issue+" edits its own file", map[string]string{issue + ".txt": issue + "\n"})
	}
	h.Issue("ACME-1", "ACME", 2, "M")
	h.Issue("ACME-2", "ACME", 1, "M")
	h.Issue("ACME-3", "ACME", 3, "M")
	for n := 1; n <= 3; n++ {
		h.Open(n, []string{"", "ACME-1", "ACME-2", "ACME-3"}[n], heads[n], []string{"", "b1", "b2", "b3"}[n], "main")
		h.Approve(n, heads[n])
		h.Settle(n, heads[n])
	}
	setting := func(value string) {
		t.Helper()
		caps, err := mergewindow.ParseQueueCaps(value, []string{mergewindowtest.Repo})
		if err != nil {
			t.Fatalf("ParseQueueCaps(%q): %v", value, err)
		}
		h.Evaluator.QueueCaps = caps
	}
	return h, &writes{h: h}, heads, setting
}

// The evaluator's pass posts what the cap its setting names decides, from the queue the
// reconcile's read recorded: before a read of the queue, the queue is not read and no ready pull
// request is freed; at a cap of 1, the highest-ranked takes the place and the others wait; once it
// is in the queue, the others wait on a full queue, and since a wait's title names nothing that
// moves, the new numbers are a patch of each waiting head's summary, posted after every create of
// the pass, never a new run that would wake its merger; and a new value of the setting changes the
// next pass's verdicts.
func TestTheEvaluatorPostsWhatTheQueueCapSettingDecides(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h, w, heads, setting := newCapHarness(t)
	setting("o/r=1")
	h.Pass()
	unread := "Not judged: the merge queue of o/r"
	w.require(t, "before a read of the queue", create(heads[1], "failure", unread), create(heads[2], "failure", unread), create(heads[3], "failure", unread))

	h.Reconcile()
	h.Pass()
	w.require(t, "an empty queue at a cap of 1", create(heads[2], "success", freeTitle(2)),
		create(heads[1], "failure", capTitle(1, 1)), create(heads[3], "failure", capTitle(3, 1)))

	group := h.Enqueue(2)
	h.Pass()
	posted := w.require(t, "#2 in the queue", create(heads[2], "success", queuedTitle(2)), create(group, "success", mergeGroupTitle),
		patch(heads[1]), patch(heads[3]))
	for k, p := range posted {
		if p.Method == http.MethodPatch && k < 2 {
			t.Fatalf("#2 in the queue: the pass patched %s before a create; posted %+v", p.Head, posted)
		}
		if p.Method == http.MethodPatch && !strings.Contains(p.Summary, "the queue holds 1 entry and its cap is 1") {
			t.Fatalf("#2 in the queue: the patch of %s says %q, want the queue's new length", p.Head, p.Summary)
		}
	}

	setting("o/r=3")
	h.Pass()
	w.require(t, "the cap raised to 3", create(heads[1], "success", freeTitle(1)), create(heads[3], "success", freeTitle(3)))
}

// A patch of a wait's numbers never spends the half of either post bound kept for creates: it
// reserves an attempt only while the installation's attempts of the last minute and hour stay under
// CapWaitPostsPerMinute and CapWaitPostsPerHour. With a backlog of attempts in this repository and
// another that leaves one attempt under the hour's share, the pass still creates every run it needs,
// and patches one waiting head, the one whose numbers were posted longest ago, not the first by
// head; the other's patch waits until the backlog leaves the hour, then posts.
func TestTheEvaluatorKeepsHalfOfEachPostBoundForCreates(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h, w, heads, setting := newCapHarness(t)
	setting("o/r=1")
	h.Reconcile()
	h.Pass()
	w.require(t, "an empty queue at a cap of 1", create(heads[2], "success", freeTitle(2)),
		create(heads[1], "failure", capTitle(1, 1)), create(heads[3], "failure", capTitle(3, 1)))
	now := h.Clock.Now()
	backlog(t, h, 2)
	stale, fresh := heads[1], heads[3]
	if stale < fresh {
		stale, fresh = fresh, stale
	}
	if _, err := h.Store.Pool.Exec(t.Context(), `update merge_window_verdicts set posted_at = $2 where head_sha = $1`, stale, now.Add(-10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	group := h.Enqueue(2)
	h.Pass()
	w.require(t, "creates beside a full patch backlog", create(heads[2], "success", queuedTitle(2)), create(group, "success", mergeGroupTitle), patch(stale))
	h.Clock.Advance(time.Minute + time.Second)
	h.Pass()
	w.require(t, "the backlog out of the hour", patch(fresh))
}

// backlog fills the installation's attempts of the last hour so that, after creates more attempts
// of the pass to come, the share of a wait's patches leaves exactly one. It was posted a minute
// short of an hour ago, so it leaves the hour a minute from now, well within the bound on GitHub's
// facts, which the next pass still needs read.
func backlog(t *testing.T, h *mergewindowtest.Harness, creates int) {
	t.Helper()
	now := h.Clock.Now()
	var spent int
	if err := h.Store.Pool.QueryRow(t.Context(), `select count(*) from merge_window_post_attempts where installation = 'installation:1' and attempted_at > $1`,
		now.Add(-time.Hour)).Scan(&spent); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Store.Pool.Exec(t.Context(), `insert into merge_window_post_attempts (installation, attempted_at, repo, head_sha, unresolved, creates_run)
		select 'installation:1', $1, 'o/other', lpad(to_hex(n), 40, '0'), false, false from generate_series(1, $2) n`,
		now.Add(-59*time.Minute), mergewindow.CapWaitPostsPerHour-spent-creates-1); err != nil {
		t.Fatal(err)
	}
}

// Within a pass, every create of every capped repository posts before any patch of a wait's
// numbers, and those patches go stalest first across the repositories, not one repository after
// another. Two repositories, o/r with #1 and #2 and o/s with #3, #4 and later #5, each at a cap of
// 1 over a queue of one entry, so every pull request waits; their runs were last posted #3 first,
// then #1, #4 and #2. When both queues grow and #5 opens in o/s, with a backlog that leaves the
// share one attempt, the pass creates #5's run first and gives the one attempt to o/s's #3, not to
// o/r's newer #1; once the backlog leaves the hour, #1, #4 and #2 are patched in that order, the two
// repositories' heads interleaved.
func TestTheEvaluatorPostsEveryCreateBeforeAnyPatchAndPatchesStalestFirstAcrossRepositories(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Origin.Serve(t, "o/s")
	w := &writes{h: h}
	base := h.Origin.SHA("main")
	heads := map[int]string{}
	open := func(n int) {
		key := fmt.Sprintf("ACME-%d", n)
		heads[n] = h.Commit(base, key+" edits its own file", map[string]string{key + ".txt": key + "\n"})
		h.Issue(key, "ACME", min(n-1, 3), fmt.Sprintf("M%d", n))
		h.Open(n, key, heads[n], fmt.Sprintf("b%d", n), "main")
		h.Approve(n, heads[n])
		h.Settle(n, heads[n])
	}
	for n := 1; n <= 4; n++ {
		open(n)
	}
	repos := []string{mergewindowtest.Repo, "o/s"}
	members := map[string][]int{repos[0]: {1, 2}, repos[1]: {3, 4, 5}}
	queues := map[string][]mergewindow.QueueEntry{
		repos[0]: {{Number: 90, Head: headOf(90), Position: 1}},
		repos[1]: {{Number: 91, Head: headOf(91), Position: 1}},
	}
	caps, err := mergewindow.ParseQueueCaps("o/r=1,o/s=1", repos)
	if err != nil {
		t.Fatal(err)
	}
	h.Evaluator.Repos, h.Evaluator.QueueCaps = repos, caps
	// Each repository's window is o/r's facts, its own pull requests and its own queue, read.
	h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		s, err := delivery.LoadWindowSnapshot(ctx, h.Store.Pool, mergewindowtest.Repo, now)
		if err != nil {
			return s, err
		}
		s.Repo, s.Queue, s.QueueUnread = repo, queues[repo], ""
		s.PullRequests = slices.DeleteFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return !slices.Contains(members[repo], p.Number) })
		return s, nil
	}
	h.Pass()
	w.require(t, "every pull request waiting", create(heads[1], "failure", capTitle(1, 1)), create(heads[2], "failure", capTitle(2, 1)),
		create(heads[3], "failure", capTitle(3, 1)), create(heads[4], "failure", capTitle(4, 1)))
	now := h.Clock.Now()
	for k, n := range []int{3, 1, 4, 2} {
		if _, err := h.Store.Pool.Exec(t.Context(), `update merge_window_verdicts set posted_at = $2 where head_sha = $1`, heads[n], now.Add(time.Duration(k*2-10)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	for _, repo := range repos {
		queues[repo] = append(queues[repo], mergewindow.QueueEntry{Number: 92, Head: headOf(92), Position: 2})
	}
	open(5)
	backlog(t, h, 1)
	h.Pass()
	posted := w.require(t, "both queues grown, #5 open, one attempt in the share", create(heads[5], "failure", capTitle(5, 1)), patch(heads[3]))
	if posted[0].Method != http.MethodPost {
		t.Fatalf("the pass patched %s before it created #5's run", posted[0].Head)
	}
	h.Clock.Advance(time.Minute + time.Second)
	h.Pass()
	posted = w.require(t, "the backlog out of the hour", patch(heads[1]), patch(heads[4]), patch(heads[2]))
	if order := []string{posted[0].Head, posted[1].Head, posted[2].Head}; !slices.Equal(order, []string{heads[1], heads[4], heads[2]}) {
		t.Fatalf("the pass patched %v, want #1, #4 and #2 in the order their runs were last posted", order)
	}
}

// A pull request the recorded queue names keeps its published run while a dequeue of it waits for
// a read of the queue: the pass posts nothing, so it gets no success ahead of its rank and no wait,
// and its entry counts as the record says. Once the read answers, the cap judges it by rank: #2
// takes the free place, and #3 waits behind #1.
func TestTheEvaluatorKeepsTheRunOfADequeuedPullRequestUntilTheQueueIsRead(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h, w, heads, setting := newCapHarness(t)
	setting("o/r=1")
	h.Reconcile()
	group := h.Enqueue(3)
	h.Pass()
	w.require(t, "#3 in the queue", create(heads[3], "success", queuedTitle(3)), create(group, "success", mergeGroupTitle),
		create(heads[2], "failure", capTitle(2, 1)), create(heads[1], "failure", capTitle(1, 1)))
	h.MoveUnread(3, false)
	h.Pass()
	w.require(t, "the dequeue of #3 before a read of the queue")
	h.Reconcile()
	h.Pass()
	w.require(t, "the queue read after the dequeue", create(heads[2], "success", freeTitle(2)), create(heads[3], "failure", capTitle(3, 1)), patch(heads[1]))
}

// A late delivery of an enqueue the queue read already found leaves the pull request in the
// queue with its run: the pass posts nothing while the delivery waits for a read, no wait for the
// cap on a pull request in the queue, and nothing after the read finds it queued again.
func TestTheEvaluatorKeepsTheRunOfAPullRequestInTheQueueWhileALateEnqueueWaitsForARead(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h, w, heads, setting := newCapHarness(t)
	setting("o/r=1")
	h.Reconcile()
	group := h.Enqueue(2)
	h.Pass()
	w.require(t, "#2 in the queue", create(heads[2], "success", queuedTitle(2)), create(group, "success", mergeGroupTitle),
		create(heads[1], "failure", capTitle(1, 1)), create(heads[3], "failure", capTitle(3, 1)))
	h.MoveUnread(2, true)
	h.Pass()
	w.require(t, "a late enqueue of #2 before a read of the queue")
	h.Reconcile()
	h.Pass()
	w.require(t, "the queue read after the late enqueue")
}
