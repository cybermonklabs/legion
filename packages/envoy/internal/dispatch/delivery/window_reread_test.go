package delivery_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A pull request whose reviews a complete pass could not read is read again by the next complete
// pass, with no event on it or on the pull request it holds, and the evaluator judges the
// dependent again from the wake that pass's writes send, its clock short of
// mergewindow.PassInterval after its last pass. #8 (ACME-1, P1) and #7 (ACME-2, P2) are approved
// and change s.txt each, so the evaluator's first pass holds #7 by #8. A pass in which GitHub
// answers no pull request for the second page of #8's reviews leaves them unread, and the
// evaluator's next pass, which that pass's wake starts 2 seconds after its last one began, posts
// #7 Not judged on #8's reviews, the title naming the fact and the summary GitHub's answer. The
// pass after it reads #8 whole, and the wake of its writes has #7 held by #8 again.
//
// Negative controls: a pass that sends no notification from its writes leaves the evaluator
// waiting for its period, and the wait for its gap gives up; a pass that skips the read of #8, or
// keeps #8's mark after the read that answers it, leaves #7 Not judged at the end.
func TestWindowReconcileReadsAnUnreadPullRequestAgain(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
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

	// posted waits for the evaluator's newest run at #7's head to be titled title.
	posted := func(what, title string) mergewindowtest.PostedCheckRun {
		t.Helper()
		return testwait.Until(t, what, func() (mergewindowtest.PostedCheckRun, bool) {
			run, ok := h.GitHub.LatestCheckRun(seven)
			return run, ok && run.Title == title
		})
	}
	// woken moves the evaluator's clock to the end of the gap it keeps after the pass that began
	// at last, once a wake has armed it, and answers that moment.
	woken := func(what string, last time.Time) time.Time {
		t.Helper()
		gap := last.Add(2 * time.Second)
		evaluatorClock.AwaitArmedAt(t, what, gap)
		evaluatorClock.Set(gap)
		return gap
	}

	posted("the evaluator's first pass holds #7 by #8", "Held by #8")

	h.GitHub.Edit(8, func(p *mergewindowtest.Pull) { p.MoreReviewPages = true })
	h.Reconcile()
	second := woken("the evaluator's gap after the wake of the pass that left #8's reviews unread", start)
	run := posted("the evaluator's pass after #8's reviews went unread", "Not judged: the reviews of #8")
	if answer := "the reviews of #8 (GitHub answered no pull request for page 2 of its reviews)"; !strings.Contains(run.Summary, answer) {
		t.Fatalf("#7's run after #8's reviews went unread = %+v, want its summary to name %q", run, answer)
	}

	h.GitHub.Edit(8, func(p *mergewindowtest.Pull) { p.MoreReviewPages = false })
	h.Reconcile()
	woken("the evaluator's gap after the wake of the pass that read #8 whole", second)
	posted("the evaluator's pass after #8 was read whole", "Held by #8")
}
