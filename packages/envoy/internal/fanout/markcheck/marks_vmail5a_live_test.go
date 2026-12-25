//go:build natslive

package markcheck

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// marks-v-mail (5a): end a mark by (a) when the session has been without presence for longer than
// fan-out's absence bound, and let the session register again within that bound after the end.
// Also end a second session's mark by (a) when it has been without presence longer than fan-out's
// absence bound, and keep it without presence after the end. Pass: the contexts are kept and the
// session's registration finds them, and the second session's contexts retire once fan-out's
// absence bound has passed since the end's application, not before.
func TestMarksVMail5a(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	ctx := testnats.Context(t)

	const returns, stays = "ses_long_absent_returns", "ses_long_absent_stays"
	contexts := map[string][]*fanouttest.HeadContext{
		returns: {r.Context(returns, 1, 1), r.Context(returns, 2, 1)},
		stays:   {r.Context(stays, 1, 1), r.Context(stays, 2, 1)},
	}
	var lastPresence time.Time
	for _, sid := range []string{returns, stays} {
		for _, c := range contexts[sid] {
			c.Register()
			r.AwaitItems(t, "the registration", c, native.MarkerRegistration)
		}
		fanouttest.PutPresence(t, r.Ops, sid, "instance-a")
		lastPresence = time.Now()
		if answer := r.AwaitAnswer(t, sid, first(r.Mark(t, sid, 1, 1))); answer.Applied == nil {
			t.Fatalf("the mark of %s is answered %+v, want applied", sid, answer.MarkAnswer)
		}
	}
	absentPast := lastPresence.Add(r.Settings.AbsenceBound + absenceSlack)
	testwait.Span(t, time.Until(absentPast), "both marked sessions stay without presence past fan-out's absence bound")
	for _, sid := range []string{returns, stays} {
		requireNoRetirement(t, r, "while marked and without presence past fan-out's absence bound", sid, contextIDs(contexts[sid])...)
	}

	ended := map[string]native.MarkRecord{}
	for _, sid := range []string{returns, stays} {
		if _, err := r.Owner.End(ctx, sid, native.MarkEndCaseA, 1, 1); err != nil {
			t.Fatalf("the owner's end (a) of %s: %v", sid, err)
		}
		requireEnded(t, "the owner's removal after a long absence", endAnswered(t, r, "the owner's removal", sid, endKey(t, sid, false), native.MarkEndCaseA, 1), native.MarkEndCaseA, 1)
		ended[sid] = endedAt(t, r, "the owner's removal after a long absence", sid, native.MarkEndCaseA, 1)
		if sid == returns {
			for _, c := range contexts[returns] {
				c.Register()
			}
			defer keepPresent(t, r, returns)()
			if since := time.Since(ended[returns].Ended.At); since >= r.Settings.AbsenceBound {
				t.Fatalf("%s registered again %s after its end, not within fan-out's absence bound %s", returns, since, r.Settings.AbsenceBound)
			}
		}
	}

	for _, c := range contexts[stays] {
		requireRetiredAtBound(t, r, "the session that stays without presence after its end (a)", c, ended[stays].Ended.At)
	}
	if wait := time.Until(ended[returns].Ended.At.Add(r.Settings.AbsenceBound + absenceSlack)); wait > 0 {
		testwait.Span(t, wait, "the returned session owes no retirement past fan-out's absence bound after its end")
	}
	requireNoRetirement(t, r, "the session that registered again within fan-out's absence bound after its end", returns, contextIDs(contexts[returns])...)
	for _, c := range contexts[returns] {
		if value, kept := r.Kept(t, c); !kept {
			t.Errorf("%s's context %s, which its registration after the end found, has the value %+v; want it kept registered", returns, c.Ctx, value)
		}
	}
}

// contextIDs are the ids of contexts.
func contextIDs(contexts []*fanouttest.HeadContext) []string {
	out := make([]string, len(contexts))
	for i, c := range contexts {
		out[i] = c.Ctx
	}
	return out
}
