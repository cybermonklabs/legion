//go:build natslive

package scan_test

import (
	"encoding/json"
	"fmt"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// lastSeqBefore rewrites a STREAM.INFO answer so its state names seq's value as the stream's last
// sequence, as a leader frozen before the barrier answers it; at 0 it passes the answer on.
func lastSeqBefore(seq *atomic.Uint64) func(testnats.Answer) testnats.Answer {
	return func(a testnats.Answer) testnats.Answer {
		at := seq.Load()
		var info map[string]json.RawMessage
		if at == 0 || json.Unmarshal(a.Data, &info) != nil {
			return a
		}
		var state map[string]json.RawMessage
		if json.Unmarshal(info["state"], &state) != nil || state == nil {
			return a
		}
		state["last_seq"] = json.RawMessage(strconv.FormatUint(at, 10))
		var err error
		if info["state"], err = json.Marshal(state); err != nil {
			return a
		}
		if data, err := json.Marshal(info); err == nil {
			a.Data = data
		}
		return a
	}
}

// recordsUpTo answers every multi_last read of envoy_session_marks' records as a copy that holds
// the stream up to seq answers it: sid's record as restored, then an end of batch at seq.
func (w *marksWorld) recordsUpTo(t *testing.T, proxy *testnats.Proxy, sid string, seq uint64) *testnats.StreamAnswers {
	t.Helper()
	stream := "KV_" + native.MarksBucket
	subject := "$KV." + native.MarksBucket + "." + native.MarkRecordKeyPrefix + sid
	rec, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, subject)
	if err != nil {
		t.Fatalf("read the restored record of %s: %v", sid, err)
	}
	header := fmt.Sprintf("NATS/1.0\r\nNats-Stream: %s\r\nNats-Subject: %s\r\nNats-Sequence: %d\r\nNats-Time-Stamp: %s\r\n\r\n", stream, subject, rec.Sequence, rec.Time.UTC().Format(time.RFC3339Nano))
	return proxy.StaleStreamAnswers(t, "$JS.API.DIRECT.GET."+stream, native.FanoutFenceKey, testnats.UntilReleased, []testnats.Answer{
		{Header: []byte(header), Data: rec.Data},
		{Header: []byte(fmt.Sprintf("NATS/1.0 204 EOB\r\nNats-Num-Pending: 0\r\nNats-UpTo-Sequence: %d\r\n\r\n", seq))},
	})
}

// After a repair of envoy_session_marks, the reconcile takes as F its own fanout-fence put's
// acknowledged sequence and accepts no answer short of it: while a frozen leader answers the
// reconcile's listings and record reads from before the restore's barrier, and while the record
// reads come from a copy that holds the stream between the restored messages and the restore's
// put, the reconcile settles nothing, no restore wake is stored and marks-reconciled does not name
// the new identity; once answers reach F, the reconcile settles, the restore wake is stored, and
// marks-reconciled names the new identity after it.
func TestTheReconcileWaitsForItsFence(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// frozenLeader has the listings' STREAM.INFO answered from before the barrier too, from
		// before the restore on.
		frozenLeader bool
	}{
		{name: "a frozen leader answering from before the barrier", frozenLeader: true},
		{name: "record reads from a copy short of the fence"},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startMarksWorld(t, fanouttest.Options{})
			sid := w.sessionIn(t, "ses_fence", 0)
			w.owned(t, sid, ctxN(1), 1)
			w.listedRecord(t, sid)
			var armed, settled atomic.Bool
			cfg := w.marksConfig("fanout-a", marksOn())
			cfg.MarksHooks.ReconcileSettled = func(s string) {
				if s == sid && armed.Load() {
					settled.Store(true)
				}
			}
			a := w.activate(t, 0, cfg, 0)
			awaitGate(t, a.Partition)
			snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
			stream := "KV_" + native.MarksBucket

			var before atomic.Uint64
			var listings *testnats.RecordedAnswers
			if row.frozenLeader {
				status, err := w.ops.Leader(stream).StreamStatus(testnats.Context(t), stream, "")
				if err != nil {
					t.Fatalf("read %s: %v", stream, err)
				}
				before.Store(status.LastSequence)
				frozen := a.proxy.RewriteAnswers("$JS.API.STREAM.INFO."+stream, "", lastSeqBefore(&before))
				defer frozen.Release()
				listings = a.proxy.RecordAnswers("$JS.API.STREAM.INFO."+stream, "$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix)
			}
			armed.Store(true)
			restore := fanouttest.RestoreMarks(t, w.ops, snap, fanouttest.RestoreMarksOptions{Proxies: []*testnats.Proxy{a.proxy}, MarksAlone: true})
			marks := w.streamIdentity(t, stream)
			gen, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, "$KV."+native.MarksBucket+"."+native.ReconcileGenKey)
			if err != nil {
				t.Fatalf("read the restore's reconcile-gen put: %v", err)
			}
			before.Store(gen.Sequence - 1)
			reads := w.recordsUpTo(t, a.proxy, sid, gen.Sequence-1)
			listed := func() bool { return true }
			if listings != nil {
				lifted := len(listings.Answers())
				listed = func() bool { return len(listings.Answers()) >= lifted+2 }
			}
			restore.Lift()
			check := func(when string) {
				t.Helper()
				if settled.Load() {
					t.Fatalf("%s the reconcile settled %s", when, sid)
				}
				if m, ok := w.reconciled(t); ok && m.MarksStreamID == marks {
					t.Fatalf("%s marks-reconciled names the new identity: %+v", when, m)
				}
				if at, ok := w.restoreWakeAt(t, marks); ok {
					t.Fatalf("%s the restore wake is stored at %s", when, at)
				}
			}
			testwait.Until(t, "an answer from before the barrier, or the reconcile's settle", func() (bool, bool) {
				answered := listed()
				if !row.frozenLeader {
					select {
					case <-reads.Replaced():
					default:
						answered = false
					}
				}
				return settled.Load(), answered || settled.Load()
			})
			for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
				check("while every answer is short of the fence")
			}

			if row.frozenLeader {
				before.Store(0)
			}
			reads.Release()
			w.awaitReconciled(t, a.Partition, marks)
			wake, ok := w.restoreWakeAt(t, marks)
			reconciled, found := w.fanoutKeyAt(t, native.MarksReconciledKey)
			switch {
			case !ok:
				t.Errorf("the owner's lane holds no restore wake naming envoy_session_marks' new identity %s", marks)
			case !found || !wake.Before(reconciled.Time):
				t.Errorf("the restore wake is stored at %s, want before marks-reconciled's write at %s (found %t)", wake, reconciled.Time, found)
			}
		})
	}
}
