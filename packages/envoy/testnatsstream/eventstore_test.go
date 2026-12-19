//go:build unix

package testnatsstream_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/envoy/topology"
)

// startLargeFileStore runs a NATS server with JetStream whose file store limit nats-server takes
// as given (testnats.LargeFileStoreLimit, as main's CI lane tests give their hubs), and returns its
// client URL: ProvisionCI's stream reserves the topology row's byte limit, past what a CI runner's
// free disk gives a server that reads its limit from the disk.
func startLargeFileStore(t *testing.T) string {
	t.Helper()
	_, url := testnats.StartConfig(t, fmt.Sprintf("jetstream { max_file_store: %d }\n", int64(testnats.LargeFileStoreLimit)), []string{"-js"}, true)
	return url
}

// ProvisionNotifications makes the notification stream as Provision does and ProvisionCI the CI
// stream on the CI lane alone, with the two ClickHouse durables as the listener's start declares
// them, every setting it compares: the notification durable from bus (ClickHouseDurableConfig)
// with the GitHub rate lane the event store reads (notifications.envoy.github_rate.>), which the
// stream carries too, and the CI durable from the topology table's row (ClickHouseCIDurable).
// Carried is the filters the notification stream captures, which a publish shows: a publish on a
// carried filter is stored, and one on any other has no stream to take it. A second provisioning
// starts both streams from empty, and SetAckWait changes one durable's acknowledgement wait. The
// control makes a durable whose filters lack one of the declaration's, as a fixture that drifted
// from bus would, and the same comparison names its filters.
func TestProvisionMakesTheStreamsAndTheClickHouseDurables(t *testing.T) {
	t.Parallel()
	url := startLargeFileStore(t)
	settings := testnatsstream.Settings{Environment: testnats.SeedOnly("")}
	provision := func() testnatsstream.EventStore {
		t.Helper()
		store, err := testnatsstream.ProvisionNotifications([]string{url}, settings)
		require.NoError(t, err)
		require.NoError(t, testnatsstream.ProvisionCI([]string{url}, settings))
		return store
	}
	store := provision()
	conn, err := natsgo.Connect(url)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	require.NoError(t, err)

	ci, err := js.StreamInfo(testnatsstream.CIStream)
	require.NoError(t, err)
	require.Equal(t, []string{testnatsstream.CIFilter}, ci.Config.Subjects)
	var ciWant natsgo.ConsumerConfig
	for _, store := range topology.Declared() {
		if store.Name() == topology.CIEventsStream && len(store.Consumers) == 1 {
			ciWant = store.Consumers[0].Config
		}
	}
	require.Equal(t, testnatsstream.CIDurable, ciWant.Durable, "the topology row of %s declares no durable %s", topology.CIEventsStream, testnatsstream.CIDurable)
	for _, durable := range []struct {
		stream string
		want   natsgo.ConsumerConfig
	}{
		{testnatsstream.NotificationsStream, testnatsstream.NotificationsDurableConfig()},
		{testnatsstream.CIStream, ciWant},
	} {
		info, err := js.ConsumerInfo(durable.stream, durable.want.Durable)
		require.NoError(t, err, durable.want.Durable)
		require.Empty(t, durableDifferences(info.Config, durable.want), "%s on %s differs from its declaration", durable.want.Durable, durable.stream)
	}
	require.Subset(t, testnatsstream.NotificationsFilters, bus.ClickHouseFilters())
	require.Contains(t, testnatsstream.NotificationsFilters, "notifications.envoy.github_rate.>", "the GitHub rate lane, which the event store reads")
	require.Contains(t, store.Carried, "notifications.envoy.github_rate.>", "the stream carries the GitHub rate lane")
	require.Equal(t, testnatsstream.NotificationsFilters, testnatsstream.NotificationsDurableConfig().FilterSubjects)

	drifted := testnatsstream.NotificationsDurableConfig()
	drifted.Durable, drifted.FilterSubjects = "clickhouse-drifted", drifted.FilterSubjects[1:]
	_, err = js.AddConsumer(testnatsstream.NotificationsStream, &drifted)
	require.NoError(t, err)
	info, err := js.ConsumerInfo(testnatsstream.NotificationsStream, drifted.Durable)
	require.NoError(t, err)
	want := testnatsstream.NotificationsDurableConfig()
	want.Durable = drifted.Durable
	differences := durableDifferences(info.Config, want)
	require.Equal(t, []string{"filters"}, differences, "control: a durable that lacks the filter %s", want.FilterSubjects[0])
	t.Logf("control: a durable that lacks %s differs from the declaration in %v", want.FilterSubjects[0], differences)

	require.NotEmpty(t, store.Carried)
	for _, filter := range testnatsstream.NotificationsFilters {
		subject := strings.NewReplacer("*", "probe", ">", "probe").Replace(filter)
		_, err := js.Publish(subject, []byte("{}"), natsgo.AckWait(5*time.Second))
		if slices.Contains(store.Carried, filter) {
			require.NoError(t, err, "a publish on %s, which Carried names", subject)
		} else {
			require.Error(t, err, "a publish on %s, which Carried does not name, was stored", subject)
		}
	}
	_, err = js.Publish("notifications.ci.acme.widgets.workflow_job", []byte("{}"))
	require.NoError(t, err)

	provision()
	for _, stream := range []string{testnatsstream.NotificationsStream, testnatsstream.CIStream} {
		info, err := js.StreamInfo(stream)
		require.NoError(t, err, stream)
		require.Zero(t, info.State.Msgs, "%s after a second provisioning", stream)
	}

	require.NoError(t, testnatsstream.SetAckWait([]string{url}, testnatsstream.NotificationsStream, testnatsstream.NotificationsDurable, time.Second))
	info, err = js.ConsumerInfo(testnatsstream.NotificationsStream, testnatsstream.NotificationsDurable)
	require.NoError(t, err)
	require.Equal(t, time.Second, info.Config.AckWait)
}

// durableDifferences names each setting of got, a durable as the server reports it, that differs
// from want, its declaration: its name, its filters (in any order, whichever field holds them), and
// its acknowledgement, delivery and replay policies, delivery limit, unacknowledged bound and
// acknowledgement wait, the settings the listener's start compares (bus.EnsureClickHouseDurable).
func durableDifferences(got, want natsgo.ConsumerConfig) []string {
	filters := func(config natsgo.ConsumerConfig) []string {
		subjects := slices.Clone(config.FilterSubjects)
		if config.FilterSubject != "" {
			subjects = append(subjects, config.FilterSubject)
		}
		slices.Sort(subjects)
		return subjects
	}
	var differences []string
	for _, setting := range []struct {
		name    string
		differs bool
	}{
		{"name", got.Durable != want.Durable},
		{"filters", !slices.Equal(filters(got), filters(want))},
		{"ack policy", got.AckPolicy != want.AckPolicy},
		{"deliver policy", got.DeliverPolicy != want.DeliverPolicy},
		{"replay policy", got.ReplayPolicy != want.ReplayPolicy},
		{"max deliver", got.MaxDeliver != want.MaxDeliver},
		{"max ack pending", got.MaxAckPending != want.MaxAckPending},
		{"ack wait", got.AckWait != want.AckWait},
	} {
		if setting.differs {
			differences = append(differences, setting.name)
		}
	}
	return differences
}

// DurableOf names the durable that reads a subject: the CI durable for a CI subject, the
// notification durable for a subject of a carried lane, and none for a recipient's copy or for a
// lane the stream does not capture.
func TestDurableOf(t *testing.T) {
	t.Parallel()
	carried := []string{"notifications.dispatch.>", "notifications.legion.*.state", "notifications.github.>"}
	for _, row := range []struct {
		subject, stream, durable string
		ok                       bool
	}{
		{"notifications.ci.acme.widgets.workflow_job", testnatsstream.CIStream, testnatsstream.CIDurable, true},
		{"notifications.dispatch.issue.TT-1.issue.updated", testnatsstream.NotificationsStream, testnatsstream.NotificationsDurable, true},
		{"notifications.legion.lg.state", testnatsstream.NotificationsStream, testnatsstream.NotificationsDurable, true},
		{"notifications.agent.x", "", "", false},
		{"notifications.envoy.refused_message_end.s", "", "", false},
		{"notifications.envoy.github_rate.octo-org._", "", "", false},
		{"notifications.legion.lg.worker", "", "", false},
	} {
		stream, durable, ok := testnatsstream.DurableOf(carried, row.subject)
		if stream != row.stream || durable != row.durable || ok != row.ok {
			t.Errorf("DurableOf(%q) = %q, %q, %t; want %q, %q, %t", row.subject, stream, durable, ok, row.stream, row.durable, row.ok)
		}
	}
}

// ProvisionCI makes the CI stream as the topology table's row declares it, the row the webhook
// listener's start creates it from (topology.CIEventsStream): its subject, retention, storage,
// discard, age, byte limit and two-minute duplicate window. The one field a test server cannot
// take is the row's three copies, so it holds the copies Settings names, one by default. It makes
// CIDurable on it over the row's subject, the durable the event store's reader reads.
func TestProvisionCIMakesTheStreamTheTopologyRowDeclares(t *testing.T) {
	t.Parallel()
	url := startLargeFileStore(t)
	settings := testnatsstream.Settings{Environment: testnats.SeedOnly("")}
	_, err := testnatsstream.ProvisionNotifications([]string{url}, settings)
	require.NoError(t, err)
	require.NoError(t, testnatsstream.ProvisionCI([]string{url}, settings))
	conn, err := natsgo.Connect(url)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	require.NoError(t, err)
	info, err := js.StreamInfo(testnatsstream.CIStream)
	require.NoError(t, err)

	var row natsgo.StreamConfig
	for _, store := range topology.Declared() {
		if store.Name() == topology.CIEventsStream {
			row = store.Config()
		}
	}
	require.Equal(t, topology.CIEventsStream, row.Name, "the topology table declares no %s", topology.CIEventsStream)
	require.Equal(t, topology.CIEventsStream, testnatsstream.CIStream)
	require.Equal(t, []string{topology.CIEventsSubjects}, []string{testnatsstream.CIFilter})
	held := info.Config
	require.Equal(t, row.Subjects, held.Subjects)
	require.Equal(t, row.Retention, held.Retention)
	require.Equal(t, row.Storage, held.Storage)
	require.Equal(t, row.Discard, held.Discard)
	require.Equal(t, row.MaxAge, held.MaxAge)
	require.Equal(t, row.MaxBytes, held.MaxBytes, "the byte limit")
	require.Equal(t, row.Duplicates, held.Duplicates, "the duplicate window")
	require.Equal(t, 1, held.Replicas)
	consumer, err := js.ConsumerInfo(testnatsstream.CIStream, testnatsstream.CIDurable)
	require.NoError(t, err)
	filters := consumer.Config.FilterSubjects
	if consumer.Config.FilterSubject != "" {
		filters = append(filters, consumer.Config.FilterSubject)
	}
	require.Equal(t, row.Subjects, filters, "the durable's filters")
}
