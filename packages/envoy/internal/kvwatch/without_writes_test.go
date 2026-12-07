package kvwatch_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// recording is a seen that also records every record the watcher hands it (Apply), in order, and
// each list of stored keys the watcher asks it about (Unmarked).
type recording struct {
	*seen
	mu      sync.Mutex
	applied []kvwatch.Entry
	asked   [][]string
}

func newRecording() *recording { return &recording{seen: newSeen()} }

func (c *recording) Apply(entry kvwatch.Entry, read kvwatch.Read) {
	c.mu.Lock()
	c.applied = append(c.applied, entry)
	c.mu.Unlock()
	c.seen.Apply(entry, read)
}

func (c *recording) Unmarked(stored []string) []string {
	c.mu.Lock()
	c.asked = append(c.asked, slices.Clone(stored))
	c.mu.Unlock()
	return c.seen.Unmarked(stored)
}

// appliedOf is every record of key the watcher handed the cache, in order.
func (c *recording) appliedOf(key string) []kvwatch.Entry {
	c.mu.Lock()
	defer c.mu.Unlock()
	var entries []kvwatch.Entry
	for _, entry := range c.applied {
		if entry.Key == key {
			entries = append(entries, entry)
		}
	}
	return entries
}

// askedLists is every list of stored keys the watcher asked the cache about, in order.
func (c *recording) askedLists() [][]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.asked)
}

// publishes is a bucket's jetstream context that records the subject of every message published
// through it: a read's barrier (bus.KeyValue.WriteBarrier) is the one publish a watcher makes.
type publishes struct {
	jetstream.JetStream
	mu       sync.Mutex
	subjects []string
}

func (p *publishes) PublishMsg(ctx context.Context, msg *natsgo.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	p.mu.Lock()
	p.subjects = append(p.subjects, msg.Subject)
	p.mu.Unlock()
	return p.JetStream.PublishMsg(ctx, msg, opts...)
}

// published is the subject of every message published through p, in order.
func (p *publishes) published() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.subjects)
}

// requireNoSettleFailure fails the test once records, the log of a watcher the test made, holds
// the WARN of a read that could not complete (settleFailed): that read removes nothing, completes
// nothing and is read again, so no wait for its completion ends on it.
func requireNoSettleFailure(t *testing.T, records *logtest.Recorder) {
	t.Helper()
	for _, record := range records.Records() {
		if record.Level != slog.LevelWarn || !strings.Contains(record.Message, "could not read its bucket past a barrier") {
			continue
		}
		var cause string
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Key == "error" {
				cause = attr.Value.String()
			}
			return true
		})
		t.Fatalf("the read did not complete: its watcher logged %q (%s), so it removes nothing and is read again", record.Message, cause)
	}
}

// A watcher whose holder writes no key of its bucket (kvwatch.WithoutWrites) completes its read
// with no barrier, on a server that grants its user the reads of the bucket alone
// (natsgrant.KVRead) and refuses it every write there, while the server's admin writes the bucket.
// Before the read one key is put and then deleted, so the read's consumer, made over that delete,
// scans it (the bucket keeps two records of a key, so the delete is still stored when the scan
// reaches it), and another key, which the copy holds from an earlier read, has its one record
// purged, so the bucket holds no message of it. Once the read's consumer is made, and before the
// read begins, the admin puts the first key again, and every delivery after the scan's end is held
// (kvwatchtest.WindowWatch), so only the read's own look at the bucket brings that put in. The read
// completes (a read that instead logs that it could not complete, as one whose barrier the grant
// refuses does, fails the row there, naming that line). The copy then holds the put, which the
// read applied after its scan had delivered the delete, and a key stored before throughout, and no
// longer holds the purged key; and the watcher's handle published nothing, so no barrier is stored
// in the bucket. Every wait ends on its fact, bounded by the test binary's deadline alone.
func TestAWatcherThatMayNotWriteSettlesWithNoBarrier(t *testing.T) {
	const (
		rewritten = "deleted-then-written-again"
		purged    = "purged-before-the-read"
		kept      = "kept-throughout"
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
	stream := "KV_" + testBucketName
	subject := func(key string) string { return "$KV." + testBucketName + "." + key }
	for _, key := range []string{rewritten, purged, kept} {
		if _, err := writer.Put(key, []byte("1")); err != nil {
			t.Fatalf("put %s as the bucket's writer: %v", key, err)
		}
	}
	if err := writer.Delete(rewritten); err != nil {
		t.Fatalf("delete %s as the bucket's writer: %v", rewritten, err)
	}
	marker, err := js.GetLastMsg(stream, subject(rewritten))
	if err != nil {
		t.Fatalf("read %s's delete marker: %v", rewritten, err)
	}
	if err := js.PurgeStream(stream, &natsgo.StreamPurgeRequest{Subject: subject(purged)}); err != nil {
		t.Fatalf("purge %s as the bucket's writer: %v", purged, err)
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
	streams := &publishes{JetStream: kv.Streams()}
	into := newRecording()
	into.hold(purged)
	records := &logtest.Recorder{}
	w := kvwatch.New("test cache", bus.NewKeyValue(kv.Legacy(), window, streams), into,
		kvwatch.WithoutWrites(), kvwatch.WithStreamProbeInterval(0), kvwatch.WithLogger(slog.New(records)))
	t.Cleanup(w.Stop)
	t.Cleanup(window.LetThrough)
	w.Start()

	wait(t, window.Made(), "the read's consumer to be made")
	again, err := writer.Put(rewritten, []byte("2"))
	if err != nil {
		t.Fatalf("put %s again as the bucket's writer: %v", rewritten, err)
	}
	if into.has(rewritten) || len(into.reads()) != 0 {
		t.Fatalf("the copy holds %s (%v) or began a read (%d) before the read began: the order this row forces did not hold",
			rewritten, into.has(rewritten), len(into.reads()))
	}
	window.Release()

	eventually(t, "the read to complete", func() bool {
		requireNoSettleFailure(t, records)
		return len(into.completions()) == 1
	})
	if applied := into.appliedOf(rewritten); len(applied) == 0 || applied[0].Op != kvwatch.OpDelete || applied[0].Revision != marker.Sequence {
		t.Fatalf("the read handed the copy %+v of %s, want first the delete at revision %d its scan delivered", applied, rewritten, marker.Sequence)
	}
	if !into.has(rewritten) || into.fenceOf(w, rewritten) != again {
		t.Fatalf("the copy holds %s at revision %d (held %v) once its read completed, want the put stored in the read's window at revision %d",
			rewritten, into.fenceOf(w, rewritten), into.has(rewritten), again)
	}
	if into.has(purged) || !into.has(kept) {
		t.Fatalf("the copy holds %v once its read completed, want %s, which the bucket holds no message of, out of it and %s in it",
			into.keyList(), purged, kept)
	}
	if published := streams.published(); len(published) != 0 {
		t.Fatalf("the watcher's handle published %v, want nothing: its holder writes no key of the bucket", published)
	}
	if _, err := js.GetLastMsg(stream, subject(bus.BarrierKey)); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("read the bucket's barrier key as its writer: %v, want %v: no barrier is stored", err, natsgo.ErrMsgNotFound)
	}
}
