//go:build natslive

package scan_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A written-back pending view (PendingWrittenBack, set as a reconcile sets it) whose N the owner's
// end key names is ended by that end: a mark of that N writes the record ended by the end at the
// written-back view's revision, copy first, stores the end's answer, calls EndPending, and answers
// the mark not_owner where the session has no live head, or ended by that end where it has one.
func TestAWrittenBackPendingViewTakesItsStoredEnd(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		live bool
	}{{name: "no live head"}, {name: "a live head", live: true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := startMarksWorld(t, fanouttest.Options{})
			sid := w.sessionIn(t, "ses_written_back", 0)
			if row.live {
				w.owned(t, sid, ctxN(1), 1)
			} else {
				w.owned(t, w.sessionIn(t, "ses_bystander", 0), ctxN(1), 1)
			}
			owner := fanouttest.NewOwner(t, w.rig, 2, fanouttest.OwnerOptions{})
			seam := &scan.RecordingPendingSeam{}
			cfg := marksOn()
			cfg.Pending = seam
			p := w.startMarked(t, w.marksConfig("fanout-a", cfg))
			at := protocol.Position{StreamID: w.notifications, Seq: 1}
			written := native.MarkPending{
				Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: 1, N: 1, PublicationID: hexOf(make([]byte, 16)),
				Lane: native.OwnerWakePrefix + nativeaccounts.RigOwner, Source: native.MarkPosition{StreamID: at.StreamID, Seq: at.Seq}, MarkedAt: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC),
			}
			p.SetMarkView(sid, protocol.PendingView{Kind: marks.PendingWrittenBack{Mark: written}}, &at)
			testwait.Until(t, "the written-back view to stand pending", func() (marks.Pending, bool) {
				pending := p.MarkPending(sid)
				_, ok := pending.(marks.PendingWrittenBack)
				return pending, ok
			})
			if _, err := owner.End(within(t, 10*time.Second), sid, native.MarkEndCaseA, 1, 1); err != nil {
				t.Fatalf("the owner's end (a) of N 1: %v", err)
			}
			id, _ := w.mark(t, sid, 1, 1)
			answer := w.awaitAnswer(t, sid, id)
			switch {
			case row.live && (answer.Ended == nil || *answer.Ended != native.MarkEndReport{Case: native.MarkEndCaseA, N: 1}):
				t.Errorf("with a live head the mark is answered %+v, want ended by the end (a) at N 1", answer)
			case !row.live && (answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalNotOwner):
				t.Errorf("with no live head the mark is answered %+v, want refused: not_owner", answer)
			}
			rec, _, ok := w.record(t, sid)
			if !ok || rec.Ended == nil || rec.Ended.Case != native.MarkEndCaseA || rec.Ended.N != 1 || rec.N != 1 || rec.Source != written.Source {
				t.Errorf("the record is %+v (found %t), want the written-back mark ended by the end (a) at N 1", rec, ok)
			}
			if c, ok := w.copyOf(t, sid); !ok || c.Record == nil || c.Record.Ended == nil || c.Record.Version != rec.Version {
				t.Errorf("the copy is %+v (found %t), want the ended record's copy", c, ok)
			}
			if !slices.ContainsFunc(w.lane(t), func(m laneMessage) bool {
				a := m.msg.EndAnswer
				return a != nil && a.Session == sid && a.Echo.Case == native.MarkEndCaseA && a.Echo.N == 1 && a.Ended != nil
			}) {
				t.Errorf("the owner's lane holds no answer of the end (a) at N 1")
			}
			want := []scan.PendingCall{{Sid: sid, Pos: at}, {Sid: sid, End: true}}
			testwait.Until(t, "SetPending at the written-back view's P, then EndPending once the end is written", func() ([]scan.PendingCall, bool) {
				calls := seam.Calls()
				return calls, len(calls) >= 2 && slices.Equal(calls[:1], want[:1]) && calls[len(calls)-1] == want[1]
			})
		})
	}
}
