package store

import (
	"bytes"
	"errors"
	"fmt"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func consumersCreated(t *testing.T, conn *natsgo.Conn, stream string) (read func() int) {
	t.Helper()
	prefix := "$JS.EVENT.ADVISORY.CONSUMER.CREATED." + stream + "."
	sub, err := conn.SubscribeSync(prefix + ">")
	if err != nil {
		t.Fatalf("subscribe to %s's consumer-created advisories: %v", stream, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	created, fences := 0, 0
	return func() int {
		t.Helper()
		fences++
		fence := fmt.Sprintf("fence-%d", fences)
		if _, err := js.AddConsumer(stream, &natsgo.ConsumerConfig{Durable: fence, AckPolicy: natsgo.AckExplicitPolicy}); err != nil {
			t.Fatalf("create %s on %s: %v", fence, stream, err)
		}
		for {
			advisory, err := sub.NextMsgWithContext(testwait.Context(t))
			if err != nil {
				t.Fatalf("wait for %s's advisory: %v", fence, err)
			}
			if advisory.Subject == prefix+fence {
				return created
			}
			created++
		}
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
	read, revision, err := reg.readRow(testwait.Context(t), session, readBucket)
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	created := consumersCreated(t, conn, "KV_"+bus.InterestBucket)
	if deleted, err := reg.deleteInterestAt(testwait.Context(t), session, revision, read.layout, nil); err != nil || !deleted {
		t.Fatalf("delete the record at revision %d = %t, %v; want it deleted", revision, deleted, err)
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

// If this test fails because it is brittle, delete it.
func TestTheNewestEntryFromTheLeaderIsTheHistorysLastUnderConcurrentWrites(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg := openRegistry(t, conn)
	const key = "ses_newest_concurrent"
	kv, _ := reg.watcher.Handle()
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
	quietMarkers := 0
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
			if burst == 0 {
				t.Fatalf("round %d made no write, and a read of the history answered %v, %v", round, firstErr, secondErr)
			}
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
			if burst == 0 {
				t.Fatalf("round %d made no write, and its two reads of the history end at revisions %d and %d", round, last.Revision, again.Revision)
			}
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
			if burst == 0 {
				quietMarkers++
			}
		}
	}
	t.Logf("%d of 600 rounds settled (%d over a marker), %d raced a write", settled, markers, raced)
	if quietMarkers != 60 {
		t.Fatalf("%d of the 150 rounds that made no write read a delete or purge marker as the newest entry, want 60", quietMarkers)
	}
}
