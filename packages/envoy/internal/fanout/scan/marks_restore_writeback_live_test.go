//go:build natslive

package scan_test

import (
	"slices"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// latePut sends rec as a deposed owner's record put of sid expecting revision last, as an old
// process's put held past its timeout reaches envoy_session_marks after the owner it served is gone,
// and answers the stream's answer.
func (w *marksWorld) latePut(t *testing.T, sid string, rec native.MarkRecord, last uint64) error {
	t.Helper()
	value, err := native.EncodeMarkRecord(rec)
	if err != nil {
		t.Fatalf("encode the late record of %s: %v", sid, err)
	}
	msg := &natsgo.Msg{
		Subject: "$KV." + native.MarksBucket + "." + native.MarkRecordKeyPrefix + sid, Data: value,
		Header: natsgo.Header{jetstream.ExpectedLastSubjSeqHeader: []string{strconv.FormatUint(last, 10)}},
	}
	_, err = w.ops.JetStream("KV_"+native.MarksBucket).PublishMsg(testnats.Context(t), msg)
	return err
}

// requireCallWithin fails the test unless seam takes call within d.
func requireCallWithin(t *testing.T, what string, seam *scan.RecordingPendingSeam, call scan.PendingCall, d time.Duration) {
	t.Helper()
	for deadline := time.Now().Add(d); !slices.Contains(seam.Calls(), call); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Errorf("%s: the pending seam took %+v, want %+v", what, seam.Calls(), call)
			return
		}
	}
}

// sameMark reports whether a and b are one write of one mark: its N, publication id, version and
// term.
func sameMark(a, b native.MarkRecord) bool {
	return a.N == b.N && a.PublicationID == b.PublicationID && a.Version == b.Version && a.Term == b.Term
}

// awaitSettled waits until the reconcile reports session sid settled on settled, which its
// ReconcileSettled hook fills.
func awaitSettled(t *testing.T, settled <-chan string, sid string) {
	t.Helper()
	testwait.Until(t, "the reconcile to settle "+sid, func() (string, bool) {
		for {
			select {
			case got := <-settled:
				if got == sid {
					return got, true
				}
			default:
				return "", false
			}
		}
	})
}

// settledInto is a ReconcileSettled hook that puts each settled session on settled, dropping it
// where the channel is full.
func settledInto(settled chan<- string) func(string) {
	return func(sid string) {
		select {
		case settled <- sid:
		default:
		}
	}
}

// A first mark created while the activation's reconcile runs keeps its copy and record: the
// reconcile lists the create's copy, which holds this activation's term, while the create's record
// write is still held, and leaves it as written, so the record lands beside its own copy; and a
// later repair of envoy_session_marks alone from a backup taken before the mark writes that record
// forward from the copy, so the mark stands.
func TestAMarkDuringThePlainStartReconcileKeepsItsCopy(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_during_reconcile", 0)
	w.owned(t, sid, ctxN(1), 1)
	snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)

	hooks := fanouttest.NewMarkHooks()
	listing := newSeamHold(t)
	settled := make(chan string, 16)
	marksCfg := marksOn()
	marksCfg.StoreHooks = hooks.Hooks()
	cfg := w.marksConfig("fanout-a", marksCfg)
	cfg.MarksHooks.BeforeMarkcopyListing = listing.wait
	cfg.MarksHooks.ReconcileSettled = settledInto(settled)
	a := w.activate(t, 0, cfg, 0)
	awaitGate(t, a.Partition)
	listing.await(t, "the reconcile's markcopy.* listing to be held")

	record := hooks.HoldRecordWrite(sid)
	id, _ := w.mark(t, sid, 1, 1)
	testwait.Receive(t, "the create's record write to be held", record.Held())
	created, ok := w.copyOf(t, sid)
	if !ok || created.Record == nil || created.Record.N != 1 {
		t.Fatalf("with its record write held the create's copy is %+v (found %t), want the create of N 1", created, ok)
	}
	listing.Release()
	awaitSettled(t, settled, sid)
	if c, ok := w.copyOf(t, sid); !ok || c.Record == nil || !sameMark(*c.Record, *created.Record) || c.Pending != nil || c.Prior != nil || c.Tombstone != nil {
		t.Errorf("once the reconcile settled the session the copy is %+v (found %t), want the create of N 1 left as this activation wrote it", c, ok)
	}
	if rec, _, ok := w.record(t, sid); ok {
		t.Errorf("with the create's record write held the record reads %+v, want none yet", rec)
	}
	record.Release()
	if answer := w.awaitAnswer(t, sid, id); answer.Applied == nil {
		t.Fatalf("the first mark is answered %+v, want applied", answer)
	}
	rec := w.awaitRecord(t, sid, 1)
	if c, ok := w.copyOf(t, sid); !ok || c.Record == nil || !sameMark(*c.Record, rec) || c.Pending != nil {
		t.Errorf("once the record landed the copy is %+v (found %t), want the record's copy %+v", c, ok, rec)
	}

	w.repairMarks(t, a.Partition, a.proxy, snap, fanouttest.RestoreMarksOptions{MarksAlone: true})
	got := testwait.Until(t, "the mark's record written forward after the repair", func() (native.MarkRecord, bool) {
		got, _, ok := w.record(t, sid)
		return got, ok
	})
	if got.Ended != nil || got.N != 1 || got.Version != rec.Version || got.PublicationID != rec.PublicationID {
		t.Errorf("after the repair the record reads %+v, want the mark of N 1 standing as it was applied", got)
	}
}

// crashedMark is one mark an owner crashes with: of c's session, at N n of binding.
type crashedMark struct {
	c          *fanouttest.HeadContext
	binding, n uint64
}

// crashedMarks are the owner holder's marks ms, each applied as far as its copy: each record put
// held past its timeout, each mark settled at the batch bound and the partition's checkpoint past
// them, the owner crashes before any resend, on a clock the test holds still, so no record put of
// them ever leaves. It answers the record each put held, which a test sends later as that owner's
// late put (latePut), and each mark's sequence, its P.
func (w *marksWorld) crashedMarks(t *testing.T, holder string, ms ...crashedMark) ([]native.MarkRecord, []uint64) {
	t.Helper()
	return w.crashMarks(t, holder, true, ms...)
}

// crashedBelow is the owner holder's mark of c's session at N n of binding, applied as far as its
// copy as crashedMarks has it, but with the partition's checkpoint left below it, so the next
// owner's rebuild replays it.
func (w *marksWorld) crashedBelow(t *testing.T, holder string, c *fanouttest.HeadContext, binding, n uint64) (native.MarkRecord, uint64) {
	t.Helper()
	recs, ps := w.crashMarks(t, holder, false, crashedMark{c: c, binding: binding, n: n})
	return recs[0], ps[0]
}

// crashMarks is crashedMarks, with the checkpoint past the marks where pastP and below them
// otherwise.
func (w *marksWorld) crashMarks(t *testing.T, holder string, pastP bool, ms ...crashedMark) ([]native.MarkRecord, []uint64) {
	t.Helper()
	hooks := fanouttest.NewMarkHooks()
	fake := clocktest.New(time.Now())
	marksCfg := marksOn()
	marksCfg.StoreHooks = hooks.Hooks()
	cfg := w.marksConfig(holder, marksCfg)
	cfg.Clock, cfg.CheckpointEvery = fake, 100*time.Millisecond
	a := w.activate(t, 0, cfg, 0)
	awaitGate(t, a.Partition)
	var ps []uint64
	for _, m := range ms {
		w.awaitRegistered(t, m.c)
		held := hooks.HoldRecordWritePastTheTimeout(m.c.SID)
		_, p := w.mark(t, m.c.SID, m.binding, m.n)
		testwait.Receive(t, "the record put of "+m.c.SID+"'s mark held past its timeout", held.Held())
		if pastP {
			a.BatchBoundReached(m.c.SID)
		}
		ps = append(ps, p)
	}
	if pastP {
		advanceUntil(t, fake, 20*time.Millisecond, "the crashing owner's checkpoint to pass its marks", func() (uint64, bool) {
			got := w.checkpoint(t, 0)
			return got, got >= slices.Max(ps)
		})
	} else if got := w.checkpoint(t, 0); got >= slices.Min(ps) {
		t.Fatalf("the crashing owner's checkpoint is at %d, want it below its marks from %d", got, slices.Min(ps))
	}
	var recs []native.MarkRecord
	for _, m := range ms {
		cp, ok := w.copyOf(t, m.c.SID)
		if !ok || cp.Record == nil || cp.Record.N != m.n {
			t.Fatalf("the crashing owner's copy of %s is %+v (found %t), want its mark of N %d", m.c.SID, cp, ok, m.n)
		}
		recs = append(recs, *cp.Record)
	}
	a.crash()
	for _, m := range ms {
		if rec, _, ok := w.record(t, m.c.SID); ok && rec.N == m.n {
			t.Fatalf("the crashed owner's record put of %s landed as %+v, want it never sent", m.c.SID, rec)
		}
	}
	return recs, ps
}

// crashedOne is crashedMarks of the one mark of c's session at N n of binding.
func (w *marksWorld) crashedOne(t *testing.T, holder string, c *fanouttest.HeadContext, binding, n uint64) (native.MarkRecord, uint64) {
	t.Helper()
	recs, ps := w.crashedMarks(t, holder, crashedMark{c: c, binding: binding, n: n})
	return recs[0], ps[0]
}

// A mark settled at the batch bound while its record put is held past its timeout, then a restart:
// the old process's copy of the create, of its term, is newer than the absent record, so the
// restart's reconcile writes it back to the key that holds pending alone and calls SetPending at its
// source through the views hand-off, and no absence retirement of the session follows while an
// unmarked session's context retires for absence. Past the bound nothing replays the mark: the
// owner's retry of that N decides it, writing the record at the revision the reconcile read, which
// calls EndPending, and the old process's late put, which expected no record, is refused; in a second
// run the late put lands first, and the partition's leader re-read of the record finds it, writes the
// copy from it, ends the pending view and sets the view from that record.
func TestAWriteBackPastTheBatchBoundKeepsTheSessionPending(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		landed bool
	}{
		{name: "decided by the owner's retry"},
		{name: "decided by the re-read that finds the late put", landed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startMarksWorld(t, fanouttest.Options{})
			sid, unmarked := w.sessionIn(t, "ses_past_bound", 0), w.sessionIn(t, "ses_past_bound_unmarked", 0)
			c := w.owned(t, sid, ctxN(1), 1)
			w.owned(t, unmarked, ctxN(1), 1)
			late, _ := w.crashedOne(t, "fanout-a", c, 1, 1)

			fake := clocktest.New(time.Now())
			seam := &scan.RecordingPendingSeam{}
			marksCfg := marksOn()
			marksCfg.Pending = seam
			cfg := w.marksConfig("fanout-a", marksCfg)
			cfg.Clock, cfg.CheckpointEvery = fake, 100*time.Millisecond
			restarted := w.activate(t, 0, cfg, 0)
			awaitGate(t, restarted.Partition)
			advanceUntil(t, fake, 100*time.Millisecond, "the restart's write-back of the create to stand pending", func() (marks.Pending, bool) {
				pending := restarted.MarkPending(sid)
				wb, ok := pending.(marks.PendingWrittenBack)
				return pending, ok && wb.Mark.N == 1 && wb.Revision == 0
			})
			if got, ok := w.copyOf(t, sid); !ok || got.Record != nil || got.Tombstone != nil || got.Pending == nil || got.Pending.N != 1 || got.Pending.Source != late.Source {
				t.Errorf("after the write-back the copy is %+v (found %t), want the key holding the create of N 1 as pending alone", got, ok)
			}
			requireCallWithin(t, "the write-back", seam, scan.PendingCall{Sid: sid, Pos: positionOf(late.Source)}, 2*time.Second)
			advanceUntil(t, fake, 6*time.Hour, "the unmarked session's context to retire for absence", func() (map[string][]uint64, bool) {
				got := w.retirementsOf(t, unmarked)
				return got, len(got) > 0
			})
			if got := w.retirementsOf(t, sid); len(got) > 0 {
				t.Errorf("while its view stands pending the session's contexts are requested to retire for absence: %v", got)
			}
			if pending, ok := restarted.MarkPending(sid).(marks.PendingWrittenBack); !ok {
				t.Errorf("past the absence bound the view is pending on %+v, want the written-back create", pending)
			}

			if !row.landed {
				if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
					t.Fatalf("the owner's retry of N 1 is answered %+v, want applied", answer)
				}
				requireCallWithin(t, "the owner's retry", seam, scan.PendingCall{Sid: sid, End: true}, 5*time.Second)
				rec, revision, ok := w.record(t, sid)
				if !ok || rec.N != 1 || rec.Term == late.Term || rec.Ended != nil {
					t.Fatalf("after the owner's retry the record is %+v (found %t), want the new owner's create of N 1", rec, ok)
				}
				if err := w.latePut(t, sid, late, 0); err == nil {
					t.Errorf("the old process's late put of the create landed, want it refused")
				}
				if got, now, ok := w.record(t, sid); !ok || now != revision || got.Term != rec.Term {
					t.Errorf("after the late put the record is %+v at %d (found %t), want the retry's record at %d", got, now, ok, revision)
				}
				return
			}
			if err := w.latePut(t, sid, late, 0); err != nil {
				t.Fatalf("the old process's late put of the create, with no record standing: %v", err)
			}
			advanceUntil(t, fake, time.Second, "EndPending at the re-read that finds the late put", func() ([]scan.PendingCall, bool) {
				return seam.Calls(), slices.Contains(seam.Calls(), scan.PendingCall{Sid: sid, End: true})
			})
			if got, ok := w.copyOf(t, sid); !ok || got.Record == nil || !sameMark(*got.Record, late) || got.Pending != nil {
				t.Errorf("after the re-read the copy is %+v (found %t), want the late put's record", got, ok)
			}
			if v, ok := restarted.MarkView(sid).(protocol.Standing); !ok || !sameMark(v.Record, late) {
				t.Errorf("after the re-read the view is %+v, want standing on the late put's record", restarted.MarkView(sid))
			}
		})
	}
}
