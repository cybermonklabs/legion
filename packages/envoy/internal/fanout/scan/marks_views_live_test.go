//go:build natslive

package scan_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// A takeover of a partition whose marked session's saved absence is past the bound owes that
// session's context no retirement at any tick before the new owner has loaded its marked views
// from their copies, with the setting on and with it off; once the views load, the standing mark
// keeps the context from retiring. Only the views' load is refused, on the storage connection; the
// start's reconcile, on the pinned connection, is held before it reads the session, since its
// settle would set the view on the core and hide a core that counts ticks before the views load.
func TestATakeoverLoadsTheViewsBeforeAnyTickCounts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		setting bool
	}{{name: "the setting on", setting: true}, {name: "the setting off"}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := startMarksWorld(t, fanouttest.Options{})
			sid := w.sessionIn(t, "ses_views", 0)
			c := w.owned(t, sid, ctxN(1), 1)
			fake := clocktest.New(time.Now())
			cfg := w.marksConfig("fanout-a", marksOn())
			cfg.Clock, cfg.CheckpointEvery = fake, 100*time.Millisecond
			a := w.activate(t, 0, cfg, 0)
			awaitGate(t, a.Partition)
			id, _ := w.mark(t, sid, 1, 1)
			if answer := w.awaitAnswer(t, sid, id); answer.Applied == nil {
				t.Fatalf("the mark is answered %+v, want applied", answer)
			}
			testwait.Until(t, "the former owner's saved absence of the marked context past the bound", func() (time.Duration, bool) {
				fake.Advance(time.Hour)
				absence := w.savedAbsence(t, sid, c.Ctx)
				return absence, absence > protocol.AbsenceLimit
			})
			retirements := native.RetirementRequestSubject(0)
			if n := len(w.messagesOn(t, bus.Stream, retirements)); n != 0 {
				t.Fatalf("the former owner requested %d retirements of the marked context, want none", n)
			}
			a.crash()

			marks := marksOn()
			marks.Setting = row.setting
			fakeB := clocktest.New(time.Now())
			cfgB := w.marksConfig("fanout-b", marks)
			cfgB.Clock, cfgB.CheckpointEvery = fakeB, 100*time.Millisecond
			settle := newSeamHold(t)
			cfgB.MarksHooks.BeforeReconcileSession = func(s string) {
				if s == sid {
					settle.wait()
				}
			}
			var refused *testnats.ReplacedAnswers
			w.startVia(t, cfgB, func(p *testnats.Proxy) {
				refused = p.RefuseRequests("$JS.API.STREAM.INFO.KV_"+topology.FanoutStateBucket, native.MarkCopyKeyPrefix)
			})
			testwait.Until(t, "the new owner's reads of its marked views to be refused", func() (int, bool) {
				fakeB.Advance(time.Minute)
				n := refused.Requests()
				return n, n >= 3
			})
			for range 10 {
				fakeB.Advance(time.Minute)
				time.Sleep(150 * time.Millisecond)
			}
			if n := len(w.messagesOn(t, bus.Stream, retirements)); n != 0 {
				t.Fatalf("before its views loaded the new owner requested %d retirements of the marked context, want none", n)
			}
			refused.Release()
			settle.Release()
			for range 10 {
				fakeB.Advance(time.Minute)
				time.Sleep(150 * time.Millisecond)
			}
			if n := len(w.messagesOn(t, bus.Stream, retirements)); n != 0 {
				t.Fatalf("with its views loaded the new owner requested %d retirements of the marked context, want none", n)
			}
		})
	}
}

// savedAbsence is the absence clock envoy_fanout's state holds for sid's context ctx.
func (w *marksWorld) savedAbsence(t *testing.T, sid, ctx string) time.Duration {
	t.Helper()
	stream, key := "KV_"+topology.FanoutStateBucket, "$KV."+topology.FanoutStateBucket+"."+store.ContextPrefix(0)+sid+"."+ctx
	msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, key)
	if err != nil {
		return 0
	}
	state, err := listenerwire.DecodeFanout[listenerwire.FanoutContextState](msg.Data)
	if err != nil {
		t.Fatalf("decode %s's context state: %v", sid, err)
	}
	return time.Duration(state.AbsenceMs) * time.Millisecond
}
