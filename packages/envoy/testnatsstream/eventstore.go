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
	NotificationsDurable = "clickhouse-notifications"
	CIDurable            = "clickhouse-ci"
	CIFilter             = topology.CIEventsSubjects
)

// NotificationsFilters are the subjects NotificationsDurable is declared with, which the event
// store's reader reads through it: the subjects each owner publishes its own facts on, not the
// copies the listener fans out to recipients. nats-server 2.15 takes a filter its stream does not
// capture, so the durable carries all five whatever the stream carries; a lane the stream does not
// capture yet reaches no reader until it does.
var NotificationsFilters = []string{
	bus.DispatchTopicPrefix + ">",
	"notifications.legion.*.state",
	"notifications.legion.*.worker",
	"notifications.github.>",
	"notifications.envoy.refused_message_end.>",
}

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

// ProvisionNotifications removes both streams the event store reads, so a test that runs on
// servers an earlier test used starts from no message and with no CI stream, then makes the
// notification stream as the listener makes it (Provision, with s) and NotificationsDurable on it.
// A durable here, and ProvisionCI's, is a ClickHouse server's: a pull consumer with explicit
// acknowledgements, from its stream's first message, with no delivery limit, at most 10,000
// messages unacknowledged and 60 s for each acknowledgement. No listener on this tree makes the
// durables, so this fixture does, outside Dispatch's trees; the webhook listener with ENVOY_CI_LANE
// on makes the CI stream where the hub lacks it, at the row's three copies, which a test's single
// server refuses, so a test makes it with ProvisionCI first and the listener uses it as it is.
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
	if _, err := js.AddConsumer(NotificationsStream, durableConfig(NotificationsDurable, NotificationsFilters)); err != nil {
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

// ProvisionCI makes the CI stream as the topology table's row declares it (topology.CIEventsStream:
// its subject, 72 hours, the old discarded, 2 minutes of duplicates and its byte limit), the row
// the webhook listener's start creates it from and uses as it finds it, and CIDurable on it. The
// row's three copies need a hub of three servers: the stream holds s's replicas, one by default, as
// the notification stream does (Provision). A test that has the event store's migrations applied
// before the CI lane exists, as a deployment does until the lane is switched on, calls it after
// them.
func ProvisionCI(urls []string, s Settings) error {
	config, err := ciStreamConfig()
	if err != nil {
		return err
	}
	config.Replicas = max(s.Replicas, 1)
	js, done, err := jetStream(urls, "testnatsstream ci stream")
	if err != nil {
		return err
	}
	defer done()
	if _, err := js.AddStream(&config); err != nil {
		return fmt.Errorf("make %s: %w", CIStream, err)
	}
	if _, err := js.AddConsumer(CIStream, durableConfig(CIDurable, []string{CIFilter})); err != nil {
		return fmt.Errorf("make %s on %s: %w", CIDurable, CIStream, err)
	}
	return nil
}

// ciStreamConfig is the CI stream's configuration as the topology table's row declares it.
func ciStreamConfig() (natsgo.StreamConfig, error) {
	for _, store := range topology.Declared() {
		if store.Name() == topology.CIEventsStream {
			return store.Config(), nil
		}
	}
	return natsgo.StreamConfig{}, fmt.Errorf("the topology table declares no %s", topology.CIEventsStream)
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

// durableConfig is a ClickHouse durable named name over filters.
func durableConfig(name string, filters []string) *natsgo.ConsumerConfig {
	return &natsgo.ConsumerConfig{
		Durable:        name,
		FilterSubjects: filters,
		AckPolicy:      natsgo.AckExplicitPolicy,
		DeliverPolicy:  natsgo.DeliverAllPolicy,
		ReplayPolicy:   natsgo.ReplayInstantPolicy,
		MaxDeliver:     -1,
		MaxAckPending:  10_000,
		AckWait:        60 * time.Second,
	}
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
