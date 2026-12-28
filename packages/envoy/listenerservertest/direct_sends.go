package listenerservertest

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/testnatsstream"
)

// DirectSends is the store a listener's send route enrolls a direct Send in, on a stream of the
// test's shared NATS server, for a test whose own handler stands in for that route.
type DirectSends struct {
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

// StartDirectSends provisions a stream on the test's shared NATS server (testnats.URL) and reads
// its id.
func StartDirectSends(t *testing.T) *DirectSends {
	t.Helper()
	url := testnats.URL(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client := bustest.Client(t, url)
	streamID, err := client.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the stream's id: %v", err)
	}
	return &DirectSends{client: client, streamID: streamID}
}

// StreamID is the id of the store's stream.
func (d *DirectSends) StreamID() string { return d.streamID }

// Publisher publishes to the store's stream as Dispatch's bus client does.
func (d *DirectSends) Publisher() *Publisher { return &Publisher{client: d.client} }

// Publish stores item as the listener stores the direct Send send under epoch, and answers its
// sequence and whether the stream already held it.
func (d *DirectSends) Publish(ctx context.Context, item listenerwire.Envelope, send listenerwire.DirectSend, epoch string) (sequence uint64, duplicate bool, err error) {
	ack, err := d.client.PublishEnrolledDirectSend(ctx, item, send, epoch)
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

func (sent DirectSend) records() (bus.DirectSendAttempt, bus.DirectSendPublication) {
	return bus.DirectSendAttempt{Session: sent.Session, Message: sent.MessageID, Attempt: sent.Attempt},
		bus.DirectSendPublication{StreamID: sent.StreamID, Sequence: sent.Sequence, EventID: sent.EventID, Epoch: sent.Epoch}
}
