package kvwatch_test

import (
	"log/slog"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// A watcher whose holder writes no key of its bucket (kvwatch.WithoutWrites) reads the newest
// message of every listed key from the stream's leader before its read completes, a delete or
// purge marker included, so a key deleted in the read's window is gone once the read completes,
// as the bucket no longer holds it. The server grants the reader the reads of the bucket alone
// (natsgrant.KVRead) while its admin writes the bucket. A key is put before the read's consumer
// is made, so the read's scan delivers that put; once the consumer is made, and before the read
// begins, the admin deletes the key, and every delivery after the scan's end is held
// (kvwatchtest.WindowWatch), so only the read's own look at the bucket can bring the delete in.
// A read that took the delete marker as no record would complete holding the put its scan
// delivered, a row the bucket deleted. Every wait ends on its fact, bounded by the test binary's
// deadline alone.
func TestAWatcherThatMayNotWriteRemovesAKeyDeletedInItsWindow(t *testing.T) {
	const (
		deleted = "put-then-deleted-in-the-window"
		kept    = "kept-throughout"
	)
	seed, public := testnats.User(t)
	granted := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: natsgrant.KVRead(testBucketName)},
		Subscribe: testnats.GrantRules{Allow: []string{"_INBOX.>"}},
	}})
	admin := testnats.Connect(t, granted.AdminURL)
	t.Cleanup(admin.Close)
	js := jetStream(t, admin)
	writer, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: testBucketName, History: 2})
	if err != nil {
		t.Fatalf("create the bucket as its writer: %v", err)
	}
	put, err := writer.Put(deleted, []byte("1"))
	if err != nil {
		t.Fatalf("put %s as the bucket's writer: %v", deleted, err)
	}
	if _, err := writer.Put(kept, []byte("1")); err != nil {
		t.Fatalf("put %s as the bucket's writer: %v", kept, err)
	}

	reader, err := testnats.ConnectSeed(t, granted.URL(), seed)
	if err != nil {
		t.Fatalf("connect as the reader of the bucket: %v", err)
	}
	t.Cleanup(reader.Close)
	kv, err := bus.OpenKeyValue(testContext(t), reader, jetStream(t, reader), testBucketName)
	if err != nil {
		t.Fatalf("open the bucket as its reader: %v", err)
	}
	window := kvwatchtest.NewWindowWatch(kv.WatchHandle())
	into := newRecording()
	records := &logtest.Recorder{}
	w := kvwatch.New("test cache", bus.NewKeyValue(kv.Legacy(), window, kv.Streams()), into,
		kvwatch.WithoutWrites(), kvwatch.WithStreamProbeInterval(0), kvwatch.WithLogger(slog.New(records)))
	t.Cleanup(w.Stop)
	t.Cleanup(window.LetThrough)
	w.Start()

	wait(t, window.Made(), "the read's consumer to be made")
	if err := writer.Delete(deleted); err != nil {
		t.Fatalf("delete %s as the bucket's writer: %v", deleted, err)
	}
	marker, err := js.GetLastMsg("KV_"+testBucketName, "$KV."+testBucketName+"."+deleted)
	if err != nil {
		t.Fatalf("read %s's delete marker: %v", deleted, err)
	}
	if len(into.reads()) != 0 {
		t.Fatalf("the copy began a read (%d) before the read's consumer was released: the order this row forces did not hold", len(into.reads()))
	}
	window.Release()

	eventually(t, "the read to complete", func() bool {
		kvwatchtest.RequireNoSettleFailure(t, records, "the read")
		return len(into.completions()) == 1
	})
	if applied := into.appliedOf(deleted); len(applied) == 0 || applied[0].Op != kvwatch.OpPut || applied[0].Revision != put {
		t.Fatalf("the read handed the copy %+v of %s, want first the put at revision %d its scan delivered", applied, deleted, put)
	}
	if into.has(deleted) || into.fenceOf(w, deleted) != marker.Sequence {
		t.Fatalf("the copy holds %s (held %v) at revision %d once its read completed, want it out of the copy at the delete stored in the read's window at revision %d",
			deleted, into.has(deleted), into.fenceOf(w, deleted), marker.Sequence)
	}
	if !into.has(kept) {
		t.Fatalf("the copy holds %v once its read completed, want %s in it", into.keyList(), kept)
	}
}
