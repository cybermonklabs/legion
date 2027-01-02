//go:build testhooks

package delivery

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// A head that was only noted when its process ended has its view from the next process, with no
// new event and no pass of the window. The process ends while its worker cannot write. The next
// one binds one of the three durables, a different one in each row, and that bind alone finds the
// head. Its checks read as unread until then, so the view is current at most a minute after the
// take-over. Mutants: the bind looks for no head whose view is behind (the view stays missing), and
// the bind looks after 61 s (the view comes too late).
func TestATakeOverFindsTheHeadsThatWereOnlyNoted(t *testing.T) {
	t.Parallel()
	for i, durable := range []string{envoybustest.DispatchCIDurable, cievidence.ReceiptsDurable, cievidence.NotificationsDurable} {
		t.Run(durable, func(t *testing.T) {
			t.Parallel()
			r := newDedicatedRepairRig(t)
			ctx, head := t.Context(), repairSHA(910+i)
			window := seedViewedPull(t, ctx, r.pool, head)
			_, release := holdViewWrites(t, ctx, r.pool)
			stop := r.startDedicatedWith(window, shortCIIntakeWaits)
			seq := r.publish(ciOKStatus(t, head, "success", 0))
			r.awaitFloor(cievidence.CopiesStream, envoybustest.DispatchCIDurable, seq)
			stop()
			release()
			if view, held := windowViewRow(t, ctx, r.pool, viewsRepo, 7, head); held {
				t.Fatalf("the process that ended wrote the view %+v, want the head only noted", view)
			}
			r.options.window = window
			taken := time.Now()
			r.startLane(durable)
			awaitCIOK(t, ctx, r.pool, head, seq)
			if took := time.Since(taken); took > time.Minute {
				t.Errorf("the view was current %s after the take-over, want at most %s", took, time.Minute)
			}
		})
	}
}

// A pull request whose own CI runs holds a lower-ranked one that conflicts with it, and keeps its hold
// while its view is behind its record.
// Mutant: an older view gives no start of the required checks (#8 is free while #7's view waits).
func TestARunningPullRequestKeepsItsHoldWhileItsViewIsBehind(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{})
	ctx, running, lower := t.Context(), repairSHA(914), repairSHA(915)
	seedWindowRepository(t, ctx, r.pool)
	seedLinkIssues(t, ctx, r.pool, 2)
	seedWindowSubject(t, ctx, r.pool, 7, "LINK-1", "main", running)
	seedWindowSubject(t, ctx, r.pool, 8, "LINK-2", "main", lower)
	seedWindowObservation(t, ctx, r.pool, 7, running, func(o *mergewindow.GitHubReadiness) {
		o.HeadChecks.Contexts[0].State, o.HeadChecks.Contexts[0].Conclusion = "IN_PROGRESS", ""
	})
	startWindowIntake(r, CIWindow{Repos: []string{viewsRepo}})
	holds := func(when string, wantBehind bool) {
		t.Helper()
		now := windowSnapshotNow(t, ctx, r.pool)
		s, err := windowAttributor().LoadWindowSnapshot(ctx, r.pool, viewsRepo, now)
		if err != nil {
			t.Fatal(err)
		}
		if behind := slices.Contains(sevenAt(t, ctx, r.pool, running).Unread, mergewindow.UnreadChecks); behind != wantBehind {
			t.Fatalf("%s: the view of #7 is behind: %t, want %t", when, behind, wantBehind)
		}
		s = mergewindow.RunningHolderLimits{viewsRepo: time.Hour}.Apply(s, now)
		if verdict := verdictsInConflict(s)[lower]; verdict != "failure Held by #7" {
			t.Errorf("%s: the window judges #8 %q, want it held by #7, whose ci-ok runs", when, verdict)
		}
	}
	r.publish(windowLaneEnvelope(t, windowLaneRun{repo: viewsRepo, id: 8102, sha: running, name: "ci", app: 15368, status: "in_progress"}, "ci-runs"))
	first := r.publish(ciOKStatus(t, running, "success", 0))
	awaitCIOK(t, ctx, r.pool, running, first)
	holds("the view of #7 is written", false)
	_, release := holdViewWrites(t, ctx, r.pool)
	defer release()
	r.awaitApplied(r.publish(ciOKStatus(t, running, "pending", 1)))
	holds("the view of #7 waits", true)
}
