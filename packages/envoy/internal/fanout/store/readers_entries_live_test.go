//go:build natslive

package store_test

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The presence reader hands the core every entry of envoy_presence of its partition's sessions: a
// put, a delete marker, a purge marker and a subject-delete marker, each with its key and stream
// sequence, the markers removing their keys and never becoming the session's newest put; an entry
// of another partition's session reaches nothing. The reader answers envoy_presence's max age as its
// activation's read at the leader gave it, also where the position it was given is held, so the
// reader skips no start.
func TestThePresenceReaderPassesEveryEntry(t *testing.T) {
	w := startWorldOf(t, fanouttest.Options{PresenceAge: time.Hour})
	const partitions = 2
	ctx := testnats.Context(t)
	sid := sessionOf(t, "ses_entries", 0, partitions)
	other := sessionOf(t, "ses_other", 1, partitions)
	durable := scan.ReaderDurable(native.PresenceBucket, 0)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	reader, err := owner.ReadPresence(ctx, partitions, durable, store.ReaderPosition{})
	if err != nil {
		t.Fatalf("the owner's presence reader: %v", err)
	}
	t.Cleanup(reader.Stop)
	if got := reader.MaxAge(); got != time.Hour {
		t.Errorf("the reader's max age is %v, want the hour envoy_presence keeps a write", got)
	}
	core, err := protocol.New(protocol.Config{Partition: 0, Partitions: partitions, ScopePermits: native.ScopePermits, Visibility: privateProjects{}}, protocol.State{})
	if err != nil {
		t.Fatalf("protocol.New: %v", err)
	}
	kv := w.bucket(t, native.PresenceBucket)
	stream := "KV_" + native.PresenceBucket
	last := func() uint64 {
		t.Helper()
		s, err := w.ops.JetStream(stream).Stream(ctx, stream)
		if err != nil {
			t.Fatalf("read %s: %v", stream, err)
		}
		return s.CachedInfo().State.LastSeq
	}
	reached := func(what, key string, rev uint64, removed bool) {
		t.Helper()
		if _, err := reader.CheckAbsence(ctx, core, time.Now()); err != nil {
			t.Fatalf("the check after %s: %v", what, err)
		}
		got, ok := core.PresenceKey(key)
		if !ok || got.Key != key || got.Rev != rev || got.Removed != removed || got.At.IsZero() {
			t.Errorf("after %s the core holds %+v (%t) for %s, want revision %d, removed %t, with its stored time", what, got, ok, key, rev, removed)
		}
	}

	keyA, _ := presenceRecord(t, sid, "instance-a")
	putA := w.putPresence(t, sid, "instance-a")
	reached("a put", keyA, putA, false)
	if err := kv.Delete(ctx, keyA); err != nil {
		t.Fatalf("delete %s: %v", keyA, err)
	}
	reached("a delete marker", keyA, last(), true)

	keyB, _ := presenceRecord(t, sid, "instance-b")
	putB := w.putPresence(t, sid, "instance-b")
	reached("a second put", keyB, putB, false)
	if err := kv.Purge(ctx, keyB); err != nil {
		t.Fatalf("purge %s: %v", keyB, err)
	}
	reached("a purge marker", keyB, last(), true)

	keyC, _ := presenceRecord(t, sid, "instance-c")
	marker := natsgo.NewMsg("$KV." + native.PresenceBucket + "." + keyC)
	marker.Header.Set("Nats-Marker-Reason", "MaxAge")
	ack, err := w.ops.JetStream(stream).PublishMsg(ctx, marker)
	if err != nil {
		t.Fatalf("store a subject-delete marker of %s: %v", keyC, err)
	}
	reached("a subject-delete marker", keyC, ack.Sequence, true)
	if got := core.PresenceRev(sid); got != putB {
		t.Errorf("the core's newest put revision of %s is %d, want %d, the last put: a marker is never a put", sid, got, putB)
	}

	keyO, _ := presenceRecord(t, other, "instance-o")
	w.putPresence(t, other, "instance-o")
	if _, err := reader.CheckAbsence(ctx, core, time.Now()); err != nil {
		t.Fatalf("the check after another partition's put: %v", err)
	}
	if got, ok := core.PresenceKey(keyO); ok {
		t.Errorf("another partition's key reached the core: %+v", got)
	}

	reader.Stop()
	held := store.ReaderPosition{StreamID: w.streamID(t, stream), Seq: putA}
	again, err := owner.ReadPresence(ctx, partitions, durable, held)
	if err != nil {
		t.Fatalf("the owner's presence reader from a held position: %v", err)
	}
	t.Cleanup(again.Stop)
	if got := again.MaxAge(); got != time.Hour {
		t.Errorf("the reader opened at the held position %+v has the max age %v, want an hour", held, got)
	}
}
