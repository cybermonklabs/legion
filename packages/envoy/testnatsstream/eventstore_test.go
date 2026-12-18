//go:build unix

package testnatsstream_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testnatsstream"
)

// ProvisionNotifications makes the notification stream as Provision does and ProvisionCI the CI
// stream on the CI lane alone, with the two ClickHouse durables and their filters and limits.
// Carried is the filters the notification stream captures, which a publish shows: a publish on a
// carried filter is stored, and one on any other has no stream to take it. A second provisioning
// starts both streams from empty, and SetAckWait changes one durable's acknowledgement wait.
func TestProvisionMakesTheStreamsAndTheClickHouseDurables(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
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
	for _, durable := range []struct {
		stream, name string
		filters      []string
	}{
		{testnatsstream.NotificationsStream, testnatsstream.NotificationsDurable, testnatsstream.NotificationsFilters},
		{testnatsstream.CIStream, testnatsstream.CIDurable, []string{testnatsstream.CIFilter}},
	} {
		info, err := js.ConsumerInfo(durable.stream, durable.name)
		require.NoError(t, err, durable.name)
		require.Equal(t, durable.filters, info.Config.FilterSubjects, durable.name)
		require.Equal(t, natsgo.AckExplicitPolicy, info.Config.AckPolicy, durable.name)
		require.Equal(t, 60*time.Second, info.Config.AckWait, durable.name)
		require.Equal(t, 10_000, info.Config.MaxAckPending, durable.name)
	}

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
	info, err := js.ConsumerInfo(testnatsstream.NotificationsStream, testnatsstream.NotificationsDurable)
	require.NoError(t, err)
	require.Equal(t, time.Second, info.Config.AckWait)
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
		{"notifications.legion.lg.worker", "", "", false},
	} {
		stream, durable, ok := testnatsstream.DurableOf(carried, row.subject)
		if stream != row.stream || durable != row.durable || ok != row.ok {
			t.Errorf("DurableOf(%q) = %q, %q, %t; want %q, %q, %t", row.subject, stream, durable, ok, row.stream, row.durable, row.ok)
		}
	}
}
