package mergewindow_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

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
	var spent int
	if err := h.Store.Pool.QueryRow(t.Context(), `select count(*) from merge_window_post_attempts where installation = 'installation:1' and attempted_at > $1`,
		now.Add(-time.Hour)).Scan(&spent); err != nil {
		t.Fatal(err)
	}
	backlog := mergewindow.CapWaitPostsPerHour - spent - 2 - 1
	// The backlog was posted a minute short of an hour ago, so it leaves the hour a minute from now,
	// well within the bound on GitHub's facts, which the next pass still needs read.
	if _, err := h.Store.Pool.Exec(t.Context(), `insert into merge_window_post_attempts (installation, attempted_at, repo, head_sha, unresolved, creates_run)
		select 'installation:1', $1, (array['o/other', 'o/r'])[1 + n % 2], lpad(to_hex(n), 40, '0'), false, false from generate_series(1, $2) n`,
		now.Add(-59*time.Minute), backlog); err != nil {
		t.Fatal(err)
	}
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
