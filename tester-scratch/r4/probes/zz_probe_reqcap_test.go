package bus

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A tester's probe: a window's Request on the outbox's prefix sends every subject up to the first
// one it refuses too large, the server takes each it sends, and a raw request of the window's own
// message at that first refused size is one the server closes the connection for, so the rule is the
// server's own line, neither longer (a closed connection) nor shorter.
func TestZZProbeARequestsCapIsTheServersLine(t *testing.T) {
	const outboxInbox = "_INBOX_envoy.dispatch.host-1.outbox"
	_, url := testnats.Start(t)
	client, err := ConnectOwningStream([]string{url}, WithInboxPrefix(outboxInbox))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	push := "notifications.github.acme.widgets.push.branch."
	envelope := func(size int) contracts.Envelope {
		id := fmt.Sprint("req-", size)
		return contracts.Envelope{EventID: id, Source: "dispatch", SourceEventID: id, DedupeKey: id,
			Topic: push + strings.Repeat("r", size-len(push)), Payload: "{}"}
	}
	msgID := func(size int) string { return fmt.Sprint("forward-", size) }
	w := client.WindowUntil(nil)
	firstRefused := 0
	for size := 4010; size <= 4033; size++ {
		item := envelope(size)
		err := testwait.Receive(t, "a window's request on a long subject", w.Request(item.Topic, item, RequestOptions{MsgID: msgID(size)}))
		switch {
		case errors.Is(err, ErrTooLarge):
			if firstRefused == 0 {
				firstRefused = size
			}
		case firstRefused != 0:
			t.Fatalf("a request of %d bytes = %v after %d was refused too large", size, err, firstRefused)
		case err != nil:
			t.Fatalf("a request of %d bytes = %v, want it answered", size, err)
		}
	}
	t.Logf("the window's request takes subjects up to %d bytes and refuses %d", firstRefused-1, firstRefused)
	if reconnects := client.Conn.Stats().Reconnects; !client.Conn.IsConnected() || reconnects != 0 {
		t.Fatalf("the window's connection is %v after %d reconnects", client.Conn.Status(), reconnects)
	}
	raw := func(size int) error {
		closed := make(chan error, 1)
		conn := testnats.Connect(t, url, nats.CustomInboxPrefix(outboxInbox), nats.NoReconnect(),
			nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
				select {
				case closed <- err:
				default:
				}
			}))
		item := envelope(size)
		data, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.PublishMsg(&nats.Msg{Subject: item.Topic, Reply: conn.NewInbox(), Data: data, Header: windowHeader(msgID(size))}); err != nil {
			return err
		}
		if err := conn.FlushTimeout(5 * time.Second); err != nil {
			return err
		}
		select {
		case err := <-closed:
			return err
		case <-time.After(500 * time.Millisecond):
		}
		if !conn.IsConnected() {
			return fmt.Errorf("closed: %v", conn.LastError())
		}
		return nil
	}
	if err := raw(firstRefused - 1); err != nil {
		t.Fatalf("a raw request of the window's message at %d bytes = %v, want the server to take it", firstRefused-1, err)
	}
	if err := raw(firstRefused); err == nil {
		t.Fatalf("a raw request of the window's message at %d bytes was taken: the window refuses a line the server takes", firstRefused)
	} else {
		t.Logf("a raw request at %d bytes: %v", firstRefused, err)
	}
}
