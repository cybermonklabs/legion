package kvwatch_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// createdThenWritten is a watch that creates its watcher on the bucket and holds it until the test
// lets it go, as heldCreate does, once the watcher has received its whole scan, its nil included:
// a record the test writes while it holds is one the watcher's snapshot does not hold, which the
// watcher delivers only after its nil. It holds those later records back until the test delivers
// them (deliverLater), as when such an update has not arrived by the scan's end; the read waits for
// them before it completes (completeRead). scanned closes once the scan's nil has arrived, and
// holding once the watch has taken the first record after it and holds it. A record the test sends
// on inject is delivered after those, in the order the watcher's goroutine takes it.
type createdThenWritten struct {
	scanned, holding, release, deliver chan struct{}
	inject                             chan jetstream.KeyValueEntry
	letOnce, holdOnce, deliverOnce     sync.Once
}

func newCreatedThenWritten(t *testing.T) *createdThenWritten {
	h := &createdThenWritten{scanned: make(chan struct{}), holding: make(chan struct{}), release: make(chan struct{}),
		deliver: make(chan struct{}), inject: make(chan jetstream.KeyValueEntry)}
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
	return func(ctx context.Context, kv jetstream.KeyValue) (jetstream.KeyWatcher, error) {
		watcher, err := kv.WatchAll(ctx)
		if err != nil {
			return nil, err
		}
		// The scan is forwarded while the watch is held, so its buffer holds the bucket's few
		// records and the nil.
		updates := make(chan jetstream.KeyValueEntry, 16)
		go func() {
			defer close(updates)
			scanning := true
			source := watcher.Updates()
			for {
				var entry jetstream.KeyValueEntry
				select {
				case delivered, open := <-source:
					if !open {
						return
					}
					entry = delivered
				case entry = <-h.inject:
				case <-ctx.Done():
					return
				}
				if !scanning {
					h.holdOnce.Do(func() { close(h.holding) })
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

// heldRead is a watcher whose read waits past its scan's end for written-through, a record stored
// after its watch made its consumer, which the watch holds (createdThenWritten) until the test
// delivers it (held.deliverLater).
type heldRead struct {
	w        *kvwatch.Watcher
	held     *createdThenWritten
	into     *seen
	timers   *pending
	revision uint64
}

// heldReadSetup shapes startHeldRead: the seen the copy is (nil: a new one), the cache the watcher
// feeds (nil: that seen), what the row does once written-through is stored, with its revision, the
// watcher's options beside the timers', and the JetStream its reads of the bucket's stream go
// through (nil: the bucket's own).
type heldReadSetup struct {
	into    *seen
	cache   kvwatch.Cache
	written func(*kvwatch.Watcher, *seen, uint64)
	options []kvwatch.Option
	streams jetstream.JetStream
}

// startHeldRead starts, on kv's bucket holding "one", a watcher whose read is held as heldRead says,
// its waits kept on pending timers (WithAfterFunc, WithScanIdleAfterFunc), and returns once the
// watch holds written-through and the read has either completed or armed its second idle wait,
// the one a read waiting past its scan's end arms.
func startHeldRead(t *testing.T, kv bus.KeyValue, setup heldReadSetup) *heldRead {
	t.Helper()
	putKeys(t, kv, "one")
	r := &heldRead{held: newCreatedThenWritten(t), into: setup.into, timers: &pending{}}
	if r.into == nil {
		r.into = newSeen()
	}
	cache := setup.cache
	if cache == nil {
		cache = r.into
	}
	options := append([]kvwatch.Option{kvwatch.WithAfterFunc(r.timers.afterFunc()), kvwatch.WithScanIdleAfterFunc(r.timers.idleFunc())},
		setup.options...)
	script := scripted(kv, r.held.step())
	if setup.streams != nil {
		script.streams = setup.streams
	}
	r.w = kvwatch.New("test cache", script.handle(), cache, options...)
	t.Cleanup(r.w.Stop)
	r.w.Start()
	testwait.Receive(t, "the read's watcher to receive its whole scan", r.held.scanned)
	revision, err := kv.Put("written-through", []byte("1"))
	if err != nil {
		t.Fatalf("put written-through: %v", err)
	}
	r.revision = revision
	if setup.written != nil {
		setup.written(r.w, r.into, revision)
	}
	r.held.let()
	testwait.Receive(t, "the watch to hold the record stored after its create", r.held.holding)
	// The scan arms one idle wait as the read installs; a read that waits past its scan's end for
	// the held record arms a second, and one that completed at that end follows its bucket.
	eventually(t, "the read to wait for the held record, or to complete", func() bool {
		return r.w.Following() || len(r.timers.idleWaits()) >= 2
	})
	return r
}

// A key written through to the copy after a read's watcher was created, and before that read
// began, is in the copy once the read completes, and the read does not complete before its watcher
// has delivered the key's record. The bucket holds the record, but the watcher's snapshot does not:
// the scan delivers nothing of it, and the watcher delivers it only after the scan's end. A read
// that completed at that end would follow its bucket without a record another writer stored there,
// so the read waits, once its scan has ended, for its watcher to deliver the newest record of its
// keys (completeRead), and arms the scan's idle wait for it. Its revision is past the stream's last
// sequence that the watch read before it created the watcher. A key the copy held from before, at
// a revision the stream had reached by then and which the bucket no longer holds, is still swept.
func TestAKeyWrittenThroughBetweenAReadsCreateAndItsBeginSurvivesTheRead(t *testing.T) {
	t.Parallel()
	_, kv := bucket(t, testnats.URL(t))
	into := newSeen()
	into.holdAt("gone-from-the-bucket", 1)
	r := startHeldRead(t, kv, heldReadSetup{
		into: into,
		written: func(w *kvwatch.Watcher, into *seen, revision uint64) {
			if outcome := into.put(w, "written-through", revision); outcome != kvwatch.Applied {
				t.Fatalf("the write into the copy came to outcome %d, want Applied (%d)", outcome, kvwatch.Applied)
			}
		},
		options: []kvwatch.Option{kvwatch.WithStreamProbeInterval(0)},
	})
	if r.w.Following() {
		t.Fatal("the read completed at its scan's end, before its watcher delivered the record stored after its create")
	}
	r.held.deliverLater()
	eventually(t, "the read's completion", r.w.Following)
	if !r.into.has("written-through") || r.into.has("gone-from-the-bucket") || !r.into.has("one") {
		t.Fatalf("after the read: written-through key %v, gone key %v, bucket key %v; want the written key and the bucket's kept, the gone key swept",
			r.into.has("written-through"), r.into.has("gone-from-the-bucket"), r.into.has("one"))
	}
}

// A read waiting past its scan's end for the record stored after its create completes nothing when
// its bucket was deleted and created again meanwhile, in each order the finding can come in:
//   - the probe found the recreate before the record arrived, and the read, whose right to
//     complete that took (completes), sends no stream read of its own;
//   - no probe found it, and the read's own read of the stream, once the record arrives, does
//     (finishWaitedRead);
//   - the probe's finding lands inside the read's own stream read, which the server answered
//     from before the recreate reached it (probeBesideRead): that read finds the stream the read
//     was installed on, and only the read's lost right (completes's reading term, read again by
//     finishRead) refuses the completion.
//
// A read that completed then would sweep the deleted bucket's copy and serve it as following,
// releasing WaitComplete, until the re-read installs. The test sends a record of the new bucket
// after the held one; it is applied only once the held record's handling has run, so by then the
// cache has seen every completion the held record caused, and the held record itself is in the
// copy, which shows the read reached the record it waited for. Its wait for that record ends with
// it, so past the stale bound ReadErr reports nothing (endWait, which finishWaitedRead calls on a
// replaced or unread stream).
func TestAReadWaitingForItsNewestRecordCompletesNothingOnceItsBucketWasRecreated(t *testing.T) {
	t.Parallel()
	for _, found := range []struct {
		name string
		// probe fires the probe once the bucket is recreated, before the record arrives; inside
		// lands its finding inside the read's own stream read instead.
		probe, inside bool
	}{
		{name: "the probe found the recreate", probe: true},
		{name: "the read's own stream read finds the recreate"},
		{name: "the probe's finding lands inside the read's own stream read", inside: true},
	} {
		t.Run(found.name, func(t *testing.T) {
			t.Parallel()
			conn, kv := bucket(t, testnats.URL(t))
			sentinelApplied := make(chan struct{})
			clock := newClock()
			into := newSeen()
			streams := &probeBesideRead{HeldStreamRead: kvwatchtest.NewHeldStreamRead(t, kv.Streams())}
			r := startHeldRead(t, kv, heldReadSetup{
				into: into,
				cache: withApply{seen: into, before: func(entry natsgo.KeyValueEntry) {
					if entry.Key() == "fresh" {
						close(sentinelApplied)
					}
				}},
				streams: streams,
				options: []kvwatch.Option{kvwatch.WithNow(clock.Now)},
			})
			if r.w.Following() {
				t.Fatal("the read completed at its scan's end, before its watcher delivered the record stored after its create")
			}
			installedOn := streamInfo(t, kv)
			recreated := recreate(t, conn, "fresh")
			probe := r.timers.last(t, probeEvery)
			if found.probe {
				probe.fire()
				if r.w.Following() || len(r.timers.armed(rereadNow)) != 1 {
					t.Fatalf("after the probe found a new stream: Following %v, %d re-reads armed; want not following, one re-read armed",
						r.w.Following(), len(r.timers.armed(rereadNow)))
				}
			}
			if found.inside {
				probed := make(chan struct{})
				streams.Hold()
				go func() {
					defer close(probed)
					probe.fire()
				}()
				testwait.Receive(t, "the probe's read of the stream to be sent", streams.Reached())
				streams.answerStale(installedOn, probed)
			}
			r.held.deliverLater()
			offer(t, "the held watch to take the record sent after the held one", r.held.inject, jetStreamEntry(t, wrap(t, conn, recreated), "fresh"))
			testwait.Receive(t, "the record sent after the held one to be applied", sentinelApplied)
			if completed := r.into.completions(); len(completed) != 0 || r.w.Following() || len(r.timers.armed(rereadNow)) != 1 || !r.into.has("written-through") {
				t.Fatalf("after the held record arrived: %d reads completed (%+v), Following %v, %d re-reads armed, held record applied %v; want none completed, not following, one re-read armed, the held record applied",
					len(completed), completed, r.w.Following(), len(r.timers.armed(rereadNow)), r.into.has("written-through"))
			}
			clock.advance(pastTheBound)
			if err := r.w.ReadErr(); err != nil {
				t.Fatalf("ReadErr past the stale bound after the held record arrived = %v, want nil: the read's wait ended with it", err)
			}
		})
	}
}

// probeBesideRead lands the probe's finding inside the read's own stream read. Its held read
// (kvwatchtest.HeldStreamRead's Hold) is the probe's. The read after it, once answerStale arms it
// (the read's own, before its completion), lets the held one go, waits until the probe has
// recorded what it found (probed), and is answered with installedOn, the stream the read was
// installed on, as a read the server answered before the recreate reached it would be. Every other
// read is the server's.
type probeBesideRead struct {
	*kvwatchtest.HeldStreamRead
	stale atomic.Pointer[staleAnswer]
}

// staleAnswer is the stream probeBesideRead answers the read's own stream read with, once the
// probe has recorded its finding.
type staleAnswer struct {
	installedOn *jetstream.StreamInfo
	probed      <-chan struct{}
}

// answerStale arms k's next read to answer with installedOn once probed closes.
func (k *probeBesideRead) answerStale(installedOn *jetstream.StreamInfo, probed <-chan struct{}) {
	k.stale.Store(&staleAnswer{installedOn: installedOn, probed: probed})
}

func (k *probeBesideRead) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	answer := k.stale.Swap(nil)
	if answer == nil {
		return k.HeldStreamRead.Stream(ctx, name)
	}
	k.Let()
	select {
	case <-answer.probed:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	stream, err := k.HeldStreamRead.JetStream.Stream(ctx, name)
	if err != nil {
		return nil, err
	}
	return staleStream{Stream: stream, info: answer.installedOn}, nil
}

// streamInfo is kv's bucket's stream as the server answers it now.
func streamInfo(t *testing.T, kv bus.KeyValue) *jetstream.StreamInfo {
	t.Helper()
	stream, err := kv.Streams().Stream(testwait.Context(t), "KV_"+kv.Bucket())
	if err != nil {
		t.Fatalf("read the bucket's stream: %v", err)
	}
	return stream.CachedInfo()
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
			copied.BeginRead(kvwatch.Read{LastSeq: 30, StreamRead: 1})
			copied.CompleteRead()
			if tc.takenAfter {
				kvwatch.SetStreamReads(w, 2)
			}
			if outcome := copied.Put(w, w.Epoch(), "taken", true, 40); outcome != kvwatch.Applied {
				t.Fatalf("the write into the copy came to outcome %d, want Applied (%d)", outcome, kvwatch.Applied)
			}
			kvwatch.SetStreamReads(w, 2)
			copied.BeginRead(kvwatch.Read{LastSeq: 35, StreamRead: 2})
			copied.CompleteRead()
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
	copied.BeginRead(kvwatch.Read{LastSeq: 10, StreamRead: 1})
	copied.CompleteRead()
	// Two watches read the stream, the earlier at 20 (stream read 2) and the later at 30 (stream
	// read 3), and the write lands after both, at 40.
	kvwatch.SetStreamReads(w, 3)
	if outcome := copied.Put(w, w.Epoch(), "K", true, 40); outcome != kvwatch.Applied {
		t.Fatalf("the write at 40 came to outcome %d, want Applied (%d)", outcome, kvwatch.Applied)
	}
	copied.BeginRead(kvwatch.Read{LastSeq: 20, StreamRead: 2})
	copied.BeginRead(kvwatch.Read{LastSeq: 30, StreamRead: 3})
	copied.CompleteRead()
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
	kvwatch.SetStreamReads(w, 2)
	if outcome := copied.Put(w, w.Epoch(), "K", true, 40); outcome != kvwatch.Applied {
		t.Fatalf("the write at 40 came to outcome %d, want Applied (%d)", outcome, kvwatch.Applied)
	}
	copied.BeginRead(kvwatch.Read{LastSeq: 30, StreamRead: 1})
	copied.CompleteRead()
	if _, kept := copied.Get("K"); !kept {
		t.Fatal("the write at 40, after the installed read's stream read, was swept by that read")
	}
	kvwatch.SetStreamReads(w, 3)
	copied.BeginRead(kvwatch.Read{LastSeq: 35, StreamRead: 3})
	copied.CompleteRead()
	if _, kept := copied.Get("K"); kept {
		t.Fatal("the write at 40 was kept by a read whose stream read came after it, with no delivery of it")
	}
}

// The first read of a bucket deleted and created again marks nothing of the old bucket, even a
// take in its own gap: a key written through the old bucket's handle at 500, after the read's
// stream read, names a revision of the old bucket, which says nothing of what the new one, whose
// stream had stored 3 records, holds. The read clears the fence before it marks, so the key is
// swept when the read does not find it, and its record, if the new bucket holds one, is taken when
// the watcher delivers it. Marking first would keep the old bucket's value.
func TestARecreatedBucketsFirstReadMarksNothingOfTheOldBucket(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	w := kvwatch.New("test cache", kv, newSeen())
	copied := kvwatch.NewCopy(kvwatch.Rows[string]{Decode: func(entry kvwatch.Entry) (string, bool, error) {
		return string(entry.Value), true, nil
	}})
	kvwatch.SetStreamReads(w, 2)
	if outcome := copied.Put(w, w.Epoch(), "K", "old", 500); outcome != kvwatch.Applied {
		t.Fatalf("the write at 500 came to outcome %d, want Applied (%d)", outcome, kvwatch.Applied)
	}
	copied.BeginRead(kvwatch.Read{Recreated: true, LastSeq: 3, StreamRead: 2})
	copied.CompleteRead()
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
			copied.BeginRead(kvwatch.Read{LastSeq: 30, StreamRead: 1})
			copied.CompleteRead()
			if outcome := copied.Put(w, w.Epoch(), "K", "pre-restore", 40); outcome != kvwatch.Applied {
				t.Fatalf("the write at 40 came to outcome %d, want Applied (%d)", outcome, kvwatch.Applied)
			}
			// The restore moves the stream back to 33; the next read's stream read begins, and the
			// write at 34 lands in its gap.
			kvwatch.SetStreamReads(w, 2)
			if outcome := tc.write(t, &copied, w); outcome != kvwatch.Fenced {
				t.Fatalf("the %s at 34 came to outcome %d, want Fenced (%d)", tc.name, outcome, kvwatch.Fenced)
			}
			copied.BeginRead(kvwatch.Read{LastSeq: 33, StreamRead: 2})
			copied.CompleteRead()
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

			copied.CompleteRead()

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
			copied.CompleteRead()
			if !slices.Equal(removed, wantRemoved) || !slices.Equal(swept, wantSwept) {
				t.Fatalf("an unchanged refill changed the hooks: Removed %v, Swept %v", removed, swept)
			}
		})
	}
}
