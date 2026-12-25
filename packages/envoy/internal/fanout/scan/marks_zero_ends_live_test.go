//go:build natslive

package scan_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// recreateEnds gives envoy_session_ends a new identity, empty, with each partition's end durable
// provisioned again, as INFRA-7052's empty path does, and answers it.
func (w *zeroWorld) recreateEnds(t *testing.T) string {
	t.Helper()
	ends := id.New()
	fanouttest.RecreateBucket(t, w.ops, native.EndsBucket, 0, ends, "recreate-ends-"+ends)
	fanouttest.ProvisionEndReaders(t, w.ops, w.partitions)
	return ends
}

// plantAnswered plants sid's answered key of the rig owner's end key, answered at answeredAt under
// identity ends at endSeq, and answers its key.
func (w *zeroWorld) plantAnswered(t *testing.T, sid string, endSeq uint64, ends string, answeredAt time.Time) string {
	t.Helper()
	value, err := native.EncodeEndAnswered(native.EndAnswered{AnsweredAt: answeredAt, EndSeq: endSeq, EndsStreamID: ends})
	if err != nil {
		t.Fatalf("encode an answered key: %v", err)
	}
	key := native.AnsweredKeyPrefix + nativeaccounts.RigOwner + "." + sid
	w.plantFanout(t, key, value)
	return key
}

// endsIdentityWrites are the times the watch saw each ends-identity record written naming ends.
func endsIdentityWrites(kw *keyWatch, ends string) []time.Time {
	var at []time.Time
	for _, s := range kw.seen() {
		if s.key != native.FanoutBucket+"/"+native.EndsIdentityKey && s.key != native.MarksBucket+"/"+native.EndsIdentityKey {
			continue
		}
		if rec, err := native.DecodeIdentityRecord(s.data); err == nil && rec.StreamID == ends {
			at = append(at, s.at)
		}
	}
	return at
}

// purgedAt is when the watch saw key's purge marker land, zero for none.
func purgedAt(kw *keyWatch, key string) time.Time {
	for _, s := range kw.seen() {
		if s.key == native.FanoutBucket+"/"+key && len(s.data) == 0 {
			return s.at
		}
	}
	return time.Time{}
}

func TestAnEndsOnlyNewIdentityGatesNothing(t *testing.T) {
	t.Parallel()

	t.Run("no reconcile, no gate, and the restore wake on the first read", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, wake: true, ends: true, reconciled: true, object: http.StatusOK})
		r := w.start(t, 0, w.marksConfig("replica-0", w.marks(t, true)), 0, nil)
		awaitGate(t, r.Partition)
		kw := &keyWatch{}
		w.watchKeys(t, kw, native.MarksBucket, native.ReconcileGenKey, native.FanoutFenceKey, native.EndsIdentityKey)
		w.watchKeys(t, kw, native.FanoutBucket, native.MarksReconciledKey, native.EndsIdentityKey)
		ends := w.recreateEnds(t)
		w.awaitRestoreWakes(t, "the restore wake of the new envoy_session_ends", bucketWakeID(w.wake, native.EndsBucket, ends))
		testwait.Until(t, "both ends-identity records naming the new identity", func() (int, bool) {
			n := len(endsIdentityWrites(kw, ends))
			return n, n == 2
		})
		requireNever(t, 2*time.Second, "a reconcile or a gate on a new identity of envoy_session_ends alone", func() (string, bool) {
			var keys []string
			for _, k := range kw.keys() {
				if k != native.FanoutBucket+"/"+native.EndsIdentityKey && k != native.MarksBucket+"/"+native.EndsIdentityKey {
					keys = append(keys, k)
				}
			}
			return joinIDs(keys), len(keys) > 0
		})
	})

	t.Run("earlier-identity answered keys go before either ends-identity record and any answer", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, wake: true, ends: true, reconciled: true, object: http.StatusOK})
		old := w.streamIdentity(t, "KV_"+native.EndsBucket)
		sid := w.sessionIn(t, "ses_reanswered", 0)
		oldSeq := w.putOwnerEnd(t, sid, native.MarkEndCaseA, 0, 1)
		if oldSeq != 1 {
			t.Fatalf("the old stream stored the end key at %d, want 1", oldSeq)
		}
		answered := w.plantAnswered(t, sid, oldSeq, old, time.Now())
		cfg := w.marksConfig("replica-0", w.marks(t, true))
		clk := fanouttest.Ahead()
		cfg.Clock = clk
		r := w.start(t, 0, cfg, 0, nil)
		awaitGate(t, r.Partition)
		kw := &keyWatch{}
		w.watchKeys(t, kw, native.FanoutBucket, answered, native.EndsIdentityKey)
		if _, _, ok := w.key(t, native.FanoutBucket, answered); !ok {
			t.Fatalf("the current identity's unexpired answered key is absent before the restore")
		}
		ends := w.recreateEnds(t)
		w.watchKeys(t, kw, native.MarksBucket, native.EndsIdentityKey)
		endSeq := w.putOwnerEnd(t, sid, native.MarkEndCaseA, 0, 1)
		if endSeq != 1 {
			t.Fatalf("the new stream stored the end key at %d, want 1, the earlier answered key's end_seq", endSeq)
		}
		testwait.Until(t, "both ends-identity records naming the new identity", func() (int, bool) {
			n := len(endsIdentityWrites(kw, ends))
			return n, n == 2
		})
		// The end reader and the marks store adapter each read envoy_session_ends' identity again
		// once a minute of the partition's clock.
		clk.Advance(time.Minute + time.Second)
		answer := testwait.Until(t, "the end key answered under the new identity", func() (time.Time, bool) {
			for _, msg := range w.messagesOn(t, bus.Stream, native.OwnerWakePrefix+nativeaccounts.RigOwner) {
				if m, err := native.DecodeLaneMessage(msg.Data); err == nil && m.EndAnswer != nil && m.EndAnswer.Session == sid {
					return msg.Time, true
				}
			}
			return time.Time{}, false
		})
		purged := purgedAt(kw, answered)
		writes := endsIdentityWrites(kw, ends)
		if purged.IsZero() || len(writes) != 2 {
			t.Fatalf("the earlier answered key purged at %v, the ends-identity records written at %v; want the purge and both writes", purged, writes)
		}
		for _, at := range append(slices.Clone(writes), answer) {
			if !purged.Before(at) {
				t.Fatalf("the earlier answered key purged at %v, not before the write or answer at %v", purged, at)
			}
		}
		for _, at := range writes {
			if !at.Before(answer) {
				t.Fatalf("the end answered at %v, before both ends-identity records named the identity (%v)", answer, writes)
			}
		}
		if _, _, ok := w.key(t, native.EndsBucket, ownerEndKey(t, sid)); !ok {
			t.Fatalf("the end key at the earlier key's end_seq was deleted, want it answered and kept")
		}
	})

	t.Run("an end the reader takes under the new identity before the adapter reads it is answered once the adapter does", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, wake: true, ends: true, reconciled: true, object: http.StatusOK})
		sid := w.sessionIn(t, "ses_reader_first", 0)
		marks := w.marks(t, true)
		marks.EndReaderHooks.CheckEvery = time.Second
		cfg := w.marksConfig("replica-0", marks)
		clk := fanouttest.Ahead()
		cfg.Clock = clk
		r := w.start(t, 0, cfg, 0, nil)
		awaitGate(t, r.Partition)
		kw := &keyWatch{}
		w.watchKeys(t, kw, native.FanoutBucket, native.EndsIdentityKey)
		ends := w.recreateEnds(t)
		w.watchKeys(t, kw, native.MarksBucket, native.EndsIdentityKey)
		w.putOwnerEnd(t, sid, native.MarkEndCaseA, 0, 1)
		testwait.Until(t, "both ends-identity records naming the new identity", func() (int, bool) {
			n := len(endsIdentityWrites(kw, ends))
			return n, n == 2
		})
		// The reader reads the new identity within its one-second check and takes the end; the
		// adapter still reads the earlier identity until a minute of the partition's clock passes.
		time.Sleep(3 * time.Second)
		clk.Advance(time.Minute + time.Second)
		awaitWithin(t, 15*time.Second, nil, 0, "the end key answered once the adapter reads the new identity", func() (bool, bool) {
			for _, msg := range w.messagesOn(t, bus.Stream, native.OwnerWakePrefix+nativeaccounts.RigOwner) {
				if m, err := native.DecodeLaneMessage(msg.Data); err == nil && m.EndAnswer != nil && m.EndAnswer.Session == sid {
					return true, true
				}
			}
			return false, false
		})
	})
}

func TestAnEndsOnlyNewIdentityGatesNothingOfAnEarlierIdentityAnsweredKey(t *testing.T) {
	t.Parallel()
	w := startZeroWorld(t, zeroOptions{partitions: 2, marks: true, wake: true, ends: true, reconciled: true, object: http.StatusOK})
	sid := w.sessionIn(t, "ses_earlier_answer", 1)
	endSeq := w.putOwnerEnd(t, sid, native.MarkEndCaseA, 0, 1)
	answered := w.plantAnswered(t, sid, endSeq, id.New(), time.Now().Add(-200*time.Hour))
	kw := &keyWatch{}
	w.watchKeys(t, kw, native.FanoutBucket, answered)
	r := w.start(t, 0, w.marksConfig("replica-1", w.marks(t, true)), 1, nil)
	awaitGate(t, r.Partition)
	testwait.Until(t, "the initial answered walk's purge of the earlier identity's answered key", func() (time.Time, bool) {
		at := purgedAt(kw, answered)
		return at, !at.IsZero()
	})
	if _, _, ok := w.key(t, native.EndsBucket, ownerEndKey(t, sid)); !ok {
		t.Fatalf("the earlier identity's answered key deleted the current end at sequence %d, want the end kept for its own answer", endSeq)
	}
}
