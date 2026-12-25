//go:build natslive

package scan_test

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// unreadableStore is a marks store that answers the reads of the copies of copies and the records
// of records as keys the stream lists and cannot read, until readable is set.
type unreadableStore struct {
	scan.MarkStore
	copies, records map[string]bool
	readable        *atomic.Bool
}

func (s unreadableStore) unreadable(what, key string) error {
	return fmt.Errorf("%w: the test reads %s %s as listed and unreadable", store.ErrKeyUnavailable, what, key)
}

func (s unreadableStore) ReadFanoutKey(ctx context.Context, key string) (store.FanoutKey, error) {
	if sid, ok := strings.CutPrefix(key, native.MarkCopyKeyPrefix); ok && s.copies[sid] && !s.readable.Load() {
		return store.FanoutKey{}, s.unreadable("the copy", key)
	}
	return s.MarkStore.ReadFanoutKey(ctx, key)
}

func (s unreadableStore) Record(ctx context.Context, sid string) (store.Record, error) {
	if s.records[sid] && !s.readable.Load() {
		return store.Record{}, s.unreadable("the record", sid)
	}
	return s.MarkStore.Record(ctx, sid)
}

func (s unreadableStore) ReadRecordsUpTo(ctx context.Context, sids []string, upTo uint64) (map[string]store.Record, error) {
	records, err := s.MarkStore.ReadRecordsUpTo(ctx, sids, upTo)
	if err == nil && !s.readable.Load() {
		for sid := range s.records {
			if _, ok := records[sid]; ok {
				records[sid] = store.Record{StreamID: records[sid].StreamID}
			}
		}
	}
	return records, err
}

// A session whose key the reconcile lists and cannot read holds only itself: under a new identity
// of envoy_fanout alone, a session whose restored copy holds an ended mark with no record beside it
// and a session whose standing record cannot be read are each held in markheld.<sid>, under that
// change, and in held.<sid>, nothing acts on either, and the partition still records its gate, so
// marks-reconciled names the current identities; once each key reads, each is settled by its stored
// change, though the identity records then match: the ended copy becomes a tombstone with no record
// written back, the standing mark stands, and both markers go. Under a new identity of
// envoy_session_marks, a record that cannot be read while the others are written forward:
// held.<sid> stands before the gate is recorded and while reconcile-gen is ended and
// marks-reconciled names the new identity; once the record reads, it is written forward from its
// copy and both markers go; with the held session's owner paused before its held.<sid> create,
// reconcile-gen stays not ended and no gate is recorded until the owner goes on. A session held
// under envoy_fanout alone and kept unreadable through a repair of envoy_session_marks is held
// again under the change of both stores, its held.<sid> created again, and its live copy written
// forward once it reads; where its mark ended and its record went after envoy_fanout's backup, the
// live restored copy becomes a tombstone and no record is written forward; and where its restored
// copy is a tombstone above the version of a later standing record the repair's backup holds, the
// record stands and the copy is rewritten from it.
func TestAnUnreadableSessionKeyHoldsOnlyItsSession(t *testing.T) {
	t.Parallel()
	t.Run("envoy_fanout alone, a copy and a record unreadable", unreadableUnderFanoutAlone)
}

func TestAnUnreadableSessionKeyHoldsOnlyItsSessionUnderANewIdentityOfEnvoySessionMarks(t *testing.T) {
	t.Parallel()
	t.Run("a record unreadable under a new identity of envoy_session_marks", func(t *testing.T) { unreadableUnderMarks(t, false) })
}

func TestAnUnreadableSessionKeyHoldsOnlyItsSessionWhileItsOwnerPausedBeforeItsHeldCreate(t *testing.T) {
	t.Parallel()
	t.Run("the held session's owner paused before its held create", func(t *testing.T) { unreadableUnderMarks(t, true) })
}

func TestAnUnreadableSessionKeyHoldsOnlyItsSessionThroughARepairOfEnvoySessionMarks(t *testing.T) {
	t.Parallel()
	t.Run("held under envoy_fanout, kept unreadable through a repair of envoy_session_marks", unreadableThroughARepair)
}

func TestAnUnreadableSessionKeyHoldsOnlyItsSessionOfAnEndedMarkThroughARepair(t *testing.T) {
	t.Parallel()
	t.Run("an ended mark's live restored copy held through a repair", unreadableEndedThroughARepair)
}

func TestAnUnreadableSessionKeyHoldsOnlyItsSessionOfARestoredTombstoneThroughARepair(t *testing.T) {
	t.Parallel()
	t.Run("a restored tombstone above a later record held through a repair", unreadableTombstoneThroughARepair)
}

// unreadableUnderFanoutAlone is the row of a new identity of envoy_fanout alone.
func unreadableUnderFanoutAlone(t *testing.T) {
	w := startMarksWorld(t, fanouttest.Options{})
	ended, standing := w.sessionIn(t, "ses_unread_copy", 0), w.sessionIn(t, "ses_unread_record", 0)
	w.owned(t, ended, ctxN(1), 1)
	w.owned(t, standing, ctxN(1), 1)
	endedCopy := standingRecord(w.notifications, 1, 1)
	endedCopy.Ended = &native.MarkEnded{Case: native.MarkEndCaseA, N: 1, Applied: endedCopy.Source, At: endedCopy.MarkedAt, Snapshot: native.MarkPosition{StreamID: "RECORDS1", Seq: 1}}
	endedCopy.Version = 2
	w.putCopy(t, ended, native.MarkCopy{Record: &endedCopy})
	rec := w.listedRecord(t, standing)
	snap := fanouttest.SnapshotBucket(t, w.ops, native.FanoutBucket)
	identity := id.New()
	fanouttest.RestoreBucket(t, w.ops, native.FanoutBucket, snap, 1, identity, "restore-fanout-"+identity)

	var readable atomic.Bool
	cfg := w.marksConfig("fanout-a", marksOn())
	cfg.MarksHooks.MarkStore = func(_ uint32, s scan.MarkStore) scan.MarkStore {
		return unreadableStore{MarkStore: s, copies: map[string]bool{ended: true}, records: map[string]bool{standing: true}, readable: &readable}
	}
	p := w.startPartition(t, 0, cfg, 0)
	for sid, want := range map[string]string{ended: native.MarkFanoutRecordAbsent, standing: native.MarkFanoutRecordUnread} {
		held := testwait.Until(t, "markheld."+sid+" under the change of envoy_fanout", func() (native.MarkHeld, bool) {
			value, ok := w.fanoutKey(t, native.MarkHeldKeyPrefix+sid)
			if !ok {
				return native.MarkHeld{}, false
			}
			h, err := native.DecodeMarkHeld(value)
			return h, err == nil
		})
		if held.Changed != native.MarkHeldChangeFanout || held.FanoutRecord != want {
			t.Errorf("markheld.%s holds %+v, want the change of envoy_fanout with fanout_record %s", sid, held, want)
		}
		testwait.Until(t, "held."+sid, func() (bool, bool) {
			_, ok := w.marksKey(t, native.HeldKeyPrefix+sid)
			return ok, ok
		})
	}
	fanout := w.streamIdentity(t, "KV_"+native.FanoutBucket)
	testwait.Until(t, "marks-reconciled to name the current identities while both sessions are held", func() (native.MarksReconciled, bool) {
		m, ok := w.reconciled(t)
		return m, ok && m.FanoutStreamID == fanout && m.MarksStreamID != "" && m.Generation > 0
	})
	awaitGate(t, p)
	if _, _, ok := w.record(t, ended); ok {
		t.Errorf("while its copy cannot be read a record of %s was written", ended)
	}

	readable.Store(true)
	testwait.Until(t, "the ended copy to become a tombstone", func() (native.MarkCopy, bool) {
		c, ok := w.copyOf(t, ended)
		return c, ok && c.Tombstone != nil
	})
	if got, _, ok := w.record(t, ended); ok {
		t.Errorf("settling %s by the change of envoy_fanout wrote the record %+v back, want none", ended, got)
	}
	for _, sid := range []string{ended, standing} {
		testwait.Until(t, "markheld."+sid+" and held."+sid+" to go", func() (bool, bool) {
			_, markheld := w.fanoutKey(t, native.MarkHeldKeyPrefix+sid)
			_, held := w.marksKey(t, native.HeldKeyPrefix+sid)
			return markheld || held, !markheld && !held
		})
	}
	if got, _, ok := w.record(t, standing); !ok || got.Ended != nil || got.Version != rec.Version {
		t.Errorf("the standing mark reads %+v (found %t), want it standing as it was", got, ok)
	}
}

// unreadableThroughARepair is a session held under a new identity of envoy_fanout alone, its copy
// unreadable and its record standing, kept unreadable through a repair of envoy_session_marks from
// a backup that lacks the record and holds no held.<sid>: the repair's reconcile rewrites the stored
// change to a change of both stores and creates held.<sid> again before the gate, and once the copy
// reads the record is written forward from it.
func unreadableThroughARepair(t *testing.T) {
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_unread_union", 0)
	w.owned(t, sid, ctxN(1), 1)
	marksSnap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
	rec := w.listedRecord(t, sid)
	fanoutSnap := fanouttest.SnapshotBucket(t, w.ops, native.FanoutBucket)
	identity := id.New()
	fanouttest.RestoreBucket(t, w.ops, native.FanoutBucket, fanoutSnap, 1, identity, "restore-fanout-"+identity)
	var readable atomic.Bool
	cfg := w.marksConfig("fanout-a", marksOn())
	cfg.MarksHooks.MarkStore = func(_ uint32, s scan.MarkStore) scan.MarkStore {
		return unreadableStore{MarkStore: s, copies: map[string]bool{sid: true}, readable: &readable}
	}
	clk := runPaced(t)
	cfg.Clock = clk
	a := w.activate(t, 0, cfg, 0)
	markheld := func() (native.MarkHeld, bool) {
		value, ok := w.fanoutKey(t, native.MarkHeldKeyPrefix+sid)
		if !ok {
			return native.MarkHeld{}, false
		}
		h, err := native.DecodeMarkHeld(value)
		return h, err == nil
	}
	testwait.Until(t, "markheld."+sid+" under the change of envoy_fanout", func() (native.MarkHeld, bool) {
		h, ok := markheld()
		return h, ok && h.Changed == native.MarkHeldChangeFanout
	})
	awaitGate(t, a.Partition)

	marks := w.repairMarks(t, a.Partition, a.proxy, marksSnap, fanouttest.RestoreMarksOptions{MarksAlone: true})
	if h, ok := markheld(); !ok || h.Changed != native.MarkHeldChangeBoth {
		t.Errorf("after the repair's reconcile markheld.%s holds %+v (found %t), want the change of both stores", sid, h, ok)
	}
	if _, ok := w.marksKey(t, native.HeldKeyPrefix+sid); !ok {
		t.Errorf("marks-reconciled names the new identity %s while held.%s is absent, want it created again before the gate", marks, sid)
	}
	if got, _, ok := w.record(t, sid); ok {
		t.Errorf("while the copy cannot be read the record %+v stands, want none written", got)
	}

	letRead(&readable, clk)
	w.awaitRecord(t, sid, rec.N)
	if got, _, _ := w.record(t, sid); got.Ended != nil {
		t.Errorf("the record written forward reads %+v, want it standing from the live copy", got)
	}
	testwait.Until(t, "markheld."+sid+" and held."+sid+" to go", func() (bool, bool) {
		_, mh := w.fanoutKey(t, native.MarkHeldKeyPrefix+sid)
		_, h := w.marksKey(t, native.HeldKeyPrefix+sid)
		return mh || h, !mh && !h
	})
}

// letRead lets the unreadable key read and moves clk past the reconcile's wait between passes once
// its gate is open, five seconds, so its next read of the held session comes now.
func letRead(readable *atomic.Bool, clk *clocktest.Fake) {
	readable.Store(true)
	clk.Advance(5 * time.Second)
}

// heldThroughARepair restores envoy_fanout from fanoutSnap under a new identity and activates
// partition 0, on a paced clock, with sid's copy unreadable until the returned func lets it read
// (letRead); once sid is held under the change of envoy_fanout, it repairs envoy_session_marks alone
// from marksSnap and checks the stored change rewritten to the change of both stores and held.<sid>
// standing.
func (w *marksWorld) heldThroughARepair(t *testing.T, sid string, fanoutSnap, marksSnap fanouttest.BucketSnapshot) func() {
	t.Helper()
	identity := id.New()
	fanouttest.RestoreBucket(t, w.ops, native.FanoutBucket, fanoutSnap, 1, identity, "restore-fanout-"+identity)
	readable := new(atomic.Bool)
	cfg := w.marksConfig("fanout-a", marksOn())
	cfg.MarksHooks.MarkStore = func(_ uint32, s scan.MarkStore) scan.MarkStore {
		return unreadableStore{MarkStore: s, copies: map[string]bool{sid: true}, readable: readable}
	}
	clk := runPaced(t)
	cfg.Clock = clk
	a := w.activate(t, 0, cfg, 0)
	markheld := func() (native.MarkHeld, bool) {
		value, ok := w.fanoutKey(t, native.MarkHeldKeyPrefix+sid)
		if !ok {
			return native.MarkHeld{}, false
		}
		h, err := native.DecodeMarkHeld(value)
		return h, err == nil
	}
	testwait.Until(t, "markheld."+sid+" under the change of envoy_fanout", func() (native.MarkHeld, bool) {
		h, ok := markheld()
		return h, ok && h.Changed == native.MarkHeldChangeFanout
	})
	awaitGate(t, a.Partition)
	w.repairMarks(t, a.Partition, a.proxy, marksSnap, fanouttest.RestoreMarksOptions{MarksAlone: true})
	if h, ok := markheld(); !ok || h.Changed != native.MarkHeldChangeBoth {
		t.Errorf("after the repair's reconcile markheld.%s holds %+v (found %t), want the change of both stores", sid, h, ok)
	}
	if _, ok := w.marksKey(t, native.HeldKeyPrefix+sid); !ok {
		t.Errorf("after the repair's reconcile held.%s is absent, want it created again before the gate", sid)
	}
	return func() { letRead(readable, clk) }
}

// awaitMarkersGone waits until neither markheld.<sid> nor held.<sid> stands.
func (w *marksWorld) awaitMarkersGone(t *testing.T, sid string) {
	t.Helper()
	testwait.Until(t, "markheld."+sid+" and held."+sid+" to go", func() (bool, bool) {
		_, mh := w.fanoutKey(t, native.MarkHeldKeyPrefix+sid)
		_, h := w.marksKey(t, native.HeldKeyPrefix+sid)
		return mh || h, !mh && !h
	})
}

// unreadableEndedThroughARepair is a session whose mark ended and whose record went after
// envoy_fanout's backup, so its restored copy is live with no prior and no record beside it; the
// repair's backup lacks the record.
func unreadableEndedThroughARepair(t *testing.T) {
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_unread_ended", 0)
	w.owned(t, sid, ctxN(1), 1)
	marksSnap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
	rec := w.listedRecord(t, sid)
	fanoutSnap := fanouttest.SnapshotBucket(t, w.ops, native.FanoutBucket)
	tomb := native.MarkTombstone{Owner: rec.Owner, Actor: rec.Actor, BindingGeneration: rec.BindingGeneration, Case: native.MarkEndCaseA, N: rec.N, DeletedAt: time.Now(), Version: rec.Version + 1, Term: rec.Term}
	w.putCopy(t, sid, native.MarkCopy{Tombstone: &tomb})
	w.deleteKey(t, native.MarksBucket, native.MarkRecordKeyPrefix+sid)

	w.heldThroughARepair(t, sid, fanoutSnap, marksSnap)()
	testwait.Until(t, "the live restored copy to become a tombstone", func() (native.MarkCopy, bool) {
		c, ok := w.copyOf(t, sid)
		return c, ok && c.Tombstone != nil
	})
	w.awaitMarkersGone(t, sid)
	if got, _, ok := w.record(t, sid); ok {
		t.Errorf("settling %s wrote the record %+v forward, want none", sid, got)
	}
}

// unreadableTombstoneThroughARepair is a session whose restored copy is the tombstone of an ended
// mark, its version above that of the session's later standing record of a new binding, which the
// repair's backup holds.
func unreadableTombstoneThroughARepair(t *testing.T) {
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_unread_tomb", 0)
	w.owned(t, sid, ctxN(1), 1)
	tomb := native.MarkTombstone{Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: 1, Case: native.MarkEndCaseA, N: 1, DeletedAt: time.Now(), Version: 5, Term: native.MarkTerm{Counter: 1, StreamID: "FANOUT-OTHER"}}
	w.putCopy(t, sid, native.MarkCopy{Tombstone: &tomb})
	fanoutSnap := fanouttest.SnapshotBucket(t, w.ops, native.FanoutBucket)
	rec := standingRecord(w.notifications, 1, 1)
	rec.BindingGeneration, rec.Version = 2, 2
	w.putMarkRecord(t, sid, rec)
	w.putCopy(t, sid, native.MarkCopy{Record: &rec})
	marksSnap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)

	w.heldThroughARepair(t, sid, fanoutSnap, marksSnap)()
	testwait.Until(t, "the copy rewritten from the standing record", func() (native.MarkCopy, bool) {
		c, ok := w.copyOf(t, sid)
		return c, ok && c.Tombstone == nil && c.Record != nil && c.Record.Version == rec.Version
	})
	w.awaitMarkersGone(t, sid)
	if got, _, ok := w.record(t, sid); !ok || got.Ended != nil || got.Version != rec.Version || got.BindingGeneration != 2 {
		t.Errorf("the later record reads %+v (found %t), want it standing as it was", got, ok)
	}
}

// generationOf is reconcile-gen as envoy_session_marks' leader holds it.
func (w *marksWorld) generationOf(t *testing.T) native.ReconcileGen {
	t.Helper()
	value, ok := w.marksKey(t, native.ReconcileGenKey)
	if !ok {
		t.Fatalf("envoy_session_marks holds no %s", native.ReconcileGenKey)
	}
	g, err := native.DecodeReconcileGen(value)
	if err != nil {
		t.Fatalf("decode %s: %v", native.ReconcileGenKey, err)
	}
	return g
}

// unreadableUnderMarks is the row of a new identity of envoy_session_marks with one restored record
// that cannot be read, older than its session's copy, beside a record the repair lost; where paused,
// the held session's owner stops before its held.<sid> create until the test has seen
// reconcile-gen not ended and marks-reconciled not naming the new identity.
func unreadableUnderMarks(t *testing.T, paused bool) {
	w := startMarksWorld(t, fanouttest.Options{})
	held, lost := w.sessionIn(t, "ses_unread_marks", 0), w.sessionIn(t, "ses_unread_lost", 0)
	w.owned(t, held, ctxN(1), 1)
	w.owned(t, lost, ctxN(1), 1)
	var readable, armed atomic.Bool
	readable.Store(true)
	pause := newSeamHold(t)
	cfg := w.marksConfig("fanout-a", marksOn())
	cfg.MarksHooks.MarkStore = func(_ uint32, s scan.MarkStore) scan.MarkStore {
		return unreadableStore{MarkStore: s, records: map[string]bool{held: true}, readable: &readable}
	}
	cfg.MarksHooks.BeforeCreateHeld = func(s string) {
		if paused && s == held && armed.Load() {
			pause.wait()
		}
	}
	clk := runPaced(t)
	cfg.Clock = clk
	a := w.activate(t, 0, cfg, 0)
	awaitGate(t, a.Partition)
	if answer := w.markAnswered(t, held, 1, 1); answer.Applied == nil {
		t.Fatalf("the first mark of %s is answered %+v, want applied", held, answer)
	}
	snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
	for _, m := range []struct {
		sid string
		n   uint64
	}{{held, 2}, {lost, 1}} {
		if answer := w.markAnswered(t, m.sid, 1, m.n); answer.Applied == nil {
			t.Fatalf("the mark of %s at N %d is answered %+v, want applied", m.sid, m.n, answer)
		}
	}

	readable.Store(false)
	armed.Store(true)
	fanouttest.RestoreMarks(t, w.ops, snap, fanouttest.RestoreMarksOptions{Proxies: []*testnats.Proxy{a.proxy}, MarksAlone: true}).Lift()
	marks := w.streamIdentity(t, "KV_"+native.MarksBucket)
	if paused {
		pause.await(t, "the held session's owner to reach its held create")
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
			if g := w.generationOf(t); g.Ended {
				t.Fatalf("reconcile-gen reads %+v while the held session's owner has not created held.%s, want it not ended", g, held)
			}
			if m, ok := w.reconciled(t); ok && m.MarksStreamID == marks {
				t.Fatalf("marks-reconciled names the new identity while the held session's owner has not created held.%s", held)
			}
		}
		pause.Release()
	}
	w.awaitReconciled(t, a.Partition, marks)
	if _, ok := w.marksKey(t, native.HeldKeyPrefix+held); !ok {
		t.Errorf("marks-reconciled names the new identity while held.%s is absent, want it created before the gate", held)
	}
	if g := w.generationOf(t); !g.Ended {
		t.Errorf("once marks-reconciled names the new identity reconcile-gen reads %+v, want it ended", g)
	}
	if rec, _, ok := w.record(t, lost); !ok || rec.N != 1 || rec.Ended != nil {
		t.Errorf("the record the repair lost reads %+v (found %t), want it written forward standing", rec, ok)
	}

	letRead(&readable, clk)
	w.awaitRecord(t, held, 2)
	testwait.Until(t, "markheld."+held+" and held."+held+" to go", func() (bool, bool) {
		_, markheld := w.fanoutKey(t, native.MarkHeldKeyPrefix+held)
		_, heldKey := w.marksKey(t, native.HeldKeyPrefix+held)
		return markheld || heldKey, !markheld && !heldKey
	})
}

// putHeld puts held.<sid> into envoy_session_marks as the operator, as a restore brings one back or
// a deposed owner's late create leaves one.
func (w *marksWorld) putHeld(t *testing.T, sid string) {
	t.Helper()
	value, err := native.EncodeHeld(native.Held{})
	if err != nil {
		t.Fatal(err)
	}
	w.put(t, native.MarksBucket, native.HeldKeyPrefix+sid, value)
}

// Every held.<sid> is settled or swept: one that a restore brought back beside a session whose
// record and copy match, with no markheld.<sid>, is listed by the reconcile under the new identity,
// across every partition after mark.*, its session settled by its record and copy and the marker
// deleted by that settle, not left to the minute sweep; the same beside envoy_fanout started empty,
// the copy written from the record; one a deposed owner creates after the owner settled its session
// is deleted by the owner's minute sweep, outside any reconcile; and a deposed owner paused before
// its markheld.<sid> create until the new owner has settled the session has that create refused by
// the owner key, and creates no held.<sid>.
func TestEveryHeldMarkerIsSettledOrSwept(t *testing.T) {
	t.Parallel()
	t.Run("a held key a restore brought back", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_held_restored", 0)
		w.owned(t, sid, ctxN(1), 1)
		rec := w.listedRecord(t, sid)
		w.putHeld(t, sid)
		w.deleteKey(t, native.FanoutBucket, native.MarksIdentityKey)
		w.deleteKey(t, native.MarksBucket, native.FanoutIdentityKey)
		settled := make(chan string, 16)
		cfg := w.marksConfig("fanout-a", marksOn())
		cfg.MarksHooks.ReconcileSettled = settledInto(settled)
		w.activate(t, 0, cfg, 0)
		awaitSettled(t, settled, sid)
		if _, ok := w.marksKey(t, native.HeldKeyPrefix+sid); ok {
			t.Errorf("the reconcile settled %s with held.%s standing, want it deleted by the settle, not the minute sweep", sid, sid)
		}
		if got, _, ok := w.record(t, sid); !ok || got.Version != rec.Version {
			t.Errorf("the record is %+v (found %t), want it as it stood", got, ok)
		}
	})

	t.Run("envoy_fanout started empty beside a held key", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_held_empty", 0)
		w.owned(t, sid, ctxN(1), 1)
		rec := standingRecord(w.notifications, 1, 1)
		w.putMarkRecord(t, sid, rec)
		w.putHeld(t, sid)
		identity := id.New()
		fanouttest.RecreateBucket(t, w.ops, native.FanoutBucket, 1, identity, "recreate-fanout-"+identity)
		mc := marksOn()
		mc.MarksOnObject = newObjectStandIn(t, 200).reader(t, "gs://marks/on")
		settled := make(chan string, 16)
		cfg := w.marksConfig("fanout-a", mc)
		cfg.MarksHooks.ReconcileSettled = settledInto(settled)
		w.startMarked(t, cfg)
		awaitSettled(t, settled, sid)
		if _, ok := w.marksKey(t, native.HeldKeyPrefix+sid); ok {
			t.Errorf("the reconcile settled %s with held.%s standing, want it deleted by the settle, not the minute sweep", sid, sid)
		}
		if got, _, ok := w.record(t, sid); !ok || got.Version != rec.Version || got.Ended != nil {
			t.Errorf("the record is %+v (found %t), want it standing as it stood", got, ok)
		}
		if c, ok := w.copyOf(t, sid); !ok || c.Record == nil || c.Record.Version != rec.Version {
			t.Errorf("the copy is %+v (found %t), want it written from the record", c, ok)
		}
	})

	t.Run("a deposed owner's late held key", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_held_late", 0)
		w.owned(t, sid, ctxN(1), 1)
		w.listedRecord(t, sid)
		fake := clocktest.New(time.Now())
		cfg := w.marksConfig("fanout-a", marksOn())
		cfg.Clock = fake
		a := w.activate(t, 0, cfg, 0)
		awaitGate(t, a.Partition)
		testwait.Until(t, "the reconcile to settle the listed session", func() (marks.Pending, bool) {
			pending := a.MarkPending(sid)
			return pending, pending == (marks.NotPending{})
		})
		w.putHeld(t, sid)
		time.Sleep(time.Second)
		if _, ok := w.marksKey(t, native.HeldKeyPrefix+sid); !ok {
			t.Fatalf("held.%s went before the owner's sweep was due", sid)
		}
		due := fake.Now().Add(time.Minute + 15*time.Second)
		if !testwait.Holds(time.Minute+15*time.Second, 100*time.Millisecond, func() bool {
			if fake.Now().Before(due) {
				fake.Advance(5 * time.Second)
			}
			_, ok := w.marksKey(t, native.HeldKeyPrefix+sid)
			return !ok
		}) {
			t.Fatalf("held.%s stands past the minute sweep's bound, want it deleted", sid)
		}
	})

	t.Run("a deposed owner paused before its markheld create", deposedOwnersMarkheldCreate)
}

// deposedOwnersMarkheldCreate is owner A holding a session whose copy it cannot read, under a new
// identity of envoy_fanout, paused before its markheld.<sid> create until owner B has taken the
// partition over and settled the session; A then goes on.
func deposedOwnersMarkheldCreate(t *testing.T) {
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_held_deposed", 0)
	w.owned(t, sid, ctxN(1), 1)
	w.listedRecord(t, sid)
	snap := fanouttest.SnapshotBucket(t, w.ops, native.FanoutBucket)
	identity := id.New()
	fanouttest.RestoreBucket(t, w.ops, native.FanoutBucket, snap, 1, identity, "restore-fanout-"+identity)

	var readable atomic.Bool
	pause := newSeamHold(t)
	cfg := w.marksConfig("fanout-a", marksOn())
	cfg.MarksHooks.MarkStore = func(_ uint32, s scan.MarkStore) scan.MarkStore {
		return unreadableStore{MarkStore: s, copies: map[string]bool{sid: true}, readable: &readable}
	}
	cfg.MarksHooks.BeforeCreateMarkheld = func(s string) {
		if s == sid {
			pause.wait()
		}
	}
	a := w.activate(t, 0, cfg, 0)
	pause.await(t, "owner A to reach its markheld."+sid+" create")
	a.proxy.Freeze()
	t.Cleanup(a.proxy.Restore)
	liveness, err := w.ops.JetStream(fanouttest.LivenessStream).KeyValue(testnats.Context(t), topology.FanoutLivenessBucket)
	if err != nil {
		t.Fatalf("open %s: %v", topology.FanoutLivenessBucket, err)
	}
	if err := liveness.Delete(testnats.Context(t), store.LivenessKey(0)); err != nil {
		t.Fatalf("delete owner A's liveness key: %v", err)
	}
	b := w.startMarked(t, w.marksConfig("fanout-b", marksOn()))
	testwait.Until(t, "owner B to settle "+sid, func() (marks.Pending, bool) {
		pending := b.MarkPending(sid)
		return pending, pending == (marks.NotPending{})
	})

	pause.Release()
	a.proxy.Restore()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if _, ok := w.fanoutKey(t, native.MarkHeldKeyPrefix+sid); ok {
			t.Fatalf("the deposed owner's markheld.%s create landed after owner B settled the session", sid)
		}
		if _, ok := w.marksKey(t, native.HeldKeyPrefix+sid); ok {
			t.Fatalf("held.%s stands after owner B settled the session", sid)
		}
	}
}

// Any message on held.<sid> is the marker, a key-value delete marker among them: one a fixture
// writes for a session with no markheld.<sid> is deleted by its sequence by the next minute sweep,
// as an orphaned held key is, and the session's next hold creates held.<sid> again at expectation 0.
func TestTheSweepDeletesAHeldDeleteMarkerBySequence(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_held_del_marker", 0)
	fake := clocktest.New(time.Now())
	cfg := w.marksConfig("fanout-a", marksOn())
	cfg.Clock = fake
	adapters := make(chan scan.MarkStore, 16)
	cfg.MarksHooks.MarkStore = func(_ uint32, s scan.MarkStore) scan.MarkStore {
		select {
		case adapters <- s:
		default:
		}
		return s
	}
	a := w.activate(t, 0, cfg, 0)
	awaitGate(t, a.Partition)
	w.deleteKey(t, native.MarksBucket, native.HeldKeyPrefix+sid)
	stream, subject := "KV_"+native.MarksBucket, "$KV."+native.MarksBucket+"."+native.HeldKeyPrefix+sid
	testwait.Until(t, "the minute sweep to delete held."+sid+"'s delete marker by its sequence", func() (uint64, bool) {
		fake.Advance(5 * time.Second)
		status, err := w.ops.Leader(stream).StreamStatus(testnats.Context(t), stream, subject)
		if err != nil {
			t.Fatalf("read %s's messages on %s: %v", stream, subject, err)
		}
		return status.Subjects[subject], status.Subjects[subject] == 0
	})
	var s scan.MarkStore
	for len(adapters) > 0 {
		s = <-adapters
	}
	if s == nil {
		t.Fatal("partition 0 opened no marks store adapter")
	}
	created, err := s.CreateHeld(testnats.Context(t), sid)
	if err != nil {
		t.Fatalf("the session's next hold's create of held.%s answered %v, want it stored", sid, err)
	}
	msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, subject)
	if err != nil || msg.Sequence != created || natsgo.Header(msg.Header).Get(jetstream.ExpectedLastSubjSeqHeader) != "0" {
		t.Errorf("held.%s holds %+v, %v after the hold's create, want the empty marker at %d, put at expectation 0", sid, msg, err, created)
	}
}
