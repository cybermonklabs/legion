package delivery_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestWindowReconcileReadsAnUnreadPullRequestAgain(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Evaluator.FactWait = -1
	h.Issue("ACME-1", "ACME", 1, "A")
	h.Issue("ACME-2", "ACME", 2, "A")
	base := h.Origin.SHA("main")
	eight := h.Commit(base, "change eight", map[string]string{"s.txt": "eight\n"})
	seven := h.Commit(base, "change seven", map[string]string{"s.txt": "seven\n"})
	h.Open(8, "ACME-1", eight, "eight", "main")
	h.Open(7, "ACME-2", seven, "seven", "main")
	h.Approve(8, eight)
	h.Approve(7, seven)
	h.Settle(8, eight)
	h.Settle(7, seven)
	h.Reconcile()
	h.Pass()
	h.GitHub.Edit(8, func(p *mergewindowtest.Pull) { p.MoreReviewPages = true })
	h.Reconcile()
	h.Pass()
	unread, ok := h.GitHub.LatestCheckRun(seven)
	if !ok || unread.Title != "Not judged: #7 waits for whether #8 holds it; the reviews of #8" {
		t.Fatalf("#7 before the successful read = %+v, want Not judged on #8's reviews", unread)
	}
	if answer := "the reviews of #8 (GitHub answered no pull request for page 2 of its reviews)"; !strings.Contains(unread.Summary, answer) {
		t.Fatalf("#7's unread summary = %q, want %q", unread.Summary, answer)
	}

	evaluatorClock := clocktest.New(time.Now())
	h.Evaluator.Clock = evaluatorClock
	start := evaluatorClock.Now()
	ctx, cancel := context.WithCancel(t.Context())
	hub := &pglisten.Hub{Owner: "window-reread-test", Dial: h.Store.Pool.Listener}
	wake := hub.Wake(mergewindow.MergeWindowChannel)
	leases, err := h.Store.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	lease, err := leases.For("merge-window")
	if err != nil {
		t.Fatal(err)
	}
	hubDone, runDone := make(chan struct{}), make(chan struct{})
	go func() { defer close(hubDone); hub.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the hub to return once its context ended", hubDone)
		testwait.Receive(t, "the evaluator's Run to return once its context ended", runDone)
	})
	testwait.Receive(t, "the hub's wake once its LISTEN succeeded", wake)
	go func() { defer close(runDone); mergewindow.Run(ctx, h.Evaluator, lease, wake) }()

	evaluatorClock.AwaitArmedWhere(t, "the unchanged unread snapshot waiting only for its periodic pass", func(armed []time.Time) bool {
		return len(armed) == 1 && armed[0].Equal(start.Add(mergewindow.PassInterval))
	})

	h.GitHub.Edit(8, func(p *mergewindowtest.Pull) { p.MoreReviewPages = false })
	h.Reconcile()
	gap := start.Add(2 * time.Second)
	evaluatorClock.AwaitArmedAt(t, "the successful read's notification arming the evaluator's gap", gap)
	evaluatorClock.Set(gap)
	testwait.Until(t, "the evaluator's pass after #8 was read whole", func() (mergewindowtest.PostedCheckRun, bool) {
		run, ok := h.GitHub.LatestCheckRun(seven)
		return run, ok && run.Conclusion == "failure" && run.Title == "Held by #8"
	})
}
