//go:build natslive

package scan_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// markSteps keeps, in order, each read and each put of one session's record that a marks store
// made, each put with its answer.
type markSteps struct {
	mu    sync.Mutex
	steps []string
}

func (m *markSteps) note(step string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.steps = append(m.steps, step)
}

// all is every step so far.
func (m *markSteps) all() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.steps)
}

// puts is every put so far, with its answer.
func (m *markSteps) puts() []string {
	var out []string
	for _, s := range m.all() {
		if s != "read" {
			out = append(out, s)
		}
	}
	return out
}

// answerOf names a record put's answer: its kind, and for a refusal its code.
func answerOf(r store.WriteResult, err error) string {
	switch a := r.(type) {
	case nil:
		return fmt.Sprintf("error %v", err)
	case store.Refused:
		return fmt.Sprintf("refused %d", a.Reason.Code)
	}
	return fmt.Sprintf("%T", r)
}

// steppingStore is a marks store that notes each read and put of session sid's record in steps.
type steppingStore struct {
	scan.MarkStore
	sid   string
	steps *markSteps
}

func (s steppingStore) Record(ctx context.Context, sid string) (store.Record, error) {
	r, err := s.MarkStore.Record(ctx, sid)
	if sid == s.sid {
		s.steps.note("read")
	}
	return r, err
}

func (s steppingStore) Write(ctx context.Context, owner *store.Owner, w store.MarkWrite) (store.WriteResult, error) {
	r, err := s.MarkStore.Write(ctx, owner, w)
	if w.Session == s.sid {
		s.steps.note("write " + answerOf(r, err))
	}
	return r, err
}

func (s steppingStore) PutRecordAgain(ctx context.Context, owner *store.Owner, w store.MarkWrite, expected uint64) (store.WriteResult, error) {
	r, err := s.MarkStore.PutRecordAgain(ctx, owner, w, expected)
	if w.Session == s.sid {
		s.steps.note("again " + answerOf(r, err))
	}
	return r, err
}

// putEndOf puts an end of sid's mark at N n of binding: the owner's end (a), or with op an
// operator's .op end, which ends by (b). It answers the end key and the case it ends by.
func (w *marksWorld) putEndOf(t *testing.T, sid string, op bool, binding, n uint64) (string, string) {
	t.Helper()
	if op {
		w.putOpEnd(t, sid, binding, n)
		return opEndKey(t, sid), native.MarkEndCaseB
	}
	w.putOwnerEnd(t, sid, native.MarkEndCaseA, binding, n)
	return ownerEndKey(t, sid), native.MarkEndCaseA
}

// plantDeposed puts sid's copy of an earlier owner's mark of N n at version, whose record put never
// landed, as a deposed owner's create, retake or raise leaves it past the batch bound, and answers
// that mark's record, which the deposed owner's late put sends (latePut).
func (w *marksWorld) plantDeposed(t *testing.T, sid string, n, version uint64) native.MarkRecord {
	t.Helper()
	rec := standingRecord(w.notifications, n, n)
	rec.Version, rec.Term = version, earlierTerm
	w.putCopy(t, sid, native.MarkCopy{Record: &rec})
	return rec
}

// A stored end of a written-back mark's N decides its pending view. A takeover past the batch bound
// writes back the deposed create to the key that holds pending alone; the owner's end (a) of that N,
// and in a second run an operator's .op end of it, writes the record ended from pending at revision
// 0, copy first, is answered, calls EndPending, and the deposed create is refused. Where the deposed
// create lands while the end's record put is held, the end's put at revision 0 is refused, the end
// is read again at the leader and applied to that record at its revision, and EndPending is called.
// A written-back retake of a record an end (m) ended, under an operator's .op end of the retake's N
// while that ended record of another N stands, is written at the revision read, ended by that end at
// that N. With the end's first two put answers dropped while the deposed create lands, the put is
// sent again until its 10071 shows, settled lost by the leader read after it, and the end applied to
// the deposed record. A written-back raise, its owner's end (a) of N stored while the partition reads
// the record again with its backoff and still stores the session's wakes, is written ended from
// pending at the revision the reconcile read, and the deposed raise is refused (CR44).
func TestAStoredEndSettlesAWrittenBackPendingView(t *testing.T) {
	t.Parallel()
	ends := []struct {
		name string
		op   bool
	}{{name: "the owner's end (a)"}, {name: "an operator's .op end", op: true}}

	for _, e := range ends {
		t.Run(e.name+" of the deposed create's N after a takeover", func(t *testing.T) {
			w := startMarksWorld(t, fanouttest.Options{})
			sid := w.sessionIn(t, "ses_stored_end", 0)
			w.owned(t, sid, ctxN(1), 1)
			late := w.plantDeposed(t, sid, 1, 1)
			taken, seam := w.startOwner(t, "fanout-b", 0)
			awaitWrittenBack(t, taken.Partition, sid, 1)
			key, endCase := w.putEndOf(t, sid, e.op, 1, 1)
			if answer := w.awaitEndAnswer(t, sid, key); !endedBy(answer, endCase, 1) {
				t.Errorf("the end is answered %+v, want ended (%s) at N 1", answer, endCase)
			}
			rec := w.awaitEnded(t, sid, endCase, 1)
			if rec.N != 1 || rec.PublicationID != late.PublicationID || rec.Source != late.Source {
				t.Errorf("the ended record is %+v, want the written-back create of N 1 from pending", rec)
			}
			if c, ok := w.copyOf(t, sid); !ok || c.Record == nil || c.Record.Version != rec.Version || c.Pending != nil {
				t.Errorf("the copy is %+v (found %t), want the ended record's copy without pending", c, ok)
			}
			requireCallWithin(t, "the stored end", seam, scan.PendingCall{Sid: sid, End: true}, 5*time.Second)
			_, revision, _ := w.record(t, sid)
			if err := w.latePut(t, sid, late, 0); err == nil {
				t.Errorf("the deposed create landed over the ended record, want it refused")
			}
			if _, now, ok := w.record(t, sid); !ok || now != revision {
				t.Errorf("after the deposed create the record is at %d (found %t), want the ended record at %d", now, ok, revision)
			}
		})
	}

	for _, e := range ends {
		t.Run(e.name+" refused because the deposed create landed first", func(t *testing.T) {
			w := startMarksWorld(t, fanouttest.Options{})
			sid := w.sessionIn(t, "ses_stored_end_landed", 0)
			w.owned(t, sid, ctxN(1), 1)
			late := w.plantDeposed(t, sid, 1, 1)
			hooks := fanouttest.NewMarkHooks()
			taken, seam := w.startOwnerWith(t, "fanout-b", func(cfg *scan.Config) { cfg.Marks.StoreHooks = hooks.Hooks() })
			awaitWrittenBack(t, taken.Partition, sid, 1)
			hold := hooks.HoldRecordWrite(sid)
			key, endCase := w.putEndOf(t, sid, e.op, 1, 1)
			testwait.Receive(t, "the end's record put to be held", hold.Held())
			if err := w.latePut(t, sid, late, 0); err != nil {
				t.Fatalf("the deposed create, with no record standing: %v", err)
			}
			_, landed, _ := w.record(t, sid)
			hold.Release()
			if answer := w.awaitEndAnswer(t, sid, key); !endedBy(answer, endCase, 1) {
				t.Errorf("the end is answered %+v, want ended (%s) at N 1", answer, endCase)
			}
			rec := w.awaitEnded(t, sid, endCase, 1)
			if _, revision, _ := w.record(t, sid); revision <= landed || rec.Version != late.Version+1 || rec.PublicationID != late.PublicationID {
				t.Errorf("the ended record is %+v at %d, want the deposed create landed at %d ended over it at its revision", rec, revision, landed)
			}
			requireCallWithin(t, "the end applied to the deposed create", seam, scan.PendingCall{Sid: sid, End: true}, 5*time.Second)
		})
	}

	t.Run("a written-back retake under an operator's .op end of its N", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_stored_end_retake", 0)
		w.owned(t, sid, ctxN(1), 1)
		ended := w.plantEnded(t, sid, 1)
		_, endedAt, _ := w.record(t, sid)
		late := w.plantDeposed(t, sid, 2, ended.Version+1)
		taken, seam := w.startOwner(t, "fanout-b", 0)
		if wb := awaitWrittenBack(t, taken.Partition, sid, 2); wb.Revision != endedAt {
			t.Errorf("the retake's view names revision %d, want the ended record's %d", wb.Revision, endedAt)
		}
		if got, ok := w.copyOf(t, sid); !ok || got.Record == nil || !sameMark(*got.Record, ended) || got.Pending == nil || got.Pending.N != 2 {
			t.Fatalf("after the write-back the copy is %+v (found %t), want the ended record of N 1 holding the retake of N 2 as pending", got, ok)
		}
		w.putOpEnd(t, sid, 1, 2)
		if answer := w.awaitEndAnswer(t, sid, opEndKey(t, sid)); !endedBy(answer, native.MarkEndCaseB, 2) {
			t.Errorf("the operator's end is answered %+v, want ended (b) at N 2", answer)
		}
		rec := w.awaitEnded(t, sid, native.MarkEndCaseB, 2)
		if rec.N != 2 || rec.PublicationID != late.PublicationID {
			t.Errorf("the ended record is %+v, want the written-back retake of N 2 ended by the operator's end", rec)
		}
		if _, revision, _ := w.record(t, sid); revision <= endedAt {
			t.Errorf("the ended record stands at %d, want it written over the ended record of N 1 at %d", revision, endedAt)
		}
		requireCallWithin(t, "the operator's end", seam, scan.PendingCall{Sid: sid, End: true}, 5*time.Second)
		if err := w.latePut(t, sid, late, endedAt); err == nil {
			t.Errorf("the deposed retake landed over the ended record, want it refused")
		}
	})

	t.Run("the end's put answers dropped while the deposed create lands first", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_stored_end_dropped", 0)
		w.owned(t, sid, ctxN(1), 1)
		late := w.plantDeposed(t, sid, 1, 1)
		hooks := fanouttest.NewMarkHooks()
		steps := &markSteps{}
		taken, seam := w.startOwnerWith(t, "fanout-b", func(cfg *scan.Config) {
			cfg.Marks.StoreHooks = hooks.Hooks()
			cfg.MarksHooks.MarkStore = func(_ uint32, s scan.MarkStore) scan.MarkStore {
				return steppingStore{MarkStore: s, sid: sid, steps: steps}
			}
		})
		awaitWrittenBack(t, taken.Partition, sid, 1)
		hooks.DropRecordAnswers(sid, 2)
		hold := hooks.HoldRecordWrite(sid)
		w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
		testwait.Receive(t, "the end's record put to be held", hold.Held())
		if err := w.latePut(t, sid, late, 0); err != nil {
			t.Fatalf("the deposed create, with no record standing: %v", err)
		}
		_, landed, _ := w.record(t, sid)
		hold.Release()
		if answer := w.awaitEndAnswer(t, sid, ownerEndKey(t, sid)); !endedBy(answer, native.MarkEndCaseA, 1) {
			t.Errorf("the end is answered %+v, want ended (a) at N 1", answer)
		}
		rec := w.awaitEnded(t, sid, native.MarkEndCaseA, 1)
		if _, revision, _ := w.record(t, sid); revision <= landed || rec.Version != late.Version+1 {
			t.Errorf("the ended record is %+v at %d, want the deposed create landed at %d ended over it", rec, revision, landed)
		}
		requireCallWithin(t, "the end applied to the deposed create", seam, scan.PendingCall{Sid: sid, End: true}, 5*time.Second)
		want := []string{"write store.Unknown", "again store.Unknown", "again refused 10071", "write store.Stored"}
		if got := steps.puts(); !slices.Equal(got, want) {
			t.Errorf("the end's record puts were answered %v, want %v: sent again until its 10071 shows, then settled lost and written over the deposed create", got, want)
		}
	})

	t.Run("a written-back raise ended by its owner's stored end", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_stored_end_raise", 0)
		w.owned(t, sid, ctxN(1), 1)
		held := standingRecord(w.notifications, 1, 1)
		heldAt := w.putMarkRecord(t, sid, held)
		late := w.plantDeposed(t, sid, 2, held.Version+1)
		steps := &markSteps{}
		taken, seam := w.startOwnerWith(t, "fanout-b", func(cfg *scan.Config) {
			cfg.MarksHooks.MarkStore = func(_ uint32, s scan.MarkStore) scan.MarkStore {
				return steppingStore{MarkStore: s, sid: sid, steps: steps}
			}
		})
		if wb := awaitWrittenBack(t, taken.Partition, sid, 2); wb.Revision != heldAt {
			t.Errorf("the raise's view names revision %d, want the record's %d", wb.Revision, heldAt)
		}
		before := len(steps.all())
		testwait.Until(t, "two leader reads of the record with the re-read's backoff", func() (int, bool) {
			n := len(steps.all()) - before
			return n, n >= 2
		})
		w.directMail(t, sid)
		testwait.Until(t, "a wake of "+sid+" stored while its view stands pending", func() ([]storedWake, bool) {
			got := w.wakesOf(t, sid)
			return got, len(got) > 0
		})
		if pending, ok := taken.MarkPending(sid).(marks.PendingWrittenBack); !ok || pending.Mark.N != 2 {
			t.Errorf("once the session's wake is stored its view is pending on %+v, want the written-back raise of N 2", taken.MarkPending(sid))
		}
		w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 2)
		if answer := w.awaitEndAnswer(t, sid, ownerEndKey(t, sid)); !endedBy(answer, native.MarkEndCaseA, 2) {
			t.Errorf("the end is answered %+v, want ended (a) at N 2", answer)
		}
		rec := w.awaitEnded(t, sid, native.MarkEndCaseA, 2)
		if rec.N != 2 || rec.PublicationID != late.PublicationID || rec.Source != late.Source {
			t.Errorf("the ended record is %+v, want the written-back raise of N 2 from pending", rec)
		}
		if _, revision, _ := w.record(t, sid); revision <= heldAt {
			t.Errorf("the ended record stands at %d, want it written over the record of N 1 at %d", revision, heldAt)
		}
		requireCallWithin(t, "the stored end", seam, scan.PendingCall{Sid: sid, End: true}, 5*time.Second)
		if err := w.latePut(t, sid, late, heldAt); err == nil {
			t.Errorf("the deposed raise landed over the ended record, want it refused")
		}
	})
}
