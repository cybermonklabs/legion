//go:build natslive

package scan_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// pendingAgedOutAge is ENVOY_NOTIFICATIONS' age in the case whose end applies after the written-back
// mark's own message has left the stream.
const pendingAgedOutAge = 4 * time.Second

// sameTombstone reports whether a and b are one tombstone: its binding, case, N, version, term and
// deletion time.
func sameTombstone(a, b native.MarkTombstone) bool {
	return a.BindingGeneration == b.BindingGeneration && a.Case == b.Case && a.N == b.N && a.Version == b.Version && a.Term == b.Term && a.DeletedAt.Equal(b.DeletedAt)
}

// startOwner activates partition 0 as holder with the marks setting on, its pending seam recorded
// and each keep at keep (0 for the defaults), and waits until its gate answers On.
func (w *marksWorld) startOwner(t *testing.T, holder string, keep time.Duration) (*activated, *scan.RecordingPendingSeam) {
	t.Helper()
	return w.startOwnerWith(t, holder, func(cfg *scan.Config) { cfg.Marks.TombstoneKeep = keep })
}

// startOwnerWith activates partition 0 as holder with the marks setting on, its pending seam
// recorded and edit made to its configuration, and waits until its gate answers On.
func (w *marksWorld) startOwnerWith(t *testing.T, holder string, edit func(*scan.Config)) (*activated, *scan.RecordingPendingSeam) {
	t.Helper()
	seam := &scan.RecordingPendingSeam{}
	marksCfg := marksOn()
	marksCfg.Pending = seam
	cfg := w.marksConfig(holder, marksCfg)
	edit(&cfg)
	a := w.activate(t, 0, cfg, 0)
	awaitGate(t, a.Partition)
	return a, seam
}

// requirePendingAlone fails the test unless sid's copy is the key that holds the written-back mark
// m's pending alone and no record of sid stands.
func (w *marksWorld) requirePendingAlone(t *testing.T, what, sid string, m native.MarkRecord) {
	t.Helper()
	if c, ok := w.copyOf(t, sid); !ok || c.Record != nil || c.Tombstone != nil || c.Pending == nil || c.Pending.N != m.N || c.Pending.Source != m.Source {
		t.Errorf("%s: the copy of %s is %+v (found %t), want the key holding the create of N %d as pending alone", what, sid, c, ok, m.N)
	}
	if rec, _, ok := w.record(t, sid); ok {
		t.Errorf("%s: the record of %s is %+v, want none: a key that holds pending alone is never written forward", what, sid, rec)
	}
}

// awaitAgedOut waits until ENVOY_NOTIFICATIONS no longer holds its message at seq.
func (w *marksWorld) awaitAgedOut(t *testing.T, seq uint64) {
	t.Helper()
	notifications := w.ops.Leader(bus.Stream)
	testwait.Until(t, "the mark's source to leave ENVOY_NOTIFICATIONS by age", func() (bool, bool) {
		_, err := notifications.MessageAt(testnats.Context(t), bus.Stream, seq)
		return errors.Is(err, bus.ErrNoMessage), errors.Is(err, bus.ErrNoMessage)
	})
}

// requireNoSetPending fails the test where seam took a SetPending of sid within d.
func requireNoSetPending(t *testing.T, what string, seam *scan.RecordingPendingSeam, sid string, d time.Duration) {
	t.Helper()
	time.Sleep(d)
	for _, call := range seam.Calls() {
		if call.Sid == sid && !call.End {
			t.Errorf("%s: the pending seam took %+v, want no SetPending of %s", what, seam.Calls(), sid)
			return
		}
	}
}

// A written-back pending view survives a restart: each restart's reconcile reads pending from the
// copy, sets the view pending again and calls SetPending, and the copy keeps pending until the mark
// is decided. A takeover's write-back of a crashed create to an absent prior leaves the key that
// holds pending alone, which no restart writes forward or tombstones; once the mark's source has
// left ENVOY_NOTIFICATIONS, the owner's end (a) of that N writes the record ended from pending, with
// the mark's actor, publication id and marked_at, at the reconcile's revision, pending goes from
// the copy and the deposed create is refused. A create's write-back over an older tombstone keeps
// pending in that tombstone, which at its keep becomes the key holding pending alone. A written-back
// raise is set pending again across two restarts (CR41). Where the deposed create, or a later N of
// its owner, landed before a restart, that reconcile writes the copy from the record and sets no
// pending view (CR40). A key holding pending alone is neither written forward nor tombstoned under a
// new identity of envoy_session_marks, nor of envoy_fanout alone, and the view stands pending again
// each time (CR39).
func TestAPendingViewSurvivesARestart(t *testing.T) {
	t.Parallel()

	t.Run("a create to an absent prior ended from pending after a restart", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{NotificationsAge: pendingAgedOutAge})
		sid := w.sessionIn(t, "ses_survives_create", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		late, p := w.crashedOne(t, "fanout-a", c, 1, 1)
		taken, _ := w.startOwner(t, "fanout-b", 0)
		awaitWrittenBack(t, taken.Partition, sid, 1)
		w.requirePendingAlone(t, "after the takeover's write-back", sid, late)
		taken.stop()

		restarted, seam := w.startOwner(t, "fanout-b", 0)
		awaitWrittenBack(t, restarted.Partition, sid, 1)
		requireCallWithin(t, "after the restart", seam, scan.PendingCall{Sid: sid, Pos: positionOf(late.Source)}, 2*time.Second)
		w.requirePendingAlone(t, "after the restart", sid, late)
		w.awaitAgedOut(t, p)
		w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
		if answer := w.awaitEndAnswer(t, sid, ownerEndKey(t, sid)); !endedBy(answer, native.MarkEndCaseA, 1) {
			t.Errorf("the owner's end (a) is answered %+v, want ended (a) at N 1", answer)
		}
		rec := w.awaitEnded(t, sid, native.MarkEndCaseA, 1)
		if rec.N != 1 || rec.Actor != late.Actor || rec.PublicationID != late.PublicationID || !rec.MarkedAt.Equal(late.MarkedAt) || rec.Source != late.Source {
			t.Errorf("the ended record is %+v, want the written-back create's N, actor, publication id, marked_at and source from pending", rec)
		}
		requireCallWithin(t, "once the end (a) applied", seam, scan.PendingCall{Sid: sid, End: true}, 5*time.Second)
		if got, ok := w.copyOf(t, sid); !ok || got.Record == nil || got.Record.Ended == nil || got.Pending != nil {
			t.Errorf("once the end (a) applied the copy is %+v (found %t), want the ended record's copy without pending", got, ok)
		}
		_, revision, _ := w.record(t, sid)
		if err := w.latePut(t, sid, late, 0); err == nil {
			t.Errorf("the deposed create landed over the ended record, want it refused")
		}
		if _, now, ok := w.record(t, sid); !ok || now != revision {
			t.Errorf("after the deposed create the record is at %d (found %t), want the ended record at %d", now, ok, revision)
		}
	})
}

func TestAPendingViewSurvivesARestartOverAnOlderTombstone(t *testing.T) {
	t.Parallel()
	t.Run("a create over an older tombstone kept past the tombstone's keep", func(t *testing.T) {
		const keep = 10 * time.Second
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_survives_tombstone", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		older := native.MarkTombstone{
			Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: 1, Case: native.MarkEndCaseA, N: 1,
			DeletedAt: time.Now(), Version: 2, Term: earlierTerm,
		}
		w.putCopy(t, sid, native.MarkCopy{Tombstone: &older})
		late, _ := w.crashedOne(t, "fanout-a", c, 1, 2)
		taken, _ := w.startOwner(t, "fanout-b", keep)
		awaitWrittenBack(t, taken.Partition, sid, 2)
		if got, ok := w.copyOf(t, sid); !ok || got.Tombstone == nil || !sameTombstone(*got.Tombstone, older) || got.Record != nil || got.Pending == nil || got.Pending.N != 2 || got.Pending.Source != late.Source {
			t.Fatalf("after the write-back the copy is %+v (found %t), want the older tombstone holding the create of N 2 as pending", got, ok)
		}
		replaced := testwait.Until(t, "the tombstone holding pending replaced at its keep by the key holding pending alone", func() (native.MarkCopy, bool) {
			got, ok := w.copyOf(t, sid)
			return got, ok && got.Tombstone == nil
		})
		if replaced.Record != nil || replaced.Pending == nil || replaced.Pending.N != 2 {
			t.Errorf("past its keep the tombstone became %+v, want the key holding the create of N 2 as pending alone", replaced)
		}
		if wb, ok := taken.MarkPending(sid).(marks.PendingWrittenBack); !ok || wb.Mark.N != 2 {
			t.Errorf("past the tombstone's keep the view is %+v, want it pending on the create of N 2", taken.MarkPending(sid))
		}
	})
}

func TestAPendingViewSurvivesARestartAndASecondOne(t *testing.T) {
	t.Parallel()
	t.Run("a raise set pending again across two restarts", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_survives_raise", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		held := standingRecord(w.notifications, 1, 1)
		w.putMarkRecord(t, sid, held)
		w.putCopy(t, sid, native.MarkCopy{Record: &held})
		late, _ := w.crashedOne(t, "fanout-a", c, 1, 2)
		holder := "fanout-b"
		for run := range 3 {
			owner, seam := w.startOwner(t, holder, 0)
			if wb := awaitWrittenBack(t, owner.Partition, sid, 2); run > 0 && wb.Revision == 0 {
				t.Errorf("start %d: the raise's view names revision 0, want the record's revision it read", run)
			}
			requireCallWithin(t, "a start of the new owner", seam, scan.PendingCall{Sid: sid, Pos: positionOf(late.Source)}, 2*time.Second)
			if got, ok := w.copyOf(t, sid); !ok || got.Record == nil || !sameMark(*got.Record, held) || got.Pending == nil || got.Pending.N != 2 {
				t.Errorf("start %d: the copy is %+v (found %t), want the record of N 1 holding the raise of N 2 as pending", run, got, ok)
			}
			if rec, _, ok := w.record(t, sid); !ok || !sameMark(rec, held) {
				t.Errorf("start %d: the record is %+v (found %t), want the record of N 1 left as it stands", run, rec, ok)
			}
			owner.stop()
		}
	})

	t.Run("the deposed create or a later N landed before a second restart", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		landed, later := w.sessionIn(t, "ses_survives_landed", 0), w.sessionIn(t, "ses_survives_later", 0)
		recs, _ := w.crashedMarks(t, "fanout-a",
			crashedMark{c: w.owned(t, landed, ctxN(1), 1), binding: 1, n: 1},
			crashedMark{c: w.owned(t, later, ctxN(1), 1), binding: 1, n: 1})
		taken, _ := w.startOwner(t, "fanout-b", 0)
		awaitWrittenBack(t, taken.Partition, landed, 1)
		awaitWrittenBack(t, taken.Partition, later, 1)
		taken.stop()
		if err := w.latePut(t, landed, recs[0], 0); err != nil {
			t.Fatalf("the deposed create of %s, with no record standing: %v", landed, err)
		}
		laterN := standingRecord(w.notifications, 2, 2)
		laterN.Term = earlierTerm
		w.putMarkRecord(t, later, laterN)

		restarted, seam := w.startOwner(t, "fanout-b", 0)
		for sid, want := range map[string]native.MarkRecord{landed: recs[0], later: laterN} {
			got := testwait.Until(t, "the copy of "+sid+" written from its record", func() (native.MarkCopy, bool) {
				got, ok := w.copyOf(t, sid)
				return got, ok && got.Pending == nil && got.Record != nil
			})
			if !sameMark(*got.Record, want) {
				t.Errorf("the copy of %s holds %+v, want the record %+v", sid, *got.Record, want)
			}
			testwait.Until(t, "the view of "+sid+" standing on its record", func() (protocol.MarkView, bool) {
				v, ok := restarted.MarkView(sid).(protocol.Standing)
				return restarted.MarkView(sid), ok && sameMark(v.Record, want)
			})
			if pending := restarted.MarkPending(sid); pending != (marks.NotPending{}) {
				t.Errorf("after the restart the view of %s is pending on %T, want none", sid, pending)
			}
		}
		requireNoSetPending(t, "a restart that finds the deposed create landed", seam, landed, time.Second)
		requireNoSetPending(t, "a restart that finds a later N", seam, later, 0)
	})
}

func TestAPendingViewSurvivesARestartUnderANewIdentity(t *testing.T) {
	t.Parallel()
	t.Run("a key holding pending alone under a new identity of envoy_session_marks", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_survives_marks", 0)
		late, _ := w.crashedOne(t, "fanout-a", w.owned(t, sid, ctxN(1), 1), 1, 1)
		snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
		taken, seam := w.startOwner(t, "fanout-b", 0)
		awaitWrittenBack(t, taken.Partition, sid, 1)
		setPending := scan.PendingCall{Sid: sid, Pos: positionOf(late.Source)}
		requireCallWithin(t, "the takeover's write-back", seam, setPending, 2*time.Second)
		w.repairMarks(t, taken.Partition, taken.proxy, snap, fanouttest.RestoreMarksOptions{MarksAlone: true})
		testwait.Until(t, "SetPending again under the new identity of envoy_session_marks", func() ([]scan.PendingCall, bool) {
			n := 0
			for _, call := range seam.Calls() {
				if call == setPending {
					n++
				}
			}
			return seam.Calls(), n >= 2
		})
		awaitWrittenBack(t, taken.Partition, sid, 1)
		w.requirePendingAlone(t, "after the repair of envoy_session_marks", sid, late)
	})

	t.Run("a key holding pending alone under a new identity of envoy_fanout alone", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_survives_fanout", 0)
		late, _ := w.crashedOne(t, "fanout-a", w.owned(t, sid, ctxN(1), 1), 1, 1)
		taken, _ := w.startOwner(t, "fanout-b", 0)
		awaitWrittenBack(t, taken.Partition, sid, 1)
		taken.stop()
		fanout := fanouttest.SnapshotBucket(t, w.ops, native.FanoutBucket)
		identity := id.New()
		fanouttest.RestoreBucket(t, w.ops, native.FanoutBucket, fanout, 1, identity, "restore-fanout-"+identity)
		restored, seam := w.startOwner(t, "fanout-b", 0)
		testwait.Until(t, "marks-reconciled to name envoy_fanout's new identity", func() (native.MarksReconciled, bool) {
			m, ok := w.reconciled(t)
			return m, ok && m.FanoutStreamID == identity
		})
		awaitGate(t, restored.Partition)
		awaitWrittenBack(t, restored.Partition, sid, 1)
		requireCallWithin(t, "under the new identity of envoy_fanout", seam, scan.PendingCall{Sid: sid, Pos: positionOf(late.Source)}, 2*time.Second)
		w.requirePendingAlone(t, "after the restore of envoy_fanout", sid, late)
		if slices.ContainsFunc(seam.Calls(), func(c scan.PendingCall) bool { return c.Sid == sid && c.End }) {
			t.Errorf("under the new identity of envoy_fanout the pending seam took %+v, want no EndPending of %s", seam.Calls(), sid)
		}
	})
}
