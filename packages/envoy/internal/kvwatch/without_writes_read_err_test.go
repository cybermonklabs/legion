package kvwatch_test

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
)

// leaderReadsOn is a bucket's jetstream context whose connection, the one the key list
// (bus.KeyValue.StoredKeys) and the leader's reads (bus.KeyValue.NewestHeldFromLeader) send on, is
// conn, while its stream reads and watches go through the connection of the context it embeds.
type leaderReadsOn struct {
	jetstream.JetStream
	conn *natsgo.Conn
}

func (s leaderReadsOn) Conn() *natsgo.Conn { return s.conn }

// A watcher whose holder writes no key of its bucket (kvwatch.WithoutWrites) writes no barrier,
// and the reads from the stream's leader its read makes once its scan has ended count toward
// ReadErr as a wait past a barrier does: a read whose key list does not answer for longer than
// the stale bound is reported as still waiting, with no failed read counted. The key list, a
// STREAM.INFO of the bucket's stream, goes out on a connection of its own (leaderReadsOn) through
// a relay that holds it (testnats.UnansweredRelay.HoldNext), while the watch and the stream reads
// go through the bucket's own connection. The client of that connection bounds the list by what
// is left until the test's waits give up (bus.WithBucketReadTimeout, untilGiveUp), so the list
// fails nothing while the relay holds it and the test moves the watcher's clock past the bound.
// Once the relay lets the list through, the read completes and ReadErr reports nothing. Every wait
// ends on its fact, bounded by the test binary's deadline alone.
func TestAWatcherThatMayNotWriteReportsReadsThatDoNotAnswerPastTheStaleBound(t *testing.T) {
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	relay := testnats.StartUnansweredRelayOn(t, uri, "$JS.API.STREAM.INFO.KV_"+testBucketName)
	client, err := bus.Connect([]string{relay.URL()}, bus.WithBucketReadTimeout(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	release := make(chan struct{})
	var once sync.Once
	let := func() { once.Do(func() { close(release) }) }
	t.Cleanup(let)
	relay.HoldNext(release)

	clock := newClock()
	into := newSeen()
	timers := &pending{}
	w := kvwatch.New("test cache", bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), leaderReadsOn{JetStream: kv.Streams(), conn: client.Connection()}), into,
		kvwatch.WithoutWrites(), kvwatch.WithNow(clock.Now), kvwatch.WithAfterFunc(timers.afterFunc()),
		kvwatch.WithStreamProbeInterval(0), kvwatch.WithScanIdleTimeout(7*time.Hour))
	t.Cleanup(w.Stop)
	w.Start()
	eventually(t, "the read's key list to reach the relay, which holds it", func() bool { return relay.Sent() > 0 })

	clock.advance(pastTheBound)
	if err := w.ReadErr(); !errors.Is(err, kvwatch.ErrUnverified) || !strings.Contains(err.Error(), "the read is still waiting") {
		t.Fatalf("ReadErr while the read's key list is held past the stale bound = %v, want %v saying the read is still waiting", err, kvwatch.ErrUnverified)
	}

	let()
	eventually(t, "the read to complete once its key list is answered", func() bool { return len(into.completions()) == 1 })
	if err := w.ReadErr(); err != nil {
		t.Fatalf("ReadErr once the read completed = %v, want nil", err)
	}
}
