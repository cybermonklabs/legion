package kvwatch_test

import (
	"context"
	"errors"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestAListedKeyTheLeaderCannotReadIsNoDeletedKey: a leader that cannot open the block of a message
// lists its key and finds no message there, the answer it also gives for a key that is gone.
func TestAListedKeyTheLeaderCannotReadIsNoDeletedKey(t *testing.T) {
	t.Parallel()
	const key = "asked"
	subject := testnats.KVSubject(testBucketName, key)
	kept := func(natsgo.KeyValue) error { return nil }
	deleted := func(kv natsgo.KeyValue) error { return kv.Delete(key) }
	purged := func(kv natsgo.KeyValue) error { return kv.Purge(key) }
	for _, row := range []struct {
		name   string
		then   func(natsgo.KeyValue) error
		missed int
		gone   int
		want   error
	}{
		{name: "a value", then: kept},
		{name: "a value read at the second try", then: kept, missed: 1},
		{name: "a value it cannot read", then: kept, missed: -1, want: bus.ErrUnreadableSubject},
		{name: "a deletion", then: deleted, want: natsgo.ErrKeyNotFound},
		{name: "a purge", then: purged, want: natsgo.ErrKeyNotFound},
		{name: "a deletion read at the second try", then: deleted, missed: 1, want: natsgo.ErrKeyNotFound},
		{name: "a deletion it cannot read", then: deleted, missed: -1, want: bus.ErrUnreadableSubject},
		{name: "a value gone before its first read", then: kept, gone: 1, want: natsgo.ErrKeyNotFound},
		{name: "a value gone before its second read", then: kept, missed: 1, gone: 2, want: natsgo.ErrKeyNotFound},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			direct, held := bucket(t, url)
			unread := kvwatchtest.StartUnreadKeys(t, url, testBucketName)
			relayed := testnats.Connect(t, unread.URL())
			t.Cleanup(relayed.Close)
			kv, err := bus.OpenKeyValue(testwait.Context(t), relayed, jetStream(t, relayed), testBucketName)
			if err != nil {
				t.Fatalf("open the bucket through the relay: %v", err)
			}
			if _, err := held.Put(key, []byte("written")); err != nil {
				t.Fatalf("put %s: %v", key, err)
			}
			if err := row.then(held.Legacy()); err != nil {
				t.Fatalf("remove %s: %v", key, err)
			}
			js := jetStream(t, direct)
			unread.Before(func(read string, before int) {
				if read == key && before+1 == row.gone {
					if err := js.PurgeStream("KV_"+testBucketName, &natsgo.StreamPurgeRequest{Subject: subject}); err != nil {
						t.Errorf("remove every message on %s: %v", subject, err)
					}
				}
			})
			unread.Miss(key, row.missed)
			entry, err := kvwatch.ReadListed(testwait.Context(t), kv, key)
			if row.want == nil {
				if err != nil || entry.Key() != key || string(entry.Value()) != "written" {
					t.Fatalf("ReadListed = %v (%v), want the value of %s", entry, err, key)
				}
				return
			}
			if !errors.Is(err, row.want) || entry != nil {
				t.Fatalf("ReadListed = %v (%v), want no entry and %v", entry, err, row.want)
			}
			var named *bus.UnreadableSubjectError
			if errors.As(err, &named) && (named.Stream != "KV_"+testBucketName || named.Subject != subject || errors.Is(err, natsgo.ErrKeyNotFound)) {
				t.Fatalf("the key the leader does not read is %+v (%v), want %s on KV_%s, and no key not found", named, err, subject, testBucketName)
			}
		})
	}
}

type missingLeaderReads struct{ natsgo.KeyValue }

func (missingLeaderReads) NewestFromLeader(context.Context, string) (natsgo.KeyValueEntry, error) {
	return nil, natsgo.ErrKeyNotFound
}

func TestAMissedKeyWhoseListingFailsIsAnError(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	_, held := bucket(t, url)
	closed := testnats.Connect(t, url)
	streams, err := jetstream.New(closed)
	if err != nil {
		t.Fatalf("open the streams of a connection: %v", err)
	}
	closed.Close()
	kv := bus.NewKeyValue(missingLeaderReads{held.Legacy()}, held.WatchHandle(), streams)
	if entry, err := kvwatch.ReadListed(testwait.Context(t), kv, "asked"); !errors.Is(err, bus.ErrRequestLostWithConnection) || errors.Is(err, natsgo.ErrKeyNotFound) || entry != nil {
		t.Fatalf("ReadListed = %v (%v), want no entry and the listing's bus.ErrRequestLostWithConnection", entry, err)
	}
}
