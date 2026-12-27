package nativeclient_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func TestGoVAfterCrashEachHandleCallGivesTheStoredTimeInTheMachine(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mail string
		seq  uint64
		give func(t *testing.T) []nativeclient.Effect
	}{
		{"own", 4, func(t *testing.T) []nativeclient.Effect {
			r := newRig(t, activatedAt(3))
			r.settle()
			return r.live(r.liveCopy(4, 3))
		}},
		{"an ended session's", 20, func(t *testing.T) []nativeclient.Effect {
			r := newRig(t, activatedAt(10))
			id := inheritedOffer(r).Request.Request
			r.live(r.catchCopy(id, inheritedMailbox(t, r, "predecessor"), 20, 0))
			return inheritedResult(r, id, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 20}}, "predecessor0")
		}},
		{"a role's", 11, func(t *testing.T) []nativeclient.Effect {
			r := newRoleRig(t, 10)
			r.connect()
			return r.live(r.liveRole(roleCopy(11, 10)))
		}},
		{"an operator's replay", 4, func(t *testing.T) []nativeclient.Effect {
			r := newRig(t, activatedAt(5))
			r.settle()
			return r.live(replayFrame(t, copyHeader(t, r.mailbox, streamA, 4), r.mailbox, 4, 3, "operator-1", envelopeBody(t, 4)))
		}},
	} {
		t.Run(tc.mail, func(t *testing.T) {
			t.Parallel()
			if d := one[nativeclient.Deliver](t, tc.give(t)); d.Copy.MailboxSeq != tc.seq || !d.Copy.StoredAt.Equal(storedAt(tc.seq)) {
				t.Fatalf("the host got copy %d stored at %s, want copy %d stored at %s", d.Copy.MailboxSeq, d.Copy.StoredAt, tc.seq, storedAt(tc.seq))
			}
		})
	}
}

func TestGoVAfterCrashAWaitHasNoAgeLimitInTheMachine(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(3))
	r.settle()
	d := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
	for _, age := range []time.Duration{time.Hour, 72 * time.Hour, 73 * time.Hour} {
		effects := r.host(d.Ticket, nativeclient.HostWait)
		none[nativeclient.SendDeadLetter](t, effects)
		none[nativeclient.WritePosition](t, effects)
		d = one[nativeclient.Deliver](t, r.fire(nativeclient.TimerHost, storedAt(4).Add(age)))
		if !d.Copy.StoredAt.Equal(storedAt(4)) || d.Copy.MailboxSeq != 4 {
			t.Fatalf("at age %s retry %+v lost the original copy time", age, d.Copy)
		}
		if p := r.view(); p.MailboxSeq != 3 || p.ReadSeq != 3 || p.SourceSeq != 3 {
			t.Fatalf("at age %s the library completed a wait: %+v", age, p)
		}
	}
	none[nativeclient.WritePosition](t, r.host(d.Ticket, nativeclient.HostWait))
}

func TestGoVAfterCrashAnUnknownAnswerEndsNothingInTheMachine(t *testing.T) {
	t.Parallel()
	t.Run("report", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(10))
		id, p := inheritedOffer(r).Request.Request, inheritedMailbox(t, r, "predecessor")
		r.live(inheritedGapItem(r, id, p, 20, 0))
		g := one[nativeclient.ReportGap](t, inheritedResult(r, id, []native.PredecessorSeq{{Session: "predecessor", LastSeq: 20}}, ""))
		effects := r.host(g.Ticket, nativeclient.HostOutcome("expired"))
		none[nativeclient.SendDeadLetter](t, effects)
		none[nativeclient.SendInherited](t, effects)
		one[nativeclient.ReportGap](t, r.fire(nativeclient.TimerHost, r.armedAt(effects, nativeclient.TimerHost)))
	})
	t.Run("message", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, activatedAt(3))
		r.settle()
		d := one[nativeclient.Deliver](t, r.live(r.liveCopy(4, 3)))
		effects := r.host(d.Ticket, nativeclient.HostOutcome("expired"))
		none[nativeclient.SendDeadLetter](t, effects)
		none[nativeclient.WritePosition](t, effects)
		one[nativeclient.Deliver](t, r.fire(nativeclient.TimerHost, r.armedAt(effects, nativeclient.TimerHost)))
	})
}
