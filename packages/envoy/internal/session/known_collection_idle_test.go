package session

import (
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A known-session store's chunk collection runs its pass on a bucket that takes no write after a
// read: the read's barrier is then the bucket stream's last message, and the pass first asks
// whether the store's copy has caught up with that last sequence (kvchunk.CollectionReady). The
// bucket holds the chunks of a record whose write stopped before its manifest, which no record
// names; the store's watcher then reads the bucket whole again, and nothing is written after that
// read. Once the chunks are past the collection grace, the pass collects every one of them and logs
// no skip. A copy that did not count the barrier its read passed would read itself one message
// behind its bucket at every pass, skip it with a WARN, and collect nothing until a write came.
func TestAChunkCollectionPassRunsOnAnIdleKnownSessionBucketAfterARead(t *testing.T) {
	const id = "ses_known_orphaned_chunks"
	ctx := testwait.Context(t)
	conn := kvchunktest.SmallPayloadNATS(t)
	clock := &knownClock{at: time.Now()}
	logs := &lockedLog{}
	log := slog.New(slog.NewTextHandler(logs, nil))
	known := newKnownSessions(conn, knownSessionsOpts{now: clock.Now, log: log})
	kv, err := openKnownBucket(ctx, conn, 1, knownBucketOpenWait, knownBucketServeWait)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	known.watcher = kvwatch.New("known session store", kv, knownCache{known}, kvwatch.WithLogger(log))
	// A pass whose copy is behind skips at once rather than after kvchunk.WriteBound: a copy caught
	// up answers before any wait.
	known.chunkBarrierWait = 20 * time.Millisecond
	t.Cleanup(known.StopWatch)
	known.watcher.Start()
	if err := known.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("the known-session cache did not become ready: %v", err)
	}

	record, err := json.Marshal(KnownSession{SessionID: id, Topics: kvchunktest.Topics("orphaned", 400), LastSeen: clock.Now().UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	// The chunks are written as a store writes them, and the manifest that would name them never is.
	written, err := kvchunk.Write(ctx, kv, id, record, nil, kvchunk.Layout{}, func([]byte) (uint64, error) {
		return 0, nil
	}, clock.Now, log, knownRecord)
	if err != nil || !written.Layout.Chunked() {
		t.Fatalf("write the chunks of a record past the max payload: %+v, %v", written, err)
	}
	orphans := written.Layout.Keys()
	if err := known.watcher.Rewatch(ctx, conn); err != nil {
		t.Fatalf("read the bucket again: %v", err)
	}
	testwait.UntilPolling(t, testwait.Poll, "the store's read of the bucket to complete", func() (bool, bool) {
		following := known.watch().Following()
		return following, following
	})

	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	barrier, err := js.GetLastMsg("KV_"+bus.KnownSessionBucket, "$KV."+bus.KnownSessionBucket+"."+bus.BarrierKey)
	if err != nil {
		t.Fatalf("read the read's barrier: %v", err)
	}
	state, err := kv.ReadStreamState(ctx)
	if err != nil {
		t.Fatalf("read the bucket's stream: %v", err)
	}
	if state.LastSeq != barrier.Sequence {
		t.Fatalf("the bucket's last message is at %d and the read's barrier at %d: this row needs a bucket that took no write after the read",
			state.LastSeq, barrier.Sequence)
	}

	clock.set(clock.Now().Add(kvchunk.Grace + time.Second))
	collected, err := known.collectChunks(ctx)
	if err != nil {
		t.Fatalf("the collection pass: %v", err)
	}
	if collected != len(orphans) {
		t.Fatalf("the collection pass on the idle bucket collected %d chunks, want the %d no record names; the store logged:\n%s",
			collected, len(orphans), logs.String())
	}
	if live := kvchunktest.LiveChunkKeys(t, kv.Legacy()); len(live) != 0 {
		t.Fatalf("after the collection pass the bucket holds chunks %v, want none", live)
	}
	if got := logs.String(); strings.Contains(got, "skipped chunk collection") {
		t.Fatalf("the collection pass collected every chunk and still logged a skip:\n%s", got)
	}
}
