package mergewindow_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The evaluator's pass posts what the cap its setting names decides, from the queue the
// reconcile's read recorded: before a read of the queue, the queue is not read and no ready pull
// request is freed; at a cap of 1, the highest-ranked takes the place and the others wait, naming
// the queue's length, the cap and how many wait above them; once it is in the queue, the others
// wait on a full queue; and a new value of the setting changes the next pass's verdicts.
func TestTheEvaluatorPostsWhatTheQueueCapSettingDecides(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	w := &writes{h: h}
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
	setting("o/r=1")
	h.Pass()
	unread := "Not judged: the merge queue of o/r"
	w.require(t, "before a read of the queue", create(heads[1], "failure", unread), create(heads[2], "failure", unread), create(heads[3], "failure", unread))

	h.Reconcile()
	h.Pass()
	w.require(t, "an empty queue at a cap of 1", create(heads[2], "success", freeTitle(2)),
		create(heads[1], "failure", "Waiting for the queue cap: the queue holds 0 entries, its cap is 1, and no pull request waits above #1"),
		create(heads[3], "failure", "Waiting for the queue cap: the queue holds 0 entries, its cap is 1, and 1 pull request waits above #3"))

	group := h.Enqueue(2)
	h.Pass()
	w.require(t, "#2 in the queue", create(heads[2], "success", queuedTitle(2)), create(group, "success", mergeGroupTitle),
		create(heads[1], "failure", "Waiting for the queue cap: the queue holds 1 entry, its cap is 1, and no pull request waits above #1"),
		create(heads[3], "failure", "Waiting for the queue cap: the queue holds 1 entry, its cap is 1, and 1 pull request waits above #3"))

	setting("o/r=3")
	h.Pass()
	w.require(t, "the cap raised to 3", create(heads[1], "success", freeTitle(1)), create(heads[3], "success", freeTitle(3)))
}
