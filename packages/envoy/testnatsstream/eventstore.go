package testnatsstream

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/topology"
)

// The streams and durables Legion's event store in ClickHouse reads (Dispatch's
// internal/dispatch/telemetry): the notification stream through NotificationsDurable, and the CI
// stream, the topology table's CI lane row, through CIDurable.
const (
	NotificationsStream  = bus.Stream
	CIStream             = topology.CIEventsStream
	NotificationsDurable = bus.ClickHouseDurable
	CIDurable            = topology.ClickHouseCIDurable
	CIFilter             = topology.CIEventsSubjects
)

// NotificationsFilters are the subjects NotificationsDurable is declared with, which the event
// store's reader reads through it: the listener's declaration (bus.ClickHouseFilters), which the
// listener's start makes the durable from (bus.EnsureClickHouseDurable).
var NotificationsFilters = bus.ClickHouseFilters()

// EventStore is what ProvisionNotifications made: the notification stream's configuration, as the
// listener's owning connect makes it (Provision), and Carried, the NotificationsFilters that
// stream captures, so a publish on them is stored.
type EventStore struct {
	Notifications natsgo.StreamConfig
	Carried       []string
}

// DurableOf is the stream and the ClickHouse durable that read subject, where a filter of carried
// (EventStore.Carried, the notification lanes the stream captures) or CIFilter holds it; ok is
// false for a subject no durable reads, such as a recipient's copy on notifications.agent.>, or a
// lane the stream does not capture yet.
func DurableOf(carried []string, subject string) (stream, durable string, ok bool) {
	if bus.SubjectContains(CIFilter, subject) {
		return CIStream, CIDurable, true
	}
	for _, filter := range carried {
		if slices.Contains(NotificationsFilters, filter) && bus.SubjectContains(filter, subject) {
			return NotificationsStream, NotificationsDurable, true
		}
	}
	return "", "", false
}

// ProducerMsgID is the Nats-Msg-Id the producer of a message with data on subject sends, which the
// event store's reader requires (internal/dispatch/telemetry/reader/redpanda-connect.yaml): on the
// CI lane, the envelope's source event id (bus.Client.PublishCI); on the notification stream,
// envelopeMsgID's key, the dedupe key where it names its event
// (contracts.DedupeKeyNamesTheUpstreamEvent) and else the event id, with the subject
// (bus.ForwardMsgID). That is envelopeMsgID itself for an envelope on its own topic, and Dispatch's
// outbox's id for its copy on the project's form of an issue's subject (outbox.OwnerSubjects). A
// delivery exception, an envelope with neither key and a body that is no envelope have none. The
// routes' own tests (cmd/listener's TestOneRecordThroughTheListener, cmd/dispatch's
// TestDispatchAppliesTheEventStoreAtBoot) hold the producers to the same ids through the reader.
func ProducerMsgID(subject string, data []byte) string {
	var item contracts.Envelope
	if json.Unmarshal(data, &item) != nil {
		return ""
	}
	if strings.HasPrefix(subject, contracts.CITopicPrefix) {
		return item.SourceEventID
	}
	if strings.HasPrefix(item.Topic, bus.ExceptionTopicPrefix) {
		return ""
	}
	if contracts.DedupeKeyNamesTheUpstreamEvent(item) {
		return bus.ForwardMsgID(item.DedupeKey, subject)
	}
	if strings.TrimSpace(item.EventID) == "" {
		return ""
	}
	return bus.ForwardMsgID(item.EventID, subject)
}

// ProvisionNotifications removes both streams the event store reads, so a test that runs on
// servers an earlier test used starts from no message and with no CI stream, then makes the
// notification stream as the listener makes it (Provision, with s) and NotificationsDurable on it
// as the listener's start declares it (bus.ClickHouseDurableConfig). The webhook listener with
// ENVOY_CI_LANE on makes the CI stream where the hub lacks it, at the row's three copies, which a
// test's single server refuses, so a test makes it with ProvisionCI first and the listener uses it
// as it is.
func ProvisionNotifications(urls []string, s Settings) (EventStore, error) {
	js, done, err := jetStream(urls, "testnatsstream event store")
	if err != nil {
		return EventStore{}, err
	}
	defer done()
	for _, stream := range []string{NotificationsStream, CIStream} {
		if err := js.DeleteStream(stream); err != nil && !errors.Is(err, natsgo.ErrStreamNotFound) {
			return EventStore{}, fmt.Errorf("remove %s: %w", stream, err)
		}
	}
	notifications, err := Provision(urls, s)
	if err != nil {
		return EventStore{}, err
	}
	notificationsDurable := bus.ClickHouseDurableConfig()
	if _, err := js.AddConsumer(NotificationsStream, &notificationsDurable); err != nil {
		return EventStore{}, fmt.Errorf("make %s on %s: %w", NotificationsDurable, NotificationsStream, err)
	}
	var carried []string
	for _, filter := range NotificationsFilters {
		if slices.ContainsFunc(notifications.Subjects, func(subject string) bool { return bus.SubjectContains(subject, filter) }) {
			carried = append(carried, filter)
		}
	}
	return EventStore{Notifications: notifications, Carried: carried}, nil
}

// ProvisionCI makes the CI stream and CIDurable on it as the topology table's row declares them
// (topology.CIEventsStream: its subject, 72 hours, the old discarded, 2 minutes of duplicates and
// its byte limit; topology.ClickHouseCIDurable over its subject), the row the webhook listener's
// start creates both from and uses as it finds them. The row's three copies need a hub of three
// servers: the stream holds s's replicas, one by default, as the notification stream does
// (Provision), and the durable takes its stream's. A test that has the event store's migrations
// applied before the CI lane exists, as a deployment does until the lane is switched on, calls it
// after them.
func ProvisionCI(urls []string, s Settings) error {
	row, err := ciRow()
	if err != nil {
		return err
	}
	config := row.Config()
	config.Replicas = max(s.Replicas, 1)
	js, done, err := jetStream(urls, "testnatsstream ci stream")
	if err != nil {
		return err
	}
	defer done()
	if _, err := js.AddStream(&config); err != nil {
		return fmt.Errorf("make %s: %w", CIStream, err)
	}
	for _, consumer := range row.Consumers {
		durable := consumer.Config
		if _, err := js.AddConsumer(CIStream, &durable); err != nil {
			return fmt.Errorf("make %s on %s: %w", durable.Durable, CIStream, err)
		}
	}
	return nil
}

// ciRow is the topology table's row of the CI stream, with its declared consumers.
func ciRow() (topology.Store, error) {
	for _, store := range topology.Declared() {
		if store.Name() == topology.CIEventsStream {
			return store, nil
		}
	}
	return topology.Store{}, fmt.Errorf("the topology table declares no %s", topology.CIEventsStream)
}

// jetStream connects to the first server of urls as name, and answers its JetStream context and
// the close of the connection.
func jetStream(urls []string, name string) (natsgo.JetStreamContext, func(), error) {
	conn, err := natsgo.Connect(urls[0], natsgo.Name(name))
	if err != nil {
		return nil, nil, fmt.Errorf("connect to %s: %w", urls[0], err)
	}
	js, err := conn.JetStream()
	if err != nil {
		conn.Close()
		return nil, nil, err
	}
	return js, conn.Close, nil
}

// SetAckWait changes how long the durable name of stream waits for each acknowledgement before it
// delivers the message again, so a test can have a message delivered again that its reader holds
// unacknowledged for less than the durable's 60 s.
func SetAckWait(urls []string, stream, name string, wait time.Duration) error {
	js, done, err := jetStream(urls, "testnatsstream ack wait")
	if err != nil {
		return err
	}
	defer done()
	info, err := js.ConsumerInfo(stream, name)
	if err != nil {
		return fmt.Errorf("read %s on %s: %w", name, stream, err)
	}
	config := info.Config
	config.AckWait = wait
	if _, err := js.UpdateConsumer(stream, &config); err != nil {
		return fmt.Errorf("change %s's ack wait to %s: %w", name, wait, err)
	}
	return nil
}
