package logread

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

type delivery struct {
	meta   jetstream.MsgMetadata
	header nats.Header
	data   []byte
	err    error
}

func (m *delivery) Metadata() (*jetstream.MsgMetadata, error) { return &m.meta, m.err }
func (m *delivery) Headers() nats.Header                      { return m.header }
func (m *delivery) Data() []byte                              { return m.data }
func (m *delivery) Subject() string                           { return "notifications.test" }

func ownDelivery(seq, consumerSeq uint64) *delivery {
	return &delivery{
		meta: jetstream.MsgMetadata{
			Stream: "LOG", Consumer: "reader", NumDelivered: 1,
			Sequence:  jetstream.SequencePair{Stream: seq, Consumer: consumerSeq},
			Timestamp: time.Unix(1_800_000_000, 123),
		},
		header: nats.Header{"Envoy-Log-Time": {"1"}, "Nats-Time-Stamp": {"2"}},
		data:   []byte("body"),
	}
}

func TestReaderDropsForeignRedeliveredAndUnorderedMessages(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*delivery)
	}{
		{"other_consumer", func(m *delivery) { m.meta.Consumer = "another" }},
		{"other_stream", func(m *delivery) { m.meta.Stream = "OTHER" }},
		{"redelivery", func(m *delivery) { m.meta.NumDelivered = 2 }},
		{"duplicate", func(m *delivery) { m.meta.Sequence.Stream = 6 }},
		{"old_delivery", func(m *delivery) { m.meta.Sequence.Consumer = 0 }},
		{"out_of_order", func(m *delivery) { m.meta.Sequence.Consumer = 2 }},
		{"malformed_metadata", func(m *delivery) { m.err = errors.New("invalid metadata") }},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := &Reader{stream: "LOG", consumer: "reader", logID: "log-id", next: 7}
			bad := ownDelivery(7, 1)
			test.change(bad)
			got, accepted, _ := r.accept(bad)
			if accepted || got.Seq != 0 || r.Dropped() != 1 || r.next != 7 {
				t.Fatalf("bad delivery: message=%+v accepted=%v dropped=%d next=%d", got, accepted, r.Dropped(), r.next)
			}
			good := ownDelivery(7, 1)
			got, accepted, err := r.accept(good)
			if err != nil || !accepted || got.Seq != 7 || r.next != 7 {
				t.Fatalf("own delivery after the drop: message=%+v accepted=%v err=%v next=%d", got, accepted, err, r.next)
			}
		})
	}
}

func TestReaderPreservesStoredTimeAndDeliveredBuffers(t *testing.T) {
	r := &Reader{stream: "LOG", consumer: "reader", logID: "log-id", next: 7}
	m := ownDelivery(7, 1)
	got, accepted, err := r.accept(m)
	if err != nil || !accepted || got.LogID != "log-id" || got.Subject != "notifications.test" || got.StoredAt != 1_800_000_000_000_000_123 {
		t.Fatalf("delivered message: %+v, accepted=%v err=%v", got, accepted, err)
	}
	got.Header["kept"] = []string{"as delivered"}
	got.Data[0] = 'B'
	if m.header.Get("kept") != "as delivered" || string(m.data) != "Body" {
		t.Fatal("the reader copied a delivered header or body")
	}
}

func TestReaderKeepsOwnSkipForLeaderCheck(t *testing.T) {
	r := &Reader{stream: "LOG", consumer: "reader", logID: "log-id", next: 7}
	got, accepted, err := r.accept(ownDelivery(11, 1))
	if err != nil || !accepted || got.Seq != 11 || r.next != 7 || r.deliverySeq != 1 || r.Dropped() != 0 {
		t.Fatalf("own skip: message=%+v accepted=%v err=%v next=%d delivery=%d dropped=%d", got, accepted, err, r.next, r.deliverySeq, r.Dropped())
	}
}

// TestOpenRefusesAStreamNameThatTheJetStreamClientRefuses opens readers of names that the JetStream
// client refuses, with no JetStream to send on. Open fails with the client's error for each. It catches
// an Open that puts such a name in the subject of a request, where a dot makes more tokens than the
// server's handler takes, and so sends it and fails with a missing answer.
func TestOpenRefusesAStreamNameThatTheJetStreamClientRefuses(t *testing.T) {
	for _, c := range []struct {
		stream string
		want   error
	}{
		{"", jetstream.ErrStreamNameRequired},
		{"LOG.OTHER", jetstream.ErrInvalidStreamName},
		{"LOG*", jetstream.ErrInvalidStreamName},
		{"LOG>", jetstream.ErrInvalidStreamName},
		{"LOG OTHER", jetstream.ErrInvalidStreamName},
		{"LOG/OTHER", jetstream.ErrInvalidStreamName},
		{`LOG\OTHER`, jetstream.ErrInvalidStreamName},
		{"LOG\tOTHER", jetstream.ErrInvalidStreamName},
		{"LOG\nOTHER", jetstream.ErrInvalidStreamName},
	} {
		if _, err := Open(context.Background(), nil, c.stream, 1); !errors.Is(err, c.want) {
			t.Errorf("Open of stream %q: %v, want %v", c.stream, err, c.want)
		}
	}
}
