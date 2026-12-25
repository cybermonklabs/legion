//go:build natslive

package scan_test

import (
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// undecodable is a value no mark codec decodes.
var undecodable = []byte(`{"v":1,"not":"a mark"}`)

// Fan-out applies and answers nothing from a key it cannot decode, and copying goes on: a copy that
// does not decode beside a record that does is written from the record at a plain start; a copy
// that does not decode with no record holds its session, its end waiting, and is left as it stands;
// a mark.<sid> alone that does not decode beside a copy that does, under a new identity of both
// stores, of envoy_session_marks alone and of envoy_fanout alone, holds its session in
// markheld.<sid> under that change and in held.<sid>, counted held, and is never rewritten from the
// copy; at a running owner's decision of a mark and of an end over such a record, neither is
// answered, the record is left as it stands and the session is held in markheld.<sid> under none and
// in held.<sid>; and while the stack's marks-on object reads absent
// and no wake-key stands, a mark.<sid> that does not decode, which a first start's reconcile lists,
// is planted: partition 0's planted_key names it, no markheld.<sid> or held.<sid> is written, and
// the session is not held. A wake-key that cannot be read, the setting naming the marks-on object:
// the held series names it, it is purged after UnreadablePurgeAfter and created again with
// first_wake_owed set.
func TestAnUndecodableKeyAppliesNothing(t *testing.T) {
	t.Parallel()
	t.Run("an undecodable copy beside its record", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_undecodable_copy", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		rec := standingRecord(w.notifications, 1, 1)
		revision := w.putMarkRecord(t, sid, rec)
		w.put(t, native.FanoutBucket, native.MarkCopyKeyPrefix+sid, undecodable)
		w.startMarked(t, w.marksConfig("fanout-a", marksOn()))
		testwait.Until(t, "the copy to be written from the record", func() (native.MarkCopy, bool) {
			got, ok := w.copyOf(t, sid)
			return got, ok && got.Record != nil && got.Record.Version == rec.Version && got.Record.N == rec.N
		})
		if got, at, ok := w.record(t, sid); !ok || at != revision || got.Version != rec.Version {
			t.Errorf("the record is %+v at %d (found %t), want it unchanged at %d", got, at, ok, revision)
		}
		w.directMail(t, sid)
		w.awaitMailboxCopies(t, c, 1)
	})

	t.Run("an undecodable copy with no record", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_undecodable_alone", 0)
		w.owned(t, sid, ctxN(1), 1)
		w.put(t, native.FanoutBucket, native.MarkCopyKeyPrefix+sid, undecodable)
		p := w.startMarked(t, w.marksConfig("fanout-a", marksOn()))
		w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
		w.requireNoEndAnswer(t, "while the session's copy does not decode", sid, ownerEndKey(t, sid), 3*time.Second)
		if pending := p.MarkPending(sid); pending != (marks.ReconcileUnsettled{}) {
			t.Errorf("while its copy does not decode MarkPending answers %T, want ReconcileUnsettled", pending)
		}
		if value, ok := w.fanoutKey(t, native.MarkCopyKeyPrefix+sid); !ok || string(value) != string(undecodable) {
			t.Errorf("the undecodable copy reads %q (found %t), want it left as it stands", value, ok)
		}
	})
}

func TestAnUndecodableKeyAppliesNothingOfARecord(t *testing.T) {
	t.Parallel()
	t.Run("an undecodable record beside its copy under a new identity", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_undecodable_record", 0)
		w.owned(t, sid, ctxN(1), 1)
		rec := standingRecord(w.notifications, 1, 1)
		w.putCopy(t, sid, native.MarkCopy{Record: &rec})
		w.put(t, native.MarksBucket, native.MarkRecordKeyPrefix+sid, undecodable)
		w.deleteKey(t, native.FanoutBucket, native.MarksIdentityKey)
		w.deleteKey(t, native.MarksBucket, native.FanoutIdentityKey)
		p := w.startPartition(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
		held := testwait.Until(t, "the session held in markheld.<sid>", func() (native.MarkHeld, bool) {
			value, ok := w.fanoutKey(t, native.MarkHeldKeyPrefix+sid)
			if !ok {
				return native.MarkHeld{}, false
			}
			h, err := native.DecodeMarkHeld(value)
			return h, err == nil
		})
		if held.Changed != native.MarkHeldChangeBoth {
			t.Errorf("markheld.%s holds %+v, want the change of both stores it is held under", sid, held)
		}
		testwait.Until(t, "held."+sid+" to be written", func() (bool, bool) {
			_, ok := w.marksKey(t, native.HeldKeyPrefix+sid)
			return ok, ok
		})
		testwait.Until(t, "MarkStats to count the held session", func() (int, bool) {
			n := p.MarkStats().Held
			return n, n == 1
		})
		if pending := p.MarkPending(sid); pending != (marks.ReconcileUnsettled{}) {
			t.Errorf("while its record does not decode MarkPending answers %T, want ReconcileUnsettled", pending)
		}
		time.Sleep(time.Second)
		if value, ok := w.marksKey(t, native.MarkRecordKeyPrefix+sid); !ok || string(value) != string(undecodable) {
			t.Errorf("the undecodable record reads %q (found %t), want it never rewritten from the copy", value, ok)
		}
	})

	t.Run("an undecodable record while the marks-on object reads absent", func(t *testing.T) {
		w := startZeroWorld(t, zeroOptions{marks: true, ends: true, object: http.StatusNotFound})
		sid := w.sessionIn(t, "ses_undecodable_planted", 0)
		w.owned(t, sid, ctxN(1), 1)
		w.put(t, native.MarksBucket, native.MarkRecordKeyPrefix+sid, undecodable)
		p := w.startPartition(t, 0, w.marksConfig("fanout-a", w.marks(t, true)), 0)
		planted := scan.ReconcileHold{Step: "planted_key", Key: native.MarkRecordKeyPrefix + sid}
		testwait.Until(t, "planted_key to name the undecodable record", func() ([]scan.ReconcileHold, bool) {
			held := p.MarkStats().ReconcileHeld
			return held, slices.Contains(held, planted)
		})
		testwait.Until(t, "the session to be held no longer", func() (marks.Pending, bool) {
			pending := p.MarkPending(sid)
			return pending, pending == (marks.NotPending{})
		})
		time.Sleep(time.Second)
		if _, ok := w.fanoutKey(t, native.MarkHeldKeyPrefix+sid); ok {
			t.Errorf("the planted record's session got %s%s, want none", native.MarkHeldKeyPrefix, sid)
		}
		if _, ok := w.marksKey(t, native.HeldKeyPrefix+sid); ok {
			t.Errorf("the planted record's session got %s%s, want none", native.HeldKeyPrefix, sid)
		}
		if n := p.MarkStats().Held; n != 0 {
			t.Errorf("MarkStats counts %d held sessions, want none for a planted record", n)
		}
	})
}

func TestAnUndecodableKeyAppliesNothingOfARecordUnderOneStoresNewIdentity(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, change string
	}{
		{"an undecodable record beside its copy, envoy_session_marks repaired alone", native.MarkHeldChangeMarks},
		{"an undecodable record beside its copy, envoy_fanout restored alone", native.MarkHeldChangeFanout},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startMarksWorld(t, fanouttest.Options{})
			sid := w.sessionIn(t, "ses_undecodable_"+row.change, 0)
			w.owned(t, sid, ctxN(1), 1)
			rec := standingRecord(w.notifications, 1, 1)
			w.putCopy(t, sid, native.MarkCopy{Record: &rec})
			w.put(t, native.MarksBucket, native.MarkRecordKeyPrefix+sid, undecodable)
			bucket := native.FanoutBucket
			if row.change == native.MarkHeldChangeMarks {
				bucket = native.MarksBucket
			}
			snap := fanouttest.SnapshotBucket(t, w.ops, bucket)
			if row.change == native.MarkHeldChangeMarks {
				fanouttest.RestoreMarks(t, w.ops, snap, fanouttest.RestoreMarksOptions{MarksAlone: true})
			} else {
				identity := id.New()
				fanouttest.RestoreBucket(t, w.ops, native.FanoutBucket, snap, 1, identity, "restore-fanout-"+identity)
			}
			p := w.startPartition(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
			held := testwait.Until(t, "the session held in markheld.<sid>", func() (native.MarkHeld, bool) {
				value, ok := w.fanoutKey(t, native.MarkHeldKeyPrefix+sid)
				if !ok {
					return native.MarkHeld{}, false
				}
				h, err := native.DecodeMarkHeld(value)
				return h, err == nil
			})
			if held.Changed != row.change {
				t.Errorf("markheld.%s holds %+v, want the change %s it is held under", sid, held, row.change)
			}
			testwait.Until(t, "held."+sid+" to be written", func() (bool, bool) {
				_, ok := w.marksKey(t, native.HeldKeyPrefix+sid)
				return ok, ok
			})
			if pending := p.MarkPending(sid); pending != (marks.ReconcileUnsettled{}) {
				t.Errorf("while its record does not decode MarkPending answers %T, want ReconcileUnsettled", pending)
			}
			if value, ok := w.marksKey(t, native.MarkRecordKeyPrefix+sid); !ok || string(value) != string(undecodable) {
				t.Errorf("the undecodable record reads %q (found %t), want it never rewritten from the copy", value, ok)
			}
		})
	}
}

func TestAnUndecodableKeyAppliesNothingAtADecision(t *testing.T) {
	t.Parallel()
	t.Run("an undecodable record at the decision of a mark and of an end", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_undecodable_decision", 0)
		w.owned(t, sid, ctxN(1), 1)
		w.listedRecord(t, sid)
		p := w.startMarked(t, w.marksConfig("fanout-a", marksOn()))
		w.put(t, native.MarksBucket, native.MarkRecordKeyPrefix+sid, undecodable)
		raise, _ := w.mark(t, sid, 1, 2)
		w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
		w.requireNoAnswer(t, "a raise over a record that does not decode", sid, raise, 3*time.Second)
		w.requireNoEndAnswer(t, "an end over a record that does not decode", sid, ownerEndKey(t, sid), time.Second)
		if value, ok := w.marksKey(t, native.MarkRecordKeyPrefix+sid); !ok || string(value) != string(undecodable) {
			t.Errorf("the undecodable record reads %q (found %t), want it never rewritten", value, ok)
		}
		held := testwait.Until(t, "markheld."+sid+" under the change none", func() (native.MarkHeld, bool) {
			value, ok := w.fanoutKey(t, native.MarkHeldKeyPrefix+sid)
			if !ok {
				return native.MarkHeld{}, false
			}
			h, err := native.DecodeMarkHeld(value)
			return h, err == nil
		})
		if held.Changed != native.MarkHeldChangeNone {
			t.Errorf("markheld.%s holds %+v, want the change none", sid, held)
		}
		if _, ok := w.marksKey(t, native.HeldKeyPrefix+sid); !ok {
			t.Errorf("the decision held %s in markheld.%s and not in held.%s", sid, sid, sid)
		}
		if n := p.MarkStats().Held; n != 1 {
			t.Errorf("the held count reads %d, want the session held", n)
		}
	})
}

// An answered key that does not decode answers nothing: once fan-out has answered an end, its
// answered key replaced with bytes that do not decode, as a backup's snapshot chunk can leave it,
// and the owner restarted, the walk passes the key, the end reader's read of the end key again
// answers the end again, and the restarted owner writes the end's answered key again, which then
// decodes and names the end key's sequence. An answer goes out under the same message id whatever
// the key holds, so only the key's write shows that the owner did not take it as answered.
func TestAnUndecodableKeyAppliesNothingOfAnAnsweredKey(t *testing.T) {
	t.Parallel()
	t.Run("an undecodable answered key at a restart", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_undecodable_answered", 0)
		w.owned(t, sid, ctxN(1), 1)
		a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
		awaitGate(t, a.Partition)
		if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
			t.Fatalf("the mark is answered %+v, want applied", answer)
		}
		key := ownerEndKey(t, sid)
		seq := w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
		if answer := w.awaitEndAnswer(t, sid, key); !endedBy(answer, native.MarkEndCaseA, 1) {
			t.Fatalf("the owner's end is answered %+v, want ended (a) at N 1", answer)
		}
		akey := answeredKeyOf(key)
		testwait.Until(t, "the end's answered key", func() (bool, bool) {
			_, ok := w.fanoutKey(t, akey)
			return ok, ok
		})
		answered := w.endAnswersTo(t, sid, key)
		id := answered[len(answered)-1].id
		a.crash()
		w.put(t, native.FanoutBucket, akey, undecodable)

		var published *testnats.RecordedPublishes
		p, _ := w.startVia(t, w.marksConfig("fanout-b", marksOn()), func(proxy *testnats.Proxy) { published = proxy.RecordPublishes(ownerLane) })
		awaitGate(t, p)
		testwait.Until(t, "the end's answer "+id+" published again once its answered key does not decode", func() ([]string, bool) {
			ids := publishedIDs(t, published)
			return ids, slices.Contains(ids, id)
		})
		testwait.Until(t, "the end's answered key written again, decoding and naming the end key's sequence", func() (string, bool) {
			value, ok := w.fanoutKey(t, akey)
			if !ok {
				return "absent", false
			}
			got, err := native.DecodeEndAnswered(value)
			if err != nil {
				return string(value) + " does not decode: " + err.Error(), false
			}
			return got.EndsStreamID + " at " + strconv.FormatUint(got.EndSeq, 10), got.EndSeq == seq
		})
	})
}

func TestAnUndecodableKeyAppliesNothingOfAWakeKey(t *testing.T) {
	t.Parallel()
	t.Run("a wake-key that cannot be read, the object named", func(t *testing.T) {
		w := startMarksWorldWith(t, fanouttest.Options{}, false)
		w.put(t, native.FanoutBucket, native.WakeKeyKey, undecodable)
		// The create's first wake clears first_wake_owed moments after it, so only the stored writes
		// show the create's flag.
		kw := &keyWatch{}
		w.watchKeys(t, kw, native.FanoutBucket, native.WakeKeyKey)
		mc := marksOn()
		mc.MarksOnObject = newObjectStandIn(t, http.StatusOK).reader(t, "gs://marks/on")
		mc.UnreadablePurgeAfter = 3 * time.Second
		p := w.startPartition(t, 0, w.marksConfig("fanout-a", mc), 0)
		named := scan.ReconcileHold{Step: "reconcile_put", Key: native.WakeKeyKey}
		testwait.Until(t, "the held series to name the unreadable wake-key", func() ([]scan.ReconcileHold, bool) {
			held := p.MarkStats().ReconcileHeld
			return held, slices.Contains(held, named)
		})
		created := testwait.Until(t, "wake-key purged and created again", func() (native.WakeKeyValue, bool) {
			for _, write := range kw.seen() {
				if v, err := native.DecodeWakeKeyValue(write.data); err == nil {
					return v, true
				}
			}
			return native.WakeKeyValue{}, false
		})
		if !created.FirstWakeOwed {
			t.Errorf("wake-key created again after the purge reads %+v, want first_wake_owed set", created)
		}
		testwait.Until(t, "the held series to drop wake-key", func() ([]scan.ReconcileHold, bool) {
			held := p.MarkStats().ReconcileHeld
			return held, !slices.Contains(held, named)
		})
	})
}
