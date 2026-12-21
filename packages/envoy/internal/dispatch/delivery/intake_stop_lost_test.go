package delivery

import (
	"fmt"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// A stop whose drain of the intake's subscription meets the close of its running client's
// connection logs that close at INFO, and writes no ERROR line for the drain. The bus answers a
// drain nats.go refuses for the close of a running client's connection as that connection's loss
// (bus.ErrRequestLostWithConnection), where a stopped client keeps nats.ErrConnectionClosed, and
// callNATS logs either at INFO. The row lands the close once DrainSubscription has read the handle
// valid, right before it drains it (bus.WithBeforeSubscriptionEnd), with the hold cut, so the
// client stays on the closed connection.
//
// The controls: DrainSubscription answering nats.go's error as it is, where the drain's line names
// no loss; and callNATS without its INFO case for bus.ErrRequestLostWithConnection, where the
// drain's line is at ERROR.
func TestAStopWhoseDrainTheConnectionsCloseCutOffLogsAtInfo(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	_, uri := testnats.Start(t)
	bustest.ProvisionStream(t, []string{uri}, testnatsstream.Settings{})
	hold := testnats.StartReplyHold(t, uri)
	var end func()
	client := reconnectTestClient(t, hold.URL(), bus.WithBeforeSubscriptionEnd(func() { end() }))
	t.Cleanup(hold.Restore)
	wanted := deliveryConsumerConfig(tuningFor(t))
	if _, err := client.JS().AddConsumer(bus.Stream, &wanted); err != nil {
		t.Fatalf("create the delivery durable: %v", err)
	}
	durable := newHeldDurable(tuningFor(t), client, nil, func(*intakeTuning) natsgo.ConsumerConfig { return wanted }, intakeKeyWithoutWindow, func(*intakeDelivery, intakeMessage) {})
	durable.clock = fakeIntakeClock()
	if _, err := durable.subscribeAdopted(wanted.DeliverSubject); err != nil {
		t.Fatalf("subscribe at %s: %v", wanted.DeliverSubject, err)
	}
	conn := client.Connection()
	end = func() {
		hold.Cut()
		conn.Close()
	}
	ctx := testwait.Context(t)
	testwait.Returns(t, "the intake's stop to return", func() { durable.StopDelivering(ctx) })
	const drain = "dispatch delivery: drain the intake's subscription"
	var line map[string]any
	waitFor(t, func() bool {
		for _, record := range logs() {
			if msg, _ := record["msg"].(string); strings.HasPrefix(msg, drain) {
				line = record
				return true
			}
		}
		return false
	}, func() string {
		return fmt.Sprintf("no line for the stop's drain; logged: %v", loggedMessages(logs()))
	})
	if level, _ := line["level"].(string); level != "INFO" {
		t.Fatalf("the stop's drain that the connection's close cut off logged at %s: %v; want INFO", level, line)
	}
	if text, _ := line["error"].(string); !strings.Contains(text, bus.ErrRequestLostWithConnection.Error()) || !strings.Contains(text, natsgo.ErrConnectionClosed.Error()) {
		t.Fatalf("the stop's drain that the connection's close cut off logged the error %q; want the connection's loss (%v) naming nats.go's %v", text, bus.ErrRequestLostWithConnection, natsgo.ErrConnectionClosed)
	}
	for _, record := range logs() {
		if msg, _ := record["msg"].(string); strings.HasPrefix(msg, drain) && record["level"] == "ERROR" {
			t.Fatalf("the stop's drain also logged at ERROR: %v", record)
		}
	}
}
