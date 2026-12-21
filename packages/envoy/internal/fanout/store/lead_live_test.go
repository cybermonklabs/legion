//go:build natslive

// The control store, ENVOY_CONTROL: partition 0's control fence, installed in its acquisition beside
// its copy and mailbox fences, and the leading copy of each pass record, stored there before the
// pass is stored in ENVOY_NOTIFICATIONS. Every read is at a stream's leader, as the operator.

package store_test

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// A watch of partition 0's owner key from before its acquisition captures the revision that sets
// it active: that revision names the control fence's version, which ENVOY_CONTROL stored before it,
// as the first message the stream holds, so nothing is written there before the fence. A later
// term's acquisition stores its own version, and the earlier owner's write under its version is
// refused while the later owner's lands.
func TestPartitionZeroInstallsItsControlFenceBeforeItsFirstControlWrite(t *testing.T) {
	w := startWorld(t)
	ctx := testnats.Context(t)
	bucket, err := w.ops.JetStream(stateStream).KeyValue(ctx, topology.FanoutStateBucket)
	if err != nil {
		t.Fatalf("open %s: %v", topology.FanoutStateBucket, err)
	}
	watcher, err := bucket.Watch(ctx, store.OwnerKey(0), jetstream.UpdatesOnly())
	if err != nil {
		t.Fatalf("watch partition 0's owner key: %v", err)
	}
	defer watcher.Stop()

	a, aJS, _ := w.acquire(t, 0, config(0, holderA))
	var active jetstream.KeyValueEntry
	var record listenerwire.FanoutOwner
	for active == nil {
		entry := testwait.Receive(t, "the next revision of partition 0's owner key", watcher.Updates())
		if entry == nil {
			continue
		}
		if record, err = listenerwire.DecodeFanout[listenerwire.FanoutOwner](entry.Value()); err != nil {
			t.Fatalf("decode partition 0's owner key at %d: %v", entry.Revision(), err)
		}
		if record.Phase == listenerwire.FanoutPhaseActive {
			active = entry
		}
	}
	versions := w.requireVersions(t, topology.ControlStream, store.ControlFenceSubject, 1)
	if record.ControlFenceSeq == nil || *record.ControlFenceSeq != versions[0].seq || a.ControlFence().Seq != versions[0].seq {
		t.Fatalf("the revision %d that set partition 0 active names the control fence at %v and its owner writes under %d, want the version at %d",
			active.Revision(), record.ControlFenceSeq, a.ControlFence().Seq, versions[0].seq)
	}
	stored, err := w.ops.Leader(topology.ControlStream).MessageAt(ctx, topology.ControlStream, versions[0].seq)
	if err != nil {
		t.Fatalf("read the control fence's version at %d: %v", versions[0].seq, err)
	}
	if !stored.Time.Before(active.Created()) {
		t.Fatalf("the control fence's version was stored at %v, not before the revision that set partition 0 active at %v", stored.Time, active.Created())
	}
	if first, err := w.ops.Leader(topology.ControlStream).NextBySubject(ctx, topology.ControlStream, ">", 0); err != nil || first.Sequence != versions[0].seq {
		t.Fatalf("%s's first message is at %d (%v), want the control fence's version at %d", topology.ControlStream, first.Sequence, err, versions[0].seq)
	}
	if _, err := passCopyUnder(t, aJS, a.ControlFence()); err != nil {
		t.Fatalf("A's write under its control fence: %v", err)
	}

	b, bJS, _ := w.acquire(t, 1, config(0, holderB))
	w.requireVersions(t, topology.ControlStream, store.ControlFenceSubject, 1, 2)
	_, err = passCopyUnder(t, aJS, a.ControlFence())
	requireRefusedByFence(t, "A's write under its control fence after B's acquisition", err)
	if _, err := passCopyUnder(t, bJS, b.ControlFence()); err != nil {
		t.Fatalf("B's write under its control fence: %v", err)
	}
}

// Twenty passes of partition 0's authority writer, a pass falling due every 20 ms. The rig holds
// each pass record's publish on notifications.envoy.authority.pass until the lead checker has read
// both stores, and the 3rd, 7th, 12th and 18th for 100 ms more, so a next pass is due while the
// write is held, less than the writer's acknowledgement wait. While a write is held, ENVOY_CONTROL
// already stores its copy and leads ENVOY_NOTIFICATIONS by that one pass, whose decided fields the
// held write carries once stored; at every step the lead checker holds.
func TestEachPassIsStoredInTheControlStoreBeforeTheNotificationsStream(t *testing.T) {
	w := startWorld(t)
	owner, _, proxy := w.acquire(t, 0, config(0, holderA))
	cipher := startCipher(t, "P01")
	cipher.dispatch.answer("P01", "acme/pub")
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{PassEvery: 20 * time.Millisecond}, "P01")
	// A pass record's body holds "projects"; a validation record's, empty, does not.
	hold := proxy.Withhold(native.AuthorityPassSubject, `"projects"`)
	ctx, cancel := context.WithCancel(testnats.Context(t))
	ran := make(chan error, 1)
	go func() { ran <- a.Run(ctx) }()
	defer func() {
		cancel()
		hold.Release()
		testwait.Receive(t, "the authority writer's Run to end", ran)
	}()

	long := map[int]bool{3: true, 7: true, 12: true, 18: true}
	for k := 1; k <= 20; k++ {
		testwait.Receive(t, "pass "+strconv.Itoa(k)+"'s record to leave the writer", hold.Held())
		lead := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{})
		if got := len(lead.Notifications.Passes()); lead.Ahead != 1 || got != k-1 {
			t.Fatalf("while pass %d's record is held, ENVOY_CONTROL leads by %d over %d passes, want by its copy alone over %d", k, lead.Ahead, got, k-1)
		}
		copies := lead.Control.Passes()
		copied := copies[len(copies)-1]
		if long[k] {
			time.Sleep(100 * time.Millisecond)
			if again := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}); again.Ahead != 1 || len(again.Control.Passes()) != len(copies) {
				t.Fatalf("after pass %d's record was held through a next pass's due time, ENVOY_CONTROL leads by %d with %d copies, want by the held pass's copy alone, of %d", k, again.Ahead, len(again.Control.Passes()), len(copies))
			}
		}
		held := hold
		hold = proxy.Withhold(native.AuthorityPassSubject, `"projects"`)
		held.Release()
		awaitPasses(t, w, k)
		if got := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Notifications.Passes()[k-1]; !fanouttest.SameDecided(got.Record, copied.Record) {
			t.Fatalf("pass %d was stored with %+v, want the decided fields of its copy, %+v", k, got.Record, copied.Record)
		}
	}
}

// awaitPasses waits until ENVOY_NOTIFICATIONS holds at least n pass records, read at its leader,
// and answers how many it holds.
func awaitPasses(t *testing.T, w *world, n int) int {
	t.Helper()
	return testwait.Until(t, "ENVOY_NOTIFICATIONS to hold "+strconv.Itoa(n)+" pass records", func() (int, bool) {
		got := 0
		for _, rec := range w.authorityRecords(t, 0) {
			if rec.pass != nil {
				got++
			}
		}
		return got, got >= n
	})
}

// passCopyUnder stores, as js, a message on ENVOY_CONTROL's pass subject under fence, as fan-out
// writes a pass copy: no Nats-Msg-Id, and the control fence's last sequence its one condition. Its
// body is no record's: the fence decides the write by its headers alone.
func passCopyUnder(t *testing.T, js jetstream.JetStream, fence store.Fence) (uint64, error) {
	t.Helper()
	return (&bus.Client{Conn: js.Conn()}).PublishIfLastSubjectSequence(testnats.Context(t), fence.Stream,
		bus.SubjectWrite{Subject: store.ControlPassSubject, Data: []byte(`{"test":"copy"}`)}, fence.Subject, fence.Seq)
}
