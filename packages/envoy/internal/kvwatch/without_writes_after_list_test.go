package kvwatch_test

import (
	"log/slog"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// afterList is a recording that runs write once its read has listed the bucket's keys and before
// the read has read any key from the stream's leader: at the first question about the keys the
// read has no evidence of (Unmarked), or else when the read hands it a second record of listed,
// a key its scan delivered, which is that key's read from the leader.
type afterList struct {
	*recording
	listed  string
	once    sync.Once
	write   func()
	mu      sync.Mutex
	applies int
}

func (c *afterList) Unmarked(stored []string) []string {
	c.once.Do(c.write)
	return c.recording.Unmarked(stored)
}

func (c *afterList) Apply(entry kvwatch.Entry, read kvwatch.Read) {
	if entry.Key == c.listed {
		c.mu.Lock()
		c.applies++
		second := c.applies == 2
		c.mu.Unlock()
		if second {
			c.once.Do(c.write)
		}
	}
	c.recording.Apply(entry, read)
}

// A watcher whose holder writes no key of its bucket (kvwatch.WithoutWrites) reads from the
// stream's leader every row its copy holds that the read has no evidence of, beside every key the
// stream lists, so a row the list does not name that is written again once the list was taken is
// kept when the read completes. The server grants the reader the reads of the bucket alone
// (natsgrant.KVRead) while its admin writes the bucket. The copy holds a key from an earlier read
// whose one record was purged, so the read's scan delivers nothing of it and its list does not
// name it; once the read has listed the keys (afterList), the admin puts the key again, and every
// delivery after the scan's end is held (kvwatchtest.WindowWatch), so only the read's own look at
// the bucket can bring that put in. A read that read the listed keys alone would complete without
// the key, a row the bucket holds. Every wait ends on its fact, bounded by the test binary's
// deadline alone.
func TestAWatcherThatMayNotWriteKeepsARowWrittenAgainAfterItsKeyList(t *testing.T) {
	const (
		again  = "purged-then-written-after-the-list"
		listed = "stored-throughout"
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
	for _, key := range []string{again, listed} {
		if _, err := writer.Put(key, []byte("1")); err != nil {
			t.Fatalf("put %s as the bucket's writer: %v", key, err)
		}
	}
	if err := js.PurgeStream("KV_"+testBucketName, &natsgo.StreamPurgeRequest{Subject: "$KV." + testBucketName + "." + again}); err != nil {
		t.Fatalf("purge %s as the bucket's writer: %v", again, err)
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
	var written uint64
	var writeErr error
	into := &afterList{recording: newRecording(), listed: listed, write: func() {
		written, writeErr = writer.Put(again, []byte("2"))
	}}
	into.hold(again)
	window := kvwatchtest.NewWindowWatch(kv.WatchHandle())
	records := &logtest.Recorder{}
	w := kvwatch.New("test cache", bus.NewKeyValue(kv.Legacy(), window, kv.Streams()), into,
		kvwatch.WithoutWrites(), kvwatch.WithStreamProbeInterval(0), kvwatch.WithLogger(slog.New(records)))
	t.Cleanup(w.Stop)
	t.Cleanup(window.LetThrough)
	w.Start()
	wait(t, window.Made(), "the read's consumer to be made")
	window.Release()

	eventually(t, "the read to complete", func() bool {
		kvwatchtest.RequireNoSettleFailure(t, records, "the read")
		return len(into.completions()) == 1
	})
	if writeErr != nil || written == 0 {
		t.Fatalf("put %s again once the read listed the bucket's keys = %d, %v: the order this row forces did not hold", again, written, writeErr)
	}
	if !into.has(again) || into.fenceOf(w, again) != written {
		t.Fatalf("the completed read left %s (held %v) at revision %d, want the put stored after its key list at revision %d: the copy holds %v",
			again, into.has(again), into.fenceOf(w, again), written, into.keyList())
	}
	if !into.has(listed) {
		t.Fatalf("the copy holds %v once its read completed, want %s in it", into.keyList(), listed)
	}
}
