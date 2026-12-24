package bus

import (
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestZZProbeSubjectCapOnTheOutboxInbox(t *testing.T) {
	const outboxInbox = "_INBOX_envoy.dispatch.host-1.outbox"
	_, url := testnats.Start(t)
	client, err := ConnectOwningStream([]string{url}, WithInboxPrefix(outboxInbox))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	prefix := "notifications.dispatch.document.TT."
	for _, size := range []int{4008, 4009, 4015, 4026, 4027} {
		subject := prefix + strings.Repeat("s", size-len(prefix)-len(".artifact.version")) + ".artifact.version"
		item := contracts.Envelope{EventID: "e", Source: "dispatch", SourceEventID: "e", DedupeKey: subject[len(subject)-20:], Topic: subject, Payload: "{}"}
		windowErr := testwait.Receive(t, "the window's async publish", client.WindowUntil(nil).PublishAsync(item))
		future, err := client.JS().PublishMsgAsync(&nats.Msg{Subject: subject, Data: []byte("{}")})
		rawErr := err
		if err == nil {
			select {
			case <-future.Ok():
			case rawErr = <-future.Err():
			}
		}
		reply := ""
		t.Logf("OBSERVE size %d (len %d): window.PublishAsync=%v; raw js.PublishMsgAsync on the same connection=%v %s", size, len(subject), windowErr, rawErr, reply)
	}
}
