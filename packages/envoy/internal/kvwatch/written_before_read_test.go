package kvwatch_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// createdThenWritten is a watch that creates its watcher on the bucket and holds it until the test
// lets it go, as heldCreate does, once the watcher has received its whole scan, its nil included:
// a record the test writes while it holds is one the watcher's snapshot does not hold, which the
// watcher delivers only after its nil. It holds those later records back until the test delivers
// them, so the read completes with no delivery of them, as it does when such an update has not
// arrived by then. scanned closes once the scan's nil has arrived.
type createdThenWritten struct {
	scanned, release, deliver chan struct{}
	letOnce, deliverOnce      sync.Once
}

func newCreatedThenWritten(t *testing.T) *createdThenWritten {
	h := &createdThenWritten{scanned: make(chan struct{}), release: make(chan struct{}), deliver: make(chan struct{})}
	t.Cleanup(h.let)
	t.Cleanup(h.deliverLater)
	return h
}

// let hands the created watcher to the watch.
func (h *createdThenWritten) let() { h.letOnce.Do(func() { close(h.release) }) }

// deliverLater forwards the records the watcher delivered after its scan.
func (h *createdThenWritten) deliverLater() { h.deliverOnce.Do(func() { close(h.deliver) }) }

// step is the watch that holds its create on h.
func (h *createdThenWritten) step() watchStep {
	return func(ctx context.Context, kv jetstream.KeyValue, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
		watcher, err := kv.WatchAll(ctx, opts...)
		if err != nil {
			return nil, err
		}
		// The scan is forwarded while the watch is held, so its buffer holds the bucket's few
		// records and the nil.
		updates := make(chan jetstream.KeyValueEntry, 16)
		go func() {
			defer close(updates)
			scanning := true
			for entry := range watcher.Updates() {
				if !scanning {
					<-h.deliver
				}
				updates <- entry
				if scanning && entry == nil {
					scanning = false
					close(h.scanned)
				}
			}
		}()
		<-h.release
		return &forwardedWatcher{KeyWatcher: watcher, updates: updates}, nil
	}
}

// holdAt puts key in the copy at revision as if an earlier read had left it there, before any read
// begins.
func (s *seen) holdAt(key string, revision uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.keys.Delivered(kvwatch.Entry{Key: key, Op: kvwatch.OpPut, Revision: revision})
}

// A key written through to the copy after a read's watcher was created, and before that read
// began, survives the read's completion. The bucket holds it, but the watcher's snapshot does not:
// the scan delivers nothing of it, and the watcher delivers its record only after the scan's end.
// Its revision is past the stream's last sequence that the watch read before it created the
// watcher, and that is the read's evidence of it (kvwatch.Copy.BeginRead). A copy that dropped it
// would answer without a key its own write had just put there until that update arrived, and until
// the next read when the connection closed first. A key the copy held from before, at a revision
// the stream had reached by then and which the bucket no longer holds, is still swept.
func TestAKeyWrittenThroughBetweenAReadsCreateAndItsBeginSurvivesTheRead(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	putKeys(t, kv, "one")
	into := newSeen()
	into.holdAt("gone-from-the-bucket", 1)
	held := newCreatedThenWritten(t)
	w := kvwatch.New("test cache", scripted(kv, held.step()).handle(), into, kvwatch.WithStreamProbeInterval(0))
	t.Cleanup(w.Stop)
	w.Start()
	testwait.Receive(t, "the read's watcher to receive its whole scan", held.scanned)

	revision, err := kv.Put("written-through", []byte("1"))
	if err != nil {
		t.Fatalf("put written-through: %v", err)
	}
	if outcome := into.put(w, "written-through", revision); outcome != kvwatch.Applied {
		t.Fatalf("the write into the copy came to outcome %d, want Applied (%d)", outcome, kvwatch.Applied)
	}
	held.let()
	eventually(t, "the read's completion", w.Following)
	if !into.has("written-through") || into.has("gone-from-the-bucket") || !into.has("one") {
		t.Fatalf("after the read: written-through key %v, gone key %v, bucket key %v; want the written key and the bucket's kept, the gone key swept",
			into.has("written-through"), into.has("gone-from-the-bucket"), into.has("one"))
	}
}

// A key the copy took before a read's stream read, at a revision past the last sequence that
// stream read found, is no evidence for the read: the bucket's sequence space no longer reaches
// that revision - a JetStream restore keeps the stream's creation time, so the watch sees no
// recreated bucket - and the read removes the key when it does not find it, as it removes any key
// it does not find. The same key taken once the read's stream read had begun is the read's
// evidence of it, and it stays. A copy that marked by revision alone keeps the first through every
// read until one begins past its revision, which for a cache that reads only at a start or a
// rewatch can be never.
func TestAKeyTakenBeforeAReadsStreamReadIsNoEvidenceForIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		takenAfter bool
	}{
		{name: "taken before the read's stream read", takenAfter: false},
		{name: "taken after the read's stream read", takenAfter: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, kv := bucket(t, testnats.URL(t))
			w := kvwatch.New("test cache", kv, newSeen())
			copied := kvwatch.NewCopy(kvwatch.Rows[bool]{Decode: func(kvwatch.Entry) (bool, bool, error) { return true, true, nil }})
			kvwatch.SetStreamReads(w, 1)
			first := kvwatch.Read{LastSeq: 30, StreamRead: 1}
			copied.BeginRead(first)
			copied.CompleteRead(first)
			// The next read's setup is live from its stream read (stream read 2) to its BeginRead.
			var end func()
			if tc.takenAfter {
				end = kvwatch.BeginSetup(w)
				kvwatch.SetStreamReads(w, 2)
			}
			if outcome := copied.Put(w, w.Epoch(), "taken", true, 40); outcome != kvwatch.Applied {
				t.Fatalf("the write into the copy came to outcome %d, want Applied (%d)", outcome, kvwatch.Applied)
			}
			if !tc.takenAfter {
				end = kvwatch.BeginSetup(w)
				kvwatch.SetStreamReads(w, 2)
			}
			second := kvwatch.Read{LastSeq: 35, StreamRead: 2}
			copied.BeginRead(second)
			end()
			copied.CompleteRead(second)
			if _, kept := copied.Get("taken"); kept != tc.takenAfter {
				t.Fatalf("the key taken at revision 40 %s, before a read at 35: kept %v, want %v", tc.name, kept, tc.takenAfter)
			}
		})
	}
}

// Two watches that overlap and install in order, the earlier one first: a key written through
// after the later watch's stream read, and before either read began, survives the later read. The
// later watch's snapshot does not hold it, so only the later read's marks keep it, and the earlier
// read's BeginRead must leave its take for the later one, which the earlier read's stream read came
// before. A copy that dropped every take at each BeginRead would sweep it at the later read's end.
func TestAWriteInTheLaterOfTwoOverlappingWatchesGapSurvivesWhenTheyInstallInOrder(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	w := kvwatch.New("test cache", kv, newSeen())
	copied := kvwatch.NewCopy(kvwatch.Rows[bool]{Decode: func(kvwatch.Entry) (bool, bool, error) { return true, true, nil }})
	kvwatch.SetStreamReads(w, 1)
	first := kvwatch.Read{LastSeq: 10, StreamRead: 1}
	copied.BeginRead(first)
	copied.CompleteRead(first)
	// Two watches read the stream, the earlier at 20 (stream read 2) and the later at 30 (stream
	// read 3), and the write lands after both, at 40, while both setups are live.
	earlier := kvwatch.BeginSetup(w)
	later := kvwatch.BeginSetup(w)
	kvwatch.SetStreamReads(w, 3)
	if outcome := copied.Put(w, w.Epoch(), "K", true, 40); outcome != kvwatch.Applied {
		t.Fatalf("the write at 40 came to outcome %d, want Applied (%d)", outcome, kvwatch.Applied)
	}
	copied.BeginRead(kvwatch.Read{LastSeq: 20, StreamRead: 2})
	earlier()
	last := kvwatch.Read{LastSeq: 30, StreamRead: 3}
	copied.BeginRead(last)
	later()
	copied.CompleteRead(last)
	if _, kept := copied.Get("K"); !kept {
		t.Fatal("the write at 40, after the later watch's stream read, was swept by the later read")
	}
}

// A take after the stream read of a watch that never installs is evidence for the read that does,
// whose stream read came before it: the watch that installs read the stream (stream read 1), a
// second watch read it too (stream read 2) and was discarded, and a key written through then, at
// 40, past the installed read's last sequence, is a record the installed read's snapshot does not
// hold. A copy that kept only takes stamped with the installing read's own count would sweep it.
// The next read, whose stream read comes after the take, finds no evidence in it.
func TestATakeAfterADiscardedWatchsStreamReadIsEvidenceForTheReadThatInstalls(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	w := kvwatch.New("test cache", kv, newSeen())
	copied := kvwatch.NewCopy(kvwatch.Rows[bool]{Decode: func(kvwatch.Entry) (bool, bool, error) { return true, true, nil }})
	// The watch that installs read the stream first (stream read 1), the discarded one second
	// (stream read 2), and the write lands while both setups are live.
	installed := kvwatch.BeginSetup(w)
	discarded := kvwatch.BeginSetup(w)
	kvwatch.SetStreamReads(w, 2)
	if outcome := copied.Put(w, w.Epoch(), "K", true, 40); outcome != kvwatch.Applied {
		t.Fatalf("the write at 40 came to outcome %d, want Applied (%d)", outcome, kvwatch.Applied)
	}
	discarded()
	first := kvwatch.Read{LastSeq: 30, StreamRead: 1}
	copied.BeginRead(first)
	installed()
	copied.CompleteRead(first)
	if _, kept := copied.Get("K"); !kept {
		t.Fatal("the write at 40, after the installed read's stream read, was swept by that read")
	}
	next := kvwatch.BeginSetup(w)
	kvwatch.SetStreamReads(w, 3)
	second := kvwatch.Read{LastSeq: 35, StreamRead: 3}
	copied.BeginRead(second)
	next()
	copied.CompleteRead(second)
	if _, kept := copied.Get("K"); kept {
		t.Fatal("the write at 40 was kept by a read whose stream read came after it, with no delivery of it")
	}
}

// The first read of a bucket deleted and created again marks nothing of the old bucket, even a
// take in its own gap: a key written through the old bucket's handle (epoch 0) at 500, after the
// read's stream read, names a revision of the old bucket, which says nothing of what the new one,
// whose stream had stored 3 records and whose first read is of epoch 1, holds. The read takes the
// copy into the new epoch before it marks, so the key is swept when the read does not find it, and
// its record, if the new bucket holds one, is taken when the watcher delivers it. Marking first
// would keep the old bucket's value.
func TestARecreatedBucketsFirstReadMarksNothingOfTheOldBucket(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	w := kvwatch.New("test cache", kv, newSeen())
	copied := kvwatch.NewCopy(kvwatch.Rows[string]{Decode: func(entry kvwatch.Entry) (string, bool, error) {
		return string(entry.Value), true, nil
	}})
	end := kvwatch.BeginSetup(w)
	kvwatch.SetStreamReads(w, 2)
	if outcome := copied.Put(w, w.Epoch(), "K", "old", 500); outcome != kvwatch.Applied {
		t.Fatalf("the write at 500 came to outcome %d, want Applied (%d)", outcome, kvwatch.Applied)
	}
	recreated := kvwatch.Read{Epoch: 1, Recreated: true, LastSeq: 3, StreamRead: 2}
	copied.BeginRead(recreated)
	end()
	copied.CompleteRead(recreated)
	if value, kept := copied.Get("K"); kept {
		t.Fatalf("after the recreated bucket's first read: K kept as %q, want it removed with its fence", value)
	}
	if err := copied.Delivered(kvwatch.Entry{Key: "K", Op: kvwatch.OpPut, Value: []byte("new"), Revision: 4}); err != nil {
		t.Fatalf("deliver K at 4: %v", err)
	}
	if value, _ := copied.Get("K"); value != "new" {
		t.Fatalf("after the new bucket's record at 4: K = %q, want %q", value, "new")
	}
}

// A write the fence drops is no evidence for a read, through each write site: a write-through
// (Put), a record read back (Apply) and a delete whose record the cache could not read back
// (Evict). After a restore that keeps the stream's creation time and moves its sequence back to
// 33, a key the copy took at 40 is written again in a read's gap, at 34: the fence drops that
// write (34 < 40), and the read, whose snapshot holds no record of the key, removes it and its
// fence, so the restored bucket's record at 34 is taken when the watcher delivers it. Counting the
// dropped write would mark the key on the fence's 40, keep its value from before the restore, and
// drop the bucket's own update until its revision passed 40.
func TestAWriteTheFenceDropsIsNoEvidenceForARead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		write func(*testing.T, *kvwatch.Copy[string], *kvwatch.Watcher) kvwatch.Outcome
	}{
		{name: "Put", write: func(_ *testing.T, copied *kvwatch.Copy[string], w *kvwatch.Watcher) kvwatch.Outcome {
			return copied.Put(w, w.Epoch(), "K", "post-restore", 34)
		}},
		{name: "Apply", write: func(t *testing.T, copied *kvwatch.Copy[string], w *kvwatch.Watcher) kvwatch.Outcome {
			outcome, err := copied.Apply(w, w.Epoch(), kvwatch.Entry{Key: "K", Op: kvwatch.OpPut, Value: []byte("post-restore"), Revision: 34})
			if err != nil {
				t.Fatalf("apply K at 34: %v", err)
			}
			return outcome
		}},
		{name: "Evict", write: func(_ *testing.T, copied *kvwatch.Copy[string], w *kvwatch.Watcher) kvwatch.Outcome {
			return copied.Evict(w, w.Epoch(), "K", 34)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, kv := bucket(t, testnats.URL(t))
			w := kvwatch.New("test cache", kv, newSeen())
			copied := kvwatch.NewCopy(kvwatch.Rows[string]{Decode: func(entry kvwatch.Entry) (string, bool, error) {
				return string(entry.Value), true, nil
			}})
			kvwatch.SetStreamReads(w, 1)
			first := kvwatch.Read{LastSeq: 30, StreamRead: 1}
			copied.BeginRead(first)
			copied.CompleteRead(first)
			if outcome := copied.Put(w, w.Epoch(), "K", "pre-restore", 40); outcome != kvwatch.Applied {
				t.Fatalf("the write at 40 came to outcome %d, want Applied (%d)", outcome, kvwatch.Applied)
			}
			// The restore moves the stream back to 33; the next read's stream read begins, and the
			// write at 34 lands in its gap, while its setup is live.
			end := kvwatch.BeginSetup(w)
			kvwatch.SetStreamReads(w, 2)
			if outcome := tc.write(t, &copied, w); outcome != kvwatch.Fenced {
				t.Fatalf("the %s at 34 came to outcome %d, want Fenced (%d)", tc.name, outcome, kvwatch.Fenced)
			}
			restored := kvwatch.Read{LastSeq: 33, StreamRead: 2}
			copied.BeginRead(restored)
			end()
			copied.CompleteRead(restored)
			if value, kept := copied.Get("K"); kept {
				t.Fatalf("after the read: K kept as %q, want it removed with its fence", value)
			}
			if err := copied.Delivered(kvwatch.Entry{Key: "K", Op: kvwatch.OpPut, Value: []byte("post-restore"), Revision: 34}); err != nil {
				t.Fatalf("deliver K at 34: %v", err)
			}
			if value, _ := copied.Get("K"); value != "post-restore" {
				t.Fatalf("after the restored bucket's record at 34: K = %q, want %q", value, "post-restore")
			}
		})
	}
}

// fenceLen is how many keys the copy's fence holds, and takenLen how many keys it holds gap evidence
// for (kvwatch.Copy.stamp).
func (s *seen) fenceLen() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.keys.FenceLen()
}

func (s *seen) takenLen() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return kvwatch.TakenLen(&s.keys)
}

// A marker delivered in a read's stream-read gap cannot erase a local delete fence. A local delete
// of K at 40 lands after the next read's stream read, at 35, and before its BeginRead, while that
// read's setup is live; the watcher still current delivers the delete's marker, and the copy is
// complete through 40. The fence is not forgotten while the setup is live, so the new read's
// snapshot, which still holds K's put at 20, cannot put K back; the fence survives the read's
// completion at 35 and refuses a delayed local put at 38. The control, with no setup live, forgets
// the fence at the marker, and the snapshot's put then restores the deleted key.
func TestAMarkerInTheStreamReadGapCannotEraseALocalDeleteFence(t *testing.T) {
	for _, tc := range []struct {
		name string
		live bool
	}{
		{name: "a setup live across the gap", live: true},
		{name: "the control: no setup live", live: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, copied := copyRow(t)
			kvwatch.SetStreamReads(w, 1)
			first := kvwatch.Read{LastSeq: 30, StreamRead: 1}
			copied.BeginRead(first)
			deliver(t, copied, kvwatch.Entry{Key: "K", Op: kvwatch.OpPut, Value: []byte("scanned"), Revision: 20})
			copied.CompleteRead(first)
			kvwatch.SetThrough(w, 30)
			end := func() {}
			if tc.live {
				end = kvwatch.BeginSetup(w)
			}
			kvwatch.SetStreamReads(w, 2)
			if outcome := copied.Evict(w, w.Epoch(), "K", 40); outcome != kvwatch.Applied {
				t.Fatalf("the local delete of K at 40 came to outcome %d, want Applied (%d)", outcome, kvwatch.Applied)
			}
			deliver(t, copied, kvwatch.Entry{Key: "K", Op: kvwatch.OpDelete, Revision: 40})
			kvwatch.SetThrough(w, 40)
			copied.CleanupFences(w)
			second := kvwatch.Read{LastSeq: 35, StreamRead: 2}
			copied.BeginRead(second)
			end()
			deliver(t, copied, kvwatch.Entry{Key: "K", Op: kvwatch.OpPut, Value: []byte("scanned"), Revision: 20})
			copied.CompleteRead(second)
			kvwatch.SetThrough(w, 35)
			copied.CleanupFences(w)
			if !tc.live {
				if value, held := copied.Get("K"); !held || value != "scanned" {
					t.Fatalf("with no setup live the snapshot's put left K = %q (%v); the control expects the fence forgotten at the marker and K put back", value, held)
				}
				return
			}
			if value, held := copied.Get("K"); held || copied.FenceFor(w.Epoch(), "K") != 40 {
				t.Fatalf("after the read whose gap held the marker: K = %q (%v) at the fence %d, want K absent and fenced at 40",
					value, held, copied.FenceFor(w.Epoch(), "K"))
			}
			if outcome := copied.Put(w, w.Epoch(), "K", "delayed", 38); outcome != kvwatch.Fenced {
				t.Fatalf("the delayed local put of K at 38 came to outcome %d, want Fenced (%d)", outcome, kvwatch.Fenced)
			}
			if value, held := copied.Get("K"); held {
				t.Fatalf("the delayed local put of K at 38 put K back as %q", value)
			}
		})
	}
}

// A discarded read does not hold the fences of deleted keys. A re-read of a generation already
// replaced reads the stream and creates its watcher, held there, so its setup is live; meanwhile the
// current watcher delivers a key's delete marker, and a local write lands. The live setup holds the
// marker's fence and keeps the write's gap evidence; once the re-read is discarded, with no later
// record, the setup's exit forgets the fence and drops the evidence no read can consume, and later
// local writes, with no setup live, keep none. With an earlier setup still live beside it, the
// discard keeps the evidence for that setup, whose read consumes it at its install.
func TestADiscardedReadDoesNotHoldDeletedKeyFences(t *testing.T) {
	t.Run("the discarded setup alone", func(t *testing.T) {
		uri := testnats.URL(t)
		_, kv := bucket(t, uri)
		putKeys(t, kv, "live", "doomed")
		into := newSeen()
		held := newHeldCreate(t)
		handle := scripted(kv, nil, held.step()).handle()
		w := kvwatch.New("test cache", handle, into, kvwatch.WithStreamProbeInterval(0))
		t.Cleanup(w.Stop)
		w.Start()
		eventually(t, "the first read's completion", w.Following)
		discarded := make(chan error, 1)
		go func() { discarded <- kvwatch.RereadOn(w, handle, kvwatch.Generation(w)+1) }()
		wait(t, held.created, "the discarded re-read to create its watcher")
		if err := kv.Delete("doomed"); err != nil {
			t.Fatalf("delete doomed: %v", err)
		}
		eventually(t, "the current watcher to deliver doomed's marker", func() bool { return !into.has("doomed") })
		if fences := into.fenceLen(); fences != 2 {
			t.Fatalf("while the re-read's setup is live the fence holds %d keys, want live and doomed's marker", fences)
		}
		revision, err := kv.Put("local", []byte("1"))
		if err != nil {
			t.Fatalf("put local: %v", err)
		}
		if outcome := into.put(w, "local", revision); outcome != kvwatch.Applied {
			t.Fatalf("the local write came to outcome %d, want Applied (%d)", outcome, kvwatch.Applied)
		}
		if taken := into.takenLen(); taken != 1 {
			t.Fatalf("the local write in the live setup's gap left %d keys of evidence, want 1", taken)
		}
		held.let()
		if err := testwait.Receive(t, "the discarded re-read to return", discarded); err != nil {
			t.Fatalf("the discarded re-read: %v", err)
		}
		eventually(t, "the setup's exit to forget doomed's fence and drop the evidence", func() bool {
			return into.fenceLen() == 2 && into.takenLen() == 0
		})
		for _, key := range []string{"after-1", "after-2"} {
			revision, err := kv.Put(key, []byte("1"))
			if err != nil {
				t.Fatalf("put %s: %v", key, err)
			}
			into.put(w, key, revision)
		}
		if taken := into.takenLen(); taken != 0 {
			t.Fatalf("local writes with no setup live left %d keys of evidence, want none", taken)
		}
	})
	t.Run("an earlier setup still live", func(t *testing.T) {
		uri := testnats.URL(t)
		_, kv := bucket(t, uri)
		putKeys(t, kv, "live")
		into := newSeen()
		w := kvwatch.New("test cache", kv, into, kvwatch.WithStreamProbeInterval(0))
		t.Cleanup(w.Stop)
		w.Start()
		eventually(t, "the first read's completion", w.Following)
		earlier, later := newHeldCreate(t), newHeldCreate(t)
		installed := make(chan error, 1)
		go func() { installed <- kvwatch.WatchOn(w, scripted(kv, earlier.step()).handle()) }()
		wait(t, earlier.created, "the earlier setup to create its watcher")
		discarded := make(chan error, 1)
		go func() { discarded <- kvwatch.RereadOn(w, scripted(kv, later.step()).handle(), kvwatch.Generation(w)+1) }()
		wait(t, later.created, "the later setup to create its watcher")
		revision, err := kv.Put("local", []byte("1"))
		if err != nil {
			t.Fatalf("put local: %v", err)
		}
		into.put(w, "local", revision)
		later.let()
		if err := testwait.Receive(t, "the later setup to be discarded", discarded); err != nil {
			t.Fatalf("the discarded re-read: %v", err)
		}
		if taken := into.takenLen(); taken != 1 {
			t.Fatalf("after the later setup's discard, with the earlier one live, the copy keeps %d keys of evidence, want the local write's", taken)
		}
		earlier.let()
		if err := testwait.Receive(t, "the earlier setup to install", installed); err != nil {
			t.Fatalf("the earlier setup: %v", err)
		}
		eventually(t, "the earlier setup's read to complete", w.Following)
		eventually(t, "the evidence to be dropped once no setup is live", func() bool { return into.takenLen() == 0 })
		if !into.has("local") || !into.has("live") {
			t.Fatalf("after the earlier setup's read: local %v, live %v; want both kept", into.has("local"), into.has("live"))
		}
	})
}

// A completed read distinguishes a missing row from records that remove one. Callers that need
// that distinction set Swept; callers that leave it nil keep receiving every removal in Removed.
func TestACompletedReadHasItsOwnRemovalHook(t *testing.T) {
	t.Parallel()
	for _, separate := range []bool{true, false} {
		name := "with Swept"
		if !separate {
			name = "with nil Swept"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var removed, swept []string
			malformed := errors.New("malformed value")
			rows := kvwatch.Rows[string]{
				Decode: func(entry kvwatch.Entry) (string, bool, error) {
					value := string(entry.Value)
					if value == "malformed" {
						return "", false, malformed
					}
					return value, value != "unkept", nil
				},
				Removed: func(key, value string) { removed = append(removed, key+"="+value) },
			}
			if separate {
				rows.Swept = func(key, value string) { swept = append(swept, key+"="+value) }
			}
			copied := kvwatch.NewCopy(rows)
			deliver := func(key, value string, op kvwatch.Op, revision uint64) error {
				return copied.Delivered(kvwatch.Entry{Key: key, Value: []byte(value), Op: op, Revision: revision})
			}
			for _, key := range []string{"missing", "marked", "deleted", "purged", "malformed", "unkept"} {
				if err := deliver(key, "cached", kvwatch.OpPut, 1); err != nil {
					t.Fatalf("seed %s: %v", key, err)
				}
			}
			copied.BeginRead(kvwatch.Read{})
			for _, entry := range []kvwatch.Entry{
				{Key: "marked", Value: []byte("cached"), Op: kvwatch.OpPut, Revision: 1},
				{Key: "deleted", Op: kvwatch.OpDelete, Revision: 2},
				{Key: "purged", Op: kvwatch.OpPurge, Revision: 2},
				{Key: "unkept", Value: []byte("unkept"), Op: kvwatch.OpPut, Revision: 2},
			} {
				if err := copied.Delivered(entry); err != nil {
					t.Fatalf("deliver %s: %v", entry.Key, err)
				}
			}
			if err := deliver("malformed", "malformed", kvwatch.OpPut, 2); !errors.Is(err, malformed) {
				t.Fatalf("deliver the malformed value: %v, want %v", err, malformed)
			}
			wantRemoved := []string{"deleted=cached", "purged=cached", "unkept=cached", "malformed=cached"}
			if !slices.Equal(removed, wantRemoved) || len(swept) != 0 {
				t.Fatalf("before completion: Removed %v, Swept %v; want Removed %v and no Swept", removed, swept, wantRemoved)
			}

			copied.CompleteRead(kvwatch.Read{})

			var wantSwept []string
			if separate {
				wantSwept = []string{"missing=cached"}
			} else {
				wantRemoved = append(wantRemoved, "missing=cached")
			}
			if !slices.Equal(removed, wantRemoved) || !slices.Equal(swept, wantSwept) {
				t.Fatalf("after completion: Removed %v, Swept %v; want Removed %v, Swept %v", removed, swept, wantRemoved, wantSwept)
			}
			if value, kept := copied.Get("marked"); !kept || value != "cached" || copied.Len() != 1 {
				t.Fatalf("the marked row = %q, kept %v, cache size %d; want cached as the only row", value, kept, copied.Len())
			}
			if revision := copied.FenceFor(0, "missing"); revision != 0 {
				t.Fatalf("the completed read left the missing row's fence at %d, want none", revision)
			}
			copied.BeginRead(kvwatch.Read{})
			if err := deliver("marked", "cached", kvwatch.OpPut, 1); err != nil {
				t.Fatalf("refill the unchanged row: %v", err)
			}
			copied.CompleteRead(kvwatch.Read{})
			if !slices.Equal(removed, wantRemoved) || !slices.Equal(swept, wantSwept) {
				t.Fatalf("an unchanged refill changed the hooks: Removed %v, Swept %v", removed, swept)
			}
		})
	}
}

func TestAResumedReadKeepsRowsWithoutCallingRemovalHooks(t *testing.T) {
	t.Parallel()
	var removed, swept []string
	copied := kvwatch.NewCopy(kvwatch.Rows[string]{
		Decode: func(entry kvwatch.Entry) (string, bool, error) {
			return string(entry.Value), true, nil
		},
		Removed: func(key, value string) { removed = append(removed, key+"="+value) },
		Swept:   func(key, value string) { swept = append(swept, key+"="+value) },
	})
	for _, key := range []string{"unchanged", "changed"} {
		if err := copied.Delivered(kvwatch.Entry{Key: key, Value: []byte("before"), Op: kvwatch.OpPut, Revision: 1}); err != nil {
			t.Fatalf("seed %s: %v", key, err)
		}
	}
	resumed := kvwatch.Read{Resumed: true}
	copied.BeginRead(resumed)
	update := kvwatch.Entry{Key: "changed", Value: []byte("after"), Op: kvwatch.OpPut, Revision: 2}
	if err := copied.Delivered(update); err != nil {
		t.Fatalf("deliver the resumed update: %v", err)
	}
	copied.CompleteRead(resumed)
	if value, held := copied.Get("unchanged"); !held || value != "before" {
		t.Fatalf("after the resumed read: unchanged = %q, held %v; want before, held", value, held)
	}
	if value, held := copied.Get("changed"); !held || value != "after" {
		t.Fatalf("after the resumed read: changed = %q, held %v; want after, held", value, held)
	}
	if len(removed) != 0 || len(swept) != 0 {
		t.Fatalf("the resumed read called removal hooks: Removed %v, Swept %v", removed, swept)
	}

	whole := kvwatch.Read{}
	copied.BeginRead(whole)
	if err := copied.Delivered(update); err != nil {
		t.Fatalf("deliver the whole read's row: %v", err)
	}
	copied.CompleteRead(whole)
	if _, held := copied.Get("unchanged"); held {
		t.Fatal("the whole read kept a row it found no evidence of")
	}
	if len(removed) != 0 || !slices.Equal(swept, []string{"unchanged=before"}) {
		t.Fatalf("after the whole read: Removed %v, Swept %v; want no Removed and Swept [unchanged=before]", removed, swept)
	}
}
