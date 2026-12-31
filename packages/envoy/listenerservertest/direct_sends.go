package listenerservertest

import (
	"bytes"
	"context"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

// DirectSends is the store a listener's send route enrolls a direct Send in, on a stream of the
// NATS server of the test that started it, for a test whose own handler stands in for that route.
type DirectSends struct {
	url      string
	client   *bus.Client
	streamID string
}

// DirectSend is one direct Send the store enrolled: the attempt it carries and where the stream
// stored it.
type DirectSend struct {
	Session   string
	MessageID string
	Attempt   int
	StreamID  string
	Sequence  uint64
	EventID   string
	Epoch     string
}

// StartDirectSends provisions a stream on t's own NATS server (testnats.URL) and reads its id. The
// server stops when t ends, so a subtest that starts a store shares none with its parent. Its
// client's bounds end at the test's give-up, so a slow machine cuts no record short.
func StartDirectSends(t *testing.T) *DirectSends {
	t.Helper()
	url := testnats.URL(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client := bustest.Client(t, url,
		bus.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())),
		bus.WithPublishAcknowledgementClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())),
	)
	streamID, err := client.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the stream's id: %v", err)
	}
	return &DirectSends{url: url, client: client, streamID: streamID}
}

// StreamID is the id of the store's stream.
func (d *DirectSends) StreamID() string { return d.streamID }

// Publisher publishes to the store's stream as Dispatch's bus client does.
func (d *DirectSends) Publisher() *Publisher { return &Publisher{client: d.client} }

// Publish stores item on its own topic, as the listener stores the direct Send send under epoch where
// the send names no project, and answers its sequence and whether the stream already held it.
func (d *DirectSends) Publish(ctx context.Context, item listenerwire.Envelope, send listenerwire.DirectSend, epoch string) (sequence uint64, duplicate bool, err error) {
	ack, err := d.client.PublishEnrolledDirectSend(ctx, item.Topic, item, bus.KeyedMsgID(item, item.Topic), send, epoch)
	return ack.Sequence, ack.Duplicate, err
}

// RecordOrigin records where the stream stored sent, as the listener records a direct Send's
// origin once it is stored.
func (d *DirectSends) RecordOrigin(ctx context.Context, sent DirectSend) error {
	attempt, publication := sent.records()
	return d.client.RecordDirectSendOrigin(ctx, attempt, publication)
}

// RecordHandling records the session's first handling of sent at at, under the request key and
// the handling token the session's accept names.
func (d *DirectSends) RecordHandling(ctx context.Context, sent DirectSend, requestKey, token string, at time.Time) error {
	attempt, publication := sent.records()
	return d.client.RecordDirectSendHandling(ctx, attempt, publication, requestKey, token, at)
}

// HandlingReads counts the reads of a direct Send's first handling that the store's stream is asked
// for from now on, so a test can see a reader look again for a record that is not there.
func (d *DirectSends) HandlingReads(t *testing.T) *atomic.Int32 {
	t.Helper()
	watching := testnats.Connect(t, d.url)
	t.Cleanup(watching.Close)
	reads := &atomic.Int32{}
	if _, err := watching.Subscribe("$JS.API.STREAM.MSG.GET."+bus.Stream, func(msg *natsgo.Msg) {
		if bytes.Contains(msg.Data, []byte(bus.DirectSendReceiptPrefix+"handled.")) {
			reads.Add(1)
		}
	}); err != nil {
		t.Fatalf("watch the reads of the stream: %v", err)
	}
	if err := watching.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the watch of the reads: %v", err)
	}
	return reads
}

func (sent DirectSend) records() (bus.DirectSendAttempt, bus.DirectSendPublication) {
	return bus.DirectSendAttempt{Session: sent.Session, Message: sent.MessageID, Attempt: sent.Attempt},
		bus.DirectSendPublication{StreamID: sent.StreamID, Sequence: sent.Sequence, EventID: sent.EventID, Epoch: sent.Epoch}
}
