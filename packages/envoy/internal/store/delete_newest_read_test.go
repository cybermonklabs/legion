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
	"github.com/sjawhar/envoy/internal/testwait"
)

// consumersCreated counts the consumers JetStream reports created on stream, from the moment it
// returns: it subscribes to the server's consumer-created advisories for that stream on conn's
// account and flushes, so a consumer created after the call is counted. read answers the count
// after a flush, so every advisory sent before it has arrived.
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

// A fenced delete of a session's interest record (deleteInterestAt, the reaper's) reads the key's
// newest entry back with one stream message get from the stream's leader (reconcileDeleted,
// bus.KeyValue.NewestFromLeader): it creates no consumer on the interest bucket's stream, where a
// read of the key's whole history through a watch creates and deletes one for every delete. The
// cache ends without the row. Control: the same count sees the one consumer a history read creates,
// read in the same way right after, so a count of none is not an instrument that sees nothing.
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

// The key's newest entry read from the leader (bus.KeyValue.NewestFromLeader, which
// reconcileDeleted applies) is the history's last entry (bus.KeyValue.ReadHistory, which it
// applied before), while another writer puts, deletes and purges the key. Each of 600 rounds hands
// the writer a burst of zero to three writes, which it makes while the round reads the history,
// then the newest entry, then the history again; the round holds the newest entry to the
// history's last whenever the two history reads agree, so no write landed between them, and waits
// for the burst to end before the next round. A round whose two history reads disagree, or whose
// history read answers the key not found (it raced a purge: the watch began before the purge's
// rollup removed what it would have delivered), settles nothing; the newest entry, one stream
// message get, cannot meet that not-found. The test fails unless 200 rounds settled, at least 20
// of them over a marker, and unless 20 rounds raced a write, which is where the writer's bursts
// overlapped the reads: a run whose writer always finished before a round's first read proves
// nothing about a concurrent write, and fails here rather than passing on none.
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

	// write is one of the writer's writes: a put three times in five, else a delete or a purge.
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
