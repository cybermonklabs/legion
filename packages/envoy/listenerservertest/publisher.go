package listenerservertest

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func lastStored(t testing.TB, client *bus.Client, subject string) listenerwire.Envelope {
	t.Helper()
	stored, err := client.JS().GetLastMsg(bus.Stream, subject)
	if err != nil {
		t.Fatalf("read the copy stored on %s: %v", subject, err)
	}
	var item listenerwire.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil {
		t.Fatalf("decode the copy stored on %s, %s: %v", subject, stored.Data, err)
	}
	return item
}

// Publisher is Dispatch's bus client toward a stream: it publishes envelopes, as Dispatch does when
// it queues a message for a session no listener holds, and reads a direct Send's first handling,
// as Dispatch's accept route does.
type Publisher struct {
	client *bus.Client
}

// PublishSessionCopy publishes item on subject under the message id msgID and returns once the stream
// has acknowledged it, reporting whether the stream already held it.
func (p *Publisher) PublishSessionCopy(ctx context.Context, subject string, item listenerwire.Envelope, msgID string) (bool, error) {
	return p.client.PublishSessionCopy(ctx, subject, item, msgID)
}

// DirectSendReceivedAt is when session first handled attempt of the direct Send of message, as the
// listener recorded it under requestKey and token, and the id of the event it handled.
func (p *Publisher) DirectSendReceivedAt(ctx context.Context, session, message string, attempt int, requestKey, token string) (time.Time, string, error) {
	return p.client.DirectSendReceivedAt(ctx, session, message, attempt, requestKey, token)
}
