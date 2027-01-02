//go:build testhooks

package delivery

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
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

// The merge bot answers that a pull request waits for its own CI, which runs, also while the window's view
// of it is behind its record, and the pull request holds no lower-ranked one that conflicts with it. The
// bot is asked as for Legion's repository, whose rules do not require ci.
// Mutant: WaitingOwnCI finds no running ci in a view that is behind (the bot leaves #7 out while its view waits).
func TestARunningCIIsSeenInAViewThatIsBehindAndHoldsNobody(t *testing.T) {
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
	bot := mergebot.View{Bot: &mergebot.Bot{
		Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
			return mergebot.IssueResults{Read: true, AcceptanceRequired: true, AcceptancePassed: true}, nil
		},
		OwnCI: func(_ context.Context, _ string, number int, _, _ string) mergebot.OwnCI {
			if number == 7 {
				return mergebot.OwnCI{State: mergebot.OwnCINotPassed, Why: mergebot.OwnCIUnfinished}
			}
			return mergebot.OwnCI{State: mergebot.OwnCIPassed}
		},
	}}
	judge := func(when string, wantBehind bool) {
		t.Helper()
		now := windowSnapshotNow(t, ctx, r.pool)
		s, err := windowAttributor().LoadWindowSnapshot(ctx, r.pool, viewsRepo, now)
		if err != nil {
			t.Fatal(err)
		}
		if behind := slices.Contains(sevenAt(t, ctx, r.pool, running).Unread, mergewindow.UnreadChecks); behind != wantBehind {
			t.Fatalf("%s: the view of #7 is behind: %t, want %t", when, behind, wantBehind)
		}
		s.Repo = "cybermonklabs/legion"
		takes := map[int]mergewindow.BotTake{}
		for _, pr := range s.PullRequests {
			takes[pr.Number] = bot.WouldTake(ctx, s, pr, s.BaseSHA)
		}
		s.Bot = &mergewindow.BotFacts{Takes: takes}
		if take := takes[7]; take.Take || !take.Running || take.Unread != "" {
			t.Errorf("%s: the merge bot answers %+v for #7, want it ready but for its ci, which runs", when, take)
		}
		if verdict := verdictsInConflict(s)[lower]; verdict != windowFree(8) {
			t.Errorf("%s: the window judges #8 %q, want it free, since the ci of #7 runs", when, verdict)
		}
	}
	r.publish(windowLaneEnvelope(t, windowLaneRun{repo: viewsRepo, id: 8102, sha: running, name: "ci", app: 15368, status: "in_progress"}, "ci-runs"))
	first := r.publish(ciOKStatus(t, running, "success", 0))
	awaitCIOK(t, ctx, r.pool, running, first)
	judge("the view of #7 is written", false)
	_, release := holdViewWrites(t, ctx, r.pool)
	defer release()
	r.awaitApplied(r.publish(ciOKStatus(t, running, "pending", 1)))
	judge("the view of #7 waits", true)
}
