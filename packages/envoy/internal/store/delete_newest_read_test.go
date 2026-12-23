package store

import (
	"bytes"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func consumersCreated(t *testing.T, conn *natsgo.Conn, stream string) (read func() int64) {
	t.Helper()
	var created atomic.Int64
	sub, err := conn.Subscribe("$JS.EVENT.ADVISORY.CONSUMER.CREATED."+stream+".>", func(*natsgo.Msg) { created.Add(1) })
	if err != nil {
		t.Fatalf("subscribe to %s's consumer-created advisories: %v", stream, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the advisory subscription: %v", err)
	}
	return func() int64 {
		t.Helper()
		if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatalf("flush before reading the advisories: %v", err)
		}
		return created.Load()
	}
}

func TestADeleteOfAnInterestRecordCreatesNoConsumer(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg := openRegistry(t, conn)
	const session, machine, topic = "ses_newest_read", "example-host", "notifications.newest"
	if _, err := reg.Upsert(Interest{SessionID: session, MachineID: machine}, []string{topic}); err != nil {
		t.Fatalf("store the record: %v", err)
	}
	created := consumersCreated(t, conn, "KV_"+bus.InterestBucket)
	if _, err := reg.Remove(testwait.Context(t), session, nil, RoleReleaseAuthority{Force: true}, nil); err != nil {
		t.Fatalf("remove the record: %v", err)
	}
	if got := created(); got != 0 {
		t.Errorf("the delete created %d consumers on the interest bucket's stream, want none", got)
	}
	if _, cached := reg.Cached(session); cached {
		t.Error("the cache still holds the row after its delete")
	}
	if got := reg.Match(machine, topic); len(got) != 0 {
		t.Errorf("the deleted row still matches its topic: %v", got)
	}

	kv, _ := reg.watcher.Handle()
	before := created()
	if _, err := kv.ReadHistory(testwait.Context(t), session); err != nil {
		t.Fatalf("control: read the key's history: %v", err)
	}
	if got := created() - before; got != 1 {
		t.Fatalf("control: a history read created %d consumers by this count, want 1; the count cannot tell a delete's consumer from none", got)
	}
}

func TestTheNewestEntryFromTheLeaderIsTheHistorysLastUnderConcurrentWrites(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	kv, err := bus.EnsureKeyValue(testwait.Context(t), conn, js, &natsgo.KeyValueConfig{
		Bucket: bus.InterestBucket, Replicas: 1, Storage: natsgo.MemoryStorage,
	})
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	const key = "ses_newest_concurrent"
	writer := kv.Legacy()
	if _, err := writer.Put(key, []byte(`{"session_id":"ses_newest_concurrent"}`)); err != nil {
		t.Fatalf("seed the key: %v", err)
	}
	ctx := testwait.Context(t)

	written := 0
	write := func() error {
		written++
		switch written % 5 {
		case 3:
			return writer.Delete(key)
		case 4:
			return writer.Purge(key)
		default:
			_, err := writer.Put(key, fmt.Appendf(nil, `{"session_id":%q,"n":%d}`, key, written))
			return err
		}
	}
	settled, markers, raced := 0, 0, 0
	for round := range 600 {
		burst := round % 4
		done := make(chan error, 1)
		go func() {
			for range burst {
				if err := write(); err != nil {
					done <- err
					return
				}
			}
			done <- nil
		}()
		first, firstErr := kv.ReadHistory(ctx, key)
		newest, newestErr := kv.NewestFromLeader(ctx, key)
		second, secondErr := kv.ReadHistory(ctx, key)
		if err := <-done; err != nil {
			t.Fatalf("round %d: the writer: %v", round, err)
		}
		if errors.Is(firstErr, natsgo.ErrKeyNotFound) || errors.Is(secondErr, natsgo.ErrKeyNotFound) {
			raced++
			continue
		}
		for _, err := range []error{firstErr, secondErr} {
			if err != nil {
				t.Fatalf("round %d: read the history: %v", round, err)
			}
		}
		if newestErr != nil && !errors.Is(newestErr, natsgo.ErrKeyNotFound) {
			t.Fatalf("round %d: read the newest entry: %v", round, newestErr)
		}
		last, again := kvwatch.JetStreamEntry(first[len(first)-1]), kvwatch.JetStreamEntry(second[len(second)-1])
		if last.Revision != again.Revision {
			raced++
			continue
		}
		settled++
		if newest == nil {
			t.Fatalf("round %d: the leader answers no entry for the key, the history's last is revision %d (op %d)", round, last.Revision, last.Op)
		}
		read := kvwatch.LegacyEntry(newest)
		if read.Revision != last.Revision || read.Op != last.Op || !bytes.Equal(read.Value, last.Value) {
			t.Fatalf("round %d: the leader's newest entry is revision %d op %d %q, the history's last is revision %d op %d %q",
				round, read.Revision, read.Op, read.Value, last.Revision, last.Op, last.Value)
		}
		if read.Op != kvwatch.OpPut {
			markers++
		}
	}
	t.Logf("%d of 600 rounds settled (%d over a marker), %d raced a write", settled, markers, raced)
	if settled < 200 || markers < 20 || raced < 20 {
		t.Fatalf("%d rounds settled (%d over a marker) and %d raced a write, want at least 200, 20 and 20", settled, markers, raced)
	}
}
