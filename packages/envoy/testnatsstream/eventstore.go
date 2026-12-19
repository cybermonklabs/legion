package testnatsstream

import (
	"errors"
	"fmt"
	"slices"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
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

// pendingLanes are lanes the event store reads that this build's bus does not declare: the build
// that declares one makes the notification stream carry it and ClickHouse's durable filter it.
// ProvisionNotifications adds each lane the bus lacks to the test's stream and durable, as that
// build holds them; a lane the bus declares is taken from the bus and added nowhere.
var pendingLanes = []string{bus.NotificationTopicPrefix + "envoy.github_rate.>"}

// NotificationsFilters are the subjects NotificationsDurable is declared with, which the event
// store's reader reads through it: the listener's declaration (bus.ClickHouseFilters), which the
// listener's start makes the durable from (bus.EnsureClickHouseDurable), and each pending lane it
// lacks (pendingLanes).
var NotificationsFilters = withPendingLanes(bus.ClickHouseFilters())

// withPendingLanes is subjects and each pending lane (pendingLanes) none of them holds.
func withPendingLanes(subjects []string) []string {
	for _, lane := range pendingLanes {
		if !slices.ContainsFunc(subjects, func(subject string) bool { return bus.SubjectContains(subject, lane) }) {
			subjects = append(subjects, lane)
		}
	}
	return subjects
}

// NotificationsDurableConfig is NotificationsDurable as a test's store makes it: the listener's
// declaration (bus.ClickHouseDurableConfig) over NotificationsFilters.
func NotificationsDurableConfig() natsgo.ConsumerConfig {
	config := bus.ClickHouseDurableConfig()
	config.FilterSubjects = slices.Clone(NotificationsFilters)
	return config
}

// EventStore is what ProvisionNotifications made: the notification stream's configuration, as the
// listener's owning connect makes it (Provision) with the pending lanes (pendingLanes), and
// Carried, the NotificationsFilters that stream captures, so a publish on them is stored.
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

// ProvisionNotifications removes both streams the event store reads, so a test that runs on
// servers an earlier test used starts from no message and with no CI stream, then makes the
// notification stream as the listener makes it (Provision, with s), with each pending lane it
// lacks added (pendingLanes), and NotificationsDurable on it (NotificationsDurableConfig). The
// webhook listener with ENVOY_CI_LANE on makes the CI stream where the hub lacks it, at the row's
// three copies, which a test's single server refuses, so a test makes it with ProvisionCI first
// and the listener uses it as it is.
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
	if subjects := withPendingLanes(slices.Clone(notifications.Subjects)); len(subjects) > len(notifications.Subjects) {
		notifications.Subjects = subjects
		updated, err := js.UpdateStream(&notifications)
		if err != nil {
			return EventStore{}, fmt.Errorf("add the pending lanes %v to %s: %w", pendingLanes, NotificationsStream, err)
		}
		notifications = updated.Config
	}
	notificationsDurable := NotificationsDurableConfig()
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
