package nativeclient_test

import (
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/nativeclient"
)

func TestCell7OverlappingReportHoldsHandleRetryUntilItAnswers(t *testing.T) {
	t.Parallel()
	for _, outcome := range []nativeclient.HostOutcome{nativeclient.HostWait, nativeclient.HostApplied} {
		t.Run(string(outcome), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(3))
			r.settle()
			deliver := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
			unfollow := one[nativeclient.SendUnfollow](t, r.step(nativeclient.UnfollowInHandle(nativeclient.ChangeTopics{Now: r.now, Context: r.ctx, Ticket: 1, Verb: listenerwire.CatchupVerbUnfollow, Topics: []string{originTopic}}, deliver.Ticket)))
			ref := refusalOf(listenerwire.CatchupRefusalUnknown)
			tail := one[nativeclient.SendTail](t, r.unfollowAnswer(unfollow, ref))
			report := one[nativeclient.ReportGap](t, r.tailChallengedAs(r.ctx, tail.Request.RequestID, ref))
			effects := r.host(deliver.Ticket, outcome)
			if outcome == nativeclient.HostWait {
				none[nativeclient.Deliver](t, r.fire(nativeclient.TimerHost, r.armedAt(effects, nativeclient.TimerHost)))
			} else {
				r.written(one[nativeclient.WritePosition](t, effects).Write)
				none[nativeclient.Deliver](t, r.live(r.liveCopy(5, 4)))
			}
			effects = r.host(report.Ticket, nativeclient.HostApplied)
			one[nativeclient.SendRegistration](t, effects)
			if outcome == nativeclient.HostWait {
				if again := one[nativeclient.Deliver](t, effects); again.Copy.MailboxSeq != 4 || again.Ticket == deliver.Ticket {
					t.Fatalf("redelivery %+v, want copy 4 under a new ticket", again)
				}
			}
		})
	}
}

func TestCell7HandleUnfollowAfterTheChallengeStartsItsReport(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	r.settle()
	follow := one[nativeclient.SendFollow](t, r.step(nativeclient.ChangeTopics{Now: r.now, Context: r.ctx, Ticket: 1, Verb: listenerwire.CatchupVerbFollow, Topics: []string{extraTopic}}))
	deliver := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
	ref := refusalOf(listenerwire.CatchupRefusalUnknown)
	tail := one[nativeclient.SendTail](t, r.followAnswer(follow, ref))
	none[nativeclient.ReportGap](t, r.tailChallengedAs(r.ctx, tail.Request.RequestID, ref))
	effects := r.step(nativeclient.UnfollowInHandle(nativeclient.ChangeTopics{Now: r.now, Context: r.ctx, Ticket: 2, Verb: listenerwire.CatchupVerbUnfollow, Topics: []string{originTopic}}, deliver.Ticket))
	if report := one[nativeclient.ReportGap](t, effects); report.Gap.Kind != nativeclient.GapContextUnknown || report.Gap.Context != r.ctx {
		t.Fatalf("report %+v, want the context_unknown report of %s during the Handle", report, r.ctx)
	}
}
