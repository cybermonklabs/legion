//go:build natslive

package scan_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// An end of a session whose mark's record write is in flight waits in the end retry list until the
// write's outcome, and then applies against the record that outcome leaves: the owner's end (a),
// taken while the create's record put is held, is answered only once the put lands, and the record
// then reads ended; taken while a create's put whose answer was lost is sent again, it stays in the
// retry list while the record reads absent and applies once a resend is answered. Under a
// written-back view with a live head, the end reader held until the mark's replay has decided it,
// that replay writes the record ended by the stored end and is the fence: the end key read after it
// changes nothing.
func TestAnEndOfAPendingSessionWaitsForTheWrite(t *testing.T) {
	t.Parallel()
	t.Run("the mark's record put held", endWaitsForAHeldPut)
	t.Run("the mark's put sent again", endWaitsForAResentPut)
	t.Run("the live-head replay before the end reader", endAfterTheLiveHeadReplay)
}

func endWaitsForAHeldPut(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_end_pending", 0)
	w.owned(t, sid, ctxN(1), 1)
	hooks := fanouttest.NewMarkHooks()
	cfg := marksOn()
	cfg.StoreHooks = hooks.Hooks()
	w.startMarked(t, w.marksConfig("fanout-a", cfg))
	hold := hooks.HoldRecordWrite(sid)
	id, _ := w.mark(t, sid, 1, 1)
	testwait.Receive(t, "the mark's record put to be held", hold.Held())
	w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
	w.requireNoEndAnswer(t, "while the mark's record put is held", sid, ownerEndKey(t, sid), 2*time.Second)
	if _, _, ok := w.record(t, sid); ok {
		t.Fatalf("while the mark's record put is held a record stands")
	}
	hold.Release()
	if answer := w.awaitAnswer(t, sid, id); answer.Applied == nil {
		t.Errorf("the mark is answered %+v, want applied", answer)
	}
	if answer := w.awaitEndAnswer(t, sid, ownerEndKey(t, sid)); !endedBy(answer, native.MarkEndCaseA, 1) {
		t.Errorf("the end (a) is answered %+v, want ended (a) at N 1", answer)
	}
	w.awaitEnded(t, sid, native.MarkEndCaseA, 1)
}

func endWaitsForAResentPut(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_end_resent", 0)
	c := w.owned(t, sid, ctxN(1), 1)
	scripts := newPutScripts()
	unknown := store.Unknown{Err: errAnswerLost}
	script := scripts.set(sid, &putScript{write: copyOnly(unknown, nil), every: unknown})
	cfg := w.marksConfig("fanout-a", marksOn())
	cfg.MarksHooks = scripts.hooks()
	p := w.startMarked(t, cfg)
	w.awaitRegistered(t, c)
	id, _ := w.mark(t, sid, 1, 1)
	testwait.Until(t, "the mark's first put sent and its view pending on it", func() (marks.Pending, bool) {
		pending := p.MarkPending(sid)
		_, own := pending.(marks.PendingOwnPut)
		return pending, own && script.count(askedWrite) == 1
	})
	w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
	w.requireNoEndAnswer(t, "while the mark's put is sent again", sid, ownerEndKey(t, sid), 3*time.Second)
	if rec, _, ok := w.record(t, sid); ok {
		t.Fatalf("while the mark's put is sent again the record %+v stands, want none", rec)
	}
	if err := script.land(testnats.Context(t)); err != nil {
		t.Fatalf("land the mark's put: %v", err)
	}
	if answer := w.awaitAnswer(t, sid, id); answer.Applied == nil {
		t.Errorf("the mark is answered %+v, want applied", answer)
	}
	if answer := w.awaitEndAnswer(t, sid, ownerEndKey(t, sid)); !endedBy(answer, native.MarkEndCaseA, 1) {
		t.Errorf("the end (a) is answered %+v, want ended (a) at N 1", answer)
	}
	w.awaitEnded(t, sid, native.MarkEndCaseA, 1)
}

func endAfterTheLiveHeadReplay(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_end_after_replay", 0)
	w.owned(t, sid, ctxN(1), 1)
	owner := fanouttest.NewOwner(t, w.rig, 2, fanouttest.OwnerOptions{})
	cfg := marksOn()
	release := holdEndReader(cfg)
	p := w.startMarked(t, w.marksConfig("fanout-a", cfg))
	t.Cleanup(release)
	at := protocol.Position{StreamID: w.notifications, Seq: 1}
	written := native.MarkPending{
		Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: 1, N: 1, PublicationID: hexOf(make([]byte, 16)),
		Lane: native.OwnerWakePrefix + nativeaccounts.RigOwner, Source: native.MarkPosition{StreamID: at.StreamID, Seq: at.Seq}, MarkedAt: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC),
	}
	setWrittenBack(t, p, sid, written)
	if _, err := owner.End(within(t, 10*time.Second), sid, native.MarkEndCaseA, 1, 1); err != nil {
		t.Fatalf("the owner's end (a) of N 1: %v", err)
	}
	id, _ := w.mark(t, sid, 1, 1)
	if answer := w.awaitAnswer(t, sid, id); answer.Ended == nil || *answer.Ended != (native.MarkEndReport{Case: native.MarkEndCaseA, N: 1}) {
		t.Fatalf("the replay is answered %+v, want ended by the end (a) at N 1", answer)
	}
	rec, revision, ok := w.record(t, sid)
	if !ok || rec.Ended == nil || rec.Ended.Case != native.MarkEndCaseA || rec.Ended.N != 1 || rec.Source != written.Source {
		t.Fatalf("after the replay the record is %+v (found %t), want the written-back mark ended by the end (a) at N 1", rec, ok)
	}
	release()
	if answer := w.awaitEndAnswer(t, sid, ownerEndKey(t, sid)); !endedBy(answer, native.MarkEndCaseA, 1) {
		t.Errorf("the end (a) is answered %+v, want ended (a) at N 1", answer)
	}
	time.Sleep(2 * time.Second)
	if _, now, _ := w.record(t, sid); now != revision {
		t.Errorf("once the end reader read the end key the record is at %d, want it left at %d, the replay's write", now, revision)
	}
}

// A written-back pending view (PendingWrittenBack), over a record at a known revision and over
// none, takes a stored end of its N, the owner's end (a) or the operator's .op end: the end writes
// the written-back mark's record ended at the view's revision, copy first, and EndPending is
// called; an end of another N waits.
func TestAWrittenBackPendingViewTakesAnEndOfItsN(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	type row struct {
		name     string
		sid      string
		over     bool
		operator bool
	}
	rows := []*row{{name: "over a record, the owner's end", over: true}, {name: "over a record, the operator's end", over: true, operator: true}, {name: "over none, the owner's end"}, {name: "over none, the operator's end", operator: true}}
	for i, r := range rows {
		r.sid = w.sessionIn(t, "ses_wb_end_"+string(rune('a'+i)), 0)
		w.owned(t, r.sid, ctxN(i+1), 1)
	}
	seam := &scan.RecordingPendingSeam{}
	cfg := marksOn()
	cfg.Pending = seam
	p := w.startMarked(t, w.marksConfig("fanout-a", cfg))
	at := protocol.Position{StreamID: w.notifications, Seq: 1}
	pendingN := map[string]uint64{}
	for _, r := range rows {
		written := native.MarkPending{
			Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: 1, N: 1, PublicationID: hexOf(make([]byte, 16)),
			Lane: native.OwnerWakePrefix + nativeaccounts.RigOwner, Source: native.MarkPosition{StreamID: at.StreamID, Seq: at.Seq}, MarkedAt: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC),
		}
		var revision uint64
		if r.over {
			w.plantRecord(t, r.sid, w.standingOf(1))
			_, revision, _ = w.record(t, r.sid)
			written.N = 2
		}
		pendingN[r.sid] = written.N
		p.SetMarkView(r.sid, protocol.PendingView{Kind: marks.PendingWrittenBack{Mark: written, Revision: revision}}, &at)
		testwait.Until(t, r.name+": the written-back view to stand pending", func() (marks.Pending, bool) {
			pending := p.MarkPending(r.sid)
			_, ok := pending.(marks.PendingWrittenBack)
			return pending, ok
		})
	}
	other := rows[0]
	w.putOwnerEnd(t, other.sid, native.MarkEndCaseA, 1, 9)
	w.requireNoEndAnswer(t, "an end of another N under the written-back view", other.sid, ownerEndKey(t, other.sid), 2*time.Second)
	if _, ok := p.MarkPending(other.sid).(marks.PendingWrittenBack); !ok {
		t.Fatalf("after an end of another N the view is %+v, want it still pending on its write-back", p.MarkPending(other.sid))
	}
	for _, r := range rows {
		n := pendingN[r.sid]
		key, endCase := ownerEndKey(t, r.sid), native.MarkEndCaseA
		if r.operator {
			key, endCase = opEndKey(t, r.sid), native.MarkEndCaseB
			w.putOpEnd(t, r.sid, 1, n)
		} else {
			w.putOwnerEnd(t, r.sid, native.MarkEndCaseA, 1, n)
		}
		if answer := w.awaitEndAnswer(t, r.sid, key); !endedBy(answer, endCase, n) {
			t.Errorf("%s: the end is answered %+v, want ended (%s) at N %d", r.name, answer, endCase, n)
		}
		rec := w.awaitEnded(t, r.sid, endCase, n)
		if rec.N != n {
			t.Errorf("%s: the record is %+v, want the written-back mark of N %d ended", r.name, rec, n)
		}
		if c, ok := w.copyOf(t, r.sid); !ok || c.Record == nil || c.Record.Version != rec.Version {
			t.Errorf("%s: the copy is %+v (found %t), want the ended record's copy", r.name, c, ok)
		}
		testwait.Until(t, r.name+": EndPending once the end is written", func() ([]scan.PendingCall, bool) {
			calls := seam.Calls()
			return calls, slices.Contains(calls, scan.PendingCall{Sid: r.sid, End: true})
		})
	}
}

// An older binding's end (b), held from the ends step by its reader until a newer binding's mark
// has taken the standing record, writes the record standing with the end's entry, its copy first,
// requests the old binding's snapshot retirements, answers ended and writes its answered key; a
// reader not held delivers the end before the mark, and the end ends the old binding's record.
func TestAnOlderEndBBesideATakeLeavesTheRecordStanding(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{true, false} {
		t.Run(map[bool]string{true: "the reader held until the take", false: "the reader not held"}[held], func(t *testing.T) {
			t.Parallel()
			w := startMarksWorld(t, fanouttest.Options{})
			sid := w.sessionIn(t, "ses_beside_take", 0)
			old := w.owned(t, sid, ctxN(1), 1)
			w.owned(t, sid, ctxN(2), 2)
			cfg := marksOn()
			release := func() {}
			if held {
				release = holdEndReader(cfg)
			}
			w.startMarked(t, w.marksConfig("fanout-a", cfg))
			t.Cleanup(release)
			if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
				t.Fatalf("the mark of binding 1 is answered %+v, want applied", answer)
			}
			w.putOwnerEnd(t, sid, native.MarkEndCaseB, 1, 1)
			if !held {
				w.awaitEnded(t, sid, native.MarkEndCaseB, 1)
				return
			}
			if answer := w.markAnswered(t, sid, 2, 1); answer.Applied == nil {
				t.Fatalf("the newer binding's mark is answered %+v, want applied: it takes the record", answer)
			}
			release()
			if answer := w.awaitEndAnswer(t, sid, ownerEndKey(t, sid)); !endedBy(answer, native.MarkEndCaseB, 1) {
				t.Errorf("the older end (b) is answered %+v, want ended (b) at N 1", answer)
			}
			rec := testwait.Until(t, "the older end (b)'s entry in the standing record", func() (native.MarkRecord, bool) {
				rec, _, ok := w.record(t, sid)
				return rec, ok && slices.ContainsFunc(rec.PriorEnds, func(e native.MarkPriorEnd) bool {
					return e.Case == native.MarkEndCaseB && e.BindingGeneration == 1 && e.N == 1
				})
			})
			if rec.Ended != nil || rec.BindingGeneration != 2 {
				t.Errorf("after the older end (b) the record is %+v, want the newer binding's mark standing", rec)
			}
			if c, ok := w.copyOf(t, sid); !ok || c.Record == nil || c.Record.Version != rec.Version {
				t.Errorf("the copy is %+v (found %t), want the record's own, written first", c, ok)
			}
			testwait.Until(t, "the old binding's retirement request", func() (map[string][]uint64, bool) {
				got := w.retirementsOf(t, sid)
				return got, len(got[old.Ctx]) > 0
			})
			key, _ := native.MarkEndKey(nativeaccounts.RigOwner, sid, false)
			if _, ok := w.fanoutKey(t, native.AnsweredKeyPrefix+strings.TrimPrefix(key, native.EndKeyPrefix)); !ok {
				t.Errorf("no answered key stands for the older end (b)")
			}
		})
	}
}
