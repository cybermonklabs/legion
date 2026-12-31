package testnats

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

// JetStreamRequest records a publish to a JetStream API or acknowledgement subject.
type JetStreamRequest struct {
	Subject string
	Reply   string
	Data    string
}

// WatchJetStreamRequests records JetStream requests in the server account. Drain it after
// the operation finishes and its sending connection has flushed asynchronous publishes.
func WatchJetStreamRequests(t testing.TB, url string) func() []JetStreamRequest {
	t.Helper()
	conn, err := nats.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	messages := make(chan *nats.Msg, 256)
	for _, subject := range []string{"$JS.API.>", "$JS.ACK.>"} {
		if _, err := conn.ChanSubscribe(subject, messages); err != nil {
			t.Fatalf("watch %s: %v", subject, err)
		}
	}
	ready, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := conn.FlushWithContext(ready); err != nil {
		t.Fatalf("register the JetStream request observer: %v", err)
	}
	return func() []JetStreamRequest {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := conn.FlushWithContext(ctx); err != nil {
			t.Fatalf("flush the JetStream request observer: %v", err)
		}
		var requests []JetStreamRequest
		for {
			select {
			case msg := <-messages:
				requests = append(requests, JetStreamRequest{Subject: msg.Subject, Reply: msg.Reply, Data: string(msg.Data)})
			default:
				return requests
			}
		}
	}
}
