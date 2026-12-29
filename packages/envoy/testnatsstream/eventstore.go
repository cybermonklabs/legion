package testnatsstream

import (
	"errors"
	"fmt"
	"slices"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

const (
	NotificationsStream  = bus.Stream
	CIStream             = topology.CIEventsStream
	NotificationsDurable = bus.ClickHouseDurable
	CIDurable            = topology.ClickHouseCIDurable
	CIFilter             = topology.CIEventsSubjects
)

var pendingLanes = []string{bus.NotificationTopicPrefix + "envoy.github_rate.>"}

var NotificationsFilters = withLanes(bus.ClickHouseFilters(), pendingLanes)

func withLanes(subjects, lanes []string) []string {
	for _, lane := range lanes {
		if !slices.ContainsFunc(subjects, func(subject string) bool { return bus.SubjectContains(subject, lane) }) {
			subjects = append(subjects, lane)
		}
	}
	return subjects
}

func NotificationsDurableConfig() natsgo.ConsumerConfig {
	config := bus.ClickHouseDurableConfig()
	config.FilterSubjects = slices.Clone(NotificationsFilters)
	return config
}

type EventStore struct {
	Notifications natsgo.StreamConfig
	Carried       []string
}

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

func ProvisionNotifications(urls []string, s Settings, testLanes ...string) (EventStore, error) {
	for _, lane := range testLanes {
		if !slices.Contains(NotificationsFilters, lane) {
			return EventStore{}, fmt.Errorf("no event-store consumer filter matches test lane %s", lane)
		}
	}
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
	subjects := withLanes(slices.Clone(notifications.Subjects), pendingLanes)
	subjects = withLanes(subjects, testLanes)
	if len(subjects) > len(notifications.Subjects) {
		notifications.Subjects = subjects
		updated, err := js.UpdateStream(&notifications)
		if err != nil {
			return EventStore{}, fmt.Errorf("extend the notification stream's test lanes: %w", err)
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

func ciRow() (topology.Store, error) {
	for _, store := range topology.Declared() {
		if store.Name() == topology.CIEventsStream {
			return store, nil
		}
	}
	return topology.Store{}, fmt.Errorf("the topology table declares no %s", topology.CIEventsStream)
}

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
