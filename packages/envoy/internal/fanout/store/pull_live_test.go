//go:build natslive

package store_test

import (
	"fmt"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// pulledBatch is how many messages each pull of TestAPullCarriesEveryMessageOfItsBatchAcrossTheImport
// asks for at once.
const pulledBatch = 4

// A pull of more than one message from each of fan-out's durables on ENVOY_NOTIFICATIONS, each
// partition's of the scan arm and the router's, and from each partition's reader durable of
// envoy_presence, made as fan-out's storage user across its account's import of the durable's
// next-message requests, arrives with every message of the batch and, on each, its stream sequence
// and its consumer sequence; of a durable on ENVOY_NOTIFICATIONS, the acknowledgement of the last
// crosses back and moves the durable's floor to it.
func TestAPullCarriesEveryMessageOfItsBatchAcrossTheImport(t *testing.T) {
	durables := []jetstream.ConsumerConfig{scan.ConsumerConfig(0), scan.ConsumerConfig(1), router.ConsumerConfig()}
	var names []string
	for _, durable := range durables {
		names = append(names, durable.Durable)
	}
	w := startWorld(t, names...)
	for _, durable := range durables {
		if _, err := w.ops.JetStream(bus.Stream).CreateConsumer(testnats.Context(t), bus.Stream, durable); err != nil {
			t.Fatalf("create the durable %s: %v", durable.Durable, err)
		}
	}
	var stored []uint64
	for range pulledBatch {
		stored = append(stored, w.source(t, 0))
	}
	_, js, _ := w.fanout(t, 1)
	requireWholeBatches(t, js, w.ops.JetStream(bus.Stream), bus.Stream, durables, stored)

	presence := "KV_" + native.PresenceBucket
	var readers []jetstream.ConsumerConfig
	for p := range uint32(readerPartitions) {
		readers = append(readers, scan.ReaderConsumerConfig(native.PresenceBucket, p))
	}
	var presences []uint64
	for i := range pulledBatch {
		presences = append(presences, w.putPresence(t, fmt.Sprintf("ses_batch_%d", i), "instance-a"))
	}
	requireWholeBatches(t, js, w.ops.JetStream(presence), presence, readers, presences)
}

// requireWholeBatches pulls len(stored) messages at once as js, a connection as fan-out's storage
// user, from each of durables on stream, which delivers them first, and fails the test unless each
// pull answers every one, the message at stored[i] with consumer sequence i+1, read from its
// acknowledgement subject; of a durable that takes acknowledgements, it then acknowledges the last
// and requires the floor ops reads to have moved to it.
func requireWholeBatches(t *testing.T, js, ops jetstream.JetStream, stream string, durables []jetstream.ConsumerConfig, stored []uint64) {
	t.Helper()
	for _, durable := range durables {
		c, err := js.Consumer(testnats.Context(t), stream, durable.Durable)
		if err != nil {
			t.Fatalf("open the durable %s as fan-out's storage user: %v", durable.Durable, err)
		}
		batch, err := c.Fetch(len(stored), jetstream.FetchContext(testnats.Context(t)))
		if err != nil {
			t.Fatalf("pull %d messages from %s: %v", len(stored), durable.Durable, err)
		}
		var got []string
		var last jetstream.Msg
		for msg := range batch.Messages() {
			meta, err := msg.Metadata()
			if err != nil {
				t.Fatalf("the metadata of a message %s delivered, on %q: %v", durable.Durable, msg.Reply(), err)
			}
			got = append(got, fmt.Sprintf("%d@%d", meta.Sequence.Stream, meta.Sequence.Consumer))
			last = msg
		}
		if err := batch.Error(); err != nil {
			t.Fatalf("the pull of %d messages from %s ended with %v after %v", len(stored), durable.Durable, err, got)
		}
		var want []string
		for i, seq := range stored {
			want = append(want, fmt.Sprintf("%d@%d", seq, i+1))
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("a pull of %d messages from %s answered %v (stream@consumer sequence), want %v", len(stored), durable.Durable, got, want)
		}
		if durable.AckPolicy == jetstream.AckNonePolicy {
			continue
		}
		if err := last.DoubleAck(testnats.Context(t)); err != nil {
			t.Fatalf("acknowledge the last message %s delivered: %v", durable.Durable, err)
		}
		operated, err := ops.Consumer(testnats.Context(t), stream, durable.Durable)
		if err != nil {
			t.Fatalf("read the durable %s: %v", durable.Durable, err)
		}
		info, err := operated.Info(testnats.Context(t))
		if err != nil {
			t.Fatalf("read the durable %s: %v", durable.Durable, err)
		}
		if info.AckFloor.Stream != stored[len(stored)-1] {
			t.Fatalf("the acknowledgement of %d through %s left its floor at %d", stored[len(stored)-1], durable.Durable, info.AckFloor.Stream)
		}
	}
}
