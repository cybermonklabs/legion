package natsgrant_test

import (
	"fmt"
	"testing"

	nats "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// Under the grant that a daemon has today it may give its consumers the filters of its own project: it
// takes them over at their place, with the message that the daemon before it did not acknowledge.
func TestAScopedDaemonMayNarrowItsDispatchConsumersToItsOwnProjectInPlace(t *testing.T) {
	t.Parallel()
	grant, err := natsgrant.WithinProjects(natsgrant.Daemon(), scopedProjects, scopedAccount)
	require.NoError(t, err)
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: intakeTestGrant(grant)})
	ctx := testnats.Context(t)
	hub, err := jetstream.New(testnats.Connect(t, server.AdminURL))
	require.NoError(t, err)
	_, err = hub.CreateStream(ctx, jetstream.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}})
	require.NoError(t, err)
	conn, _ := intakeSeedConnection(t, server.URL(), seed, nats.CustomInboxPrefix(natsgrant.InboxPrefix(scopedAccount)))
	daemon, err := jetstream.New(conn)
	require.NoError(t, err)

	for _, row := range []struct{ name, every, of, event string }{
		{"dispatch", "notifications.dispatch.issue.>", "notifications.dispatch.issue.%s.>", "notifications.dispatch.issue.%[1]s.%[1]s-1.issue.updated"},
		{"project", "notifications.dispatch.project.*.project.updated", "notifications.dispatch.project.%s.project.updated", "notifications.dispatch.project.%s.project.updated"},
		{"project-access", "notifications.dispatch.project.*.project.access_changed", "notifications.dispatch.project.%s.project.access_changed", "notifications.dispatch.project.%s.project.access_changed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			durable, own := "legion-go-ACME-"+row.name, fmt.Sprintf(row.of, "ACME")
			ownEvent, foreignEvent := fmt.Sprintf(row.event, "ACME"), fmt.Sprintf(row.event, "PEER")
			store := func(subject, body string) {
				t.Helper()
				_, err := hub.Publish(ctx, subject, []byte(body))
				require.NoError(t, err)
			}
			next := func(consumer jetstream.Consumer, body string) jetstream.Msg {
				t.Helper()
				message, err := consumer.Next(jetstream.FetchContext(ctx))
				require.NoError(t, err)
				require.Equal(t, body, string(message.Data()), "read on %s", message.Subject())
				return message
			}
			config := jetstream.ConsumerConfig{Durable: durable, FilterSubject: row.every, AckPolicy: jetstream.AckExplicitPolicy}
			older, err := daemon.CreateConsumer(ctx, bus.Stream, config)
			require.NoError(t, err, "a daemon that reads every project opens its consumer")
			store(foreignEvent, "another project's first")
			store(ownEvent, "own first")
			require.NoError(t, next(older, "another project's first").DoubleAck(ctx))
			unacknowledged := next(older, "own first")

			config.FilterSubject = own
			newer, err := daemon.UpdateConsumer(ctx, bus.Stream, config)
			require.NoError(t, err, "a daemon that reads its own project takes the consumer over")
			require.NoError(t, unacknowledged.Nak())
			require.NoError(t, next(newer, "own first").DoubleAck(ctx))
			store(foreignEvent, "another project's second")
			store(ownEvent, "own second")
			require.NoError(t, next(newer, "own second").DoubleAck(ctx))
			info, err := newer.Info(ctx)
			require.NoError(t, err)
			require.Zero(t, info.NumPending, "the narrowed consumer still has another project's event to read")

			for _, probe := range []string{"-probe", "-probe-leader"} {
				config.Durable = durable + probe
				_, err := daemon.CreateConsumer(ctx, bus.Stream, config)
				require.NoError(t, err, "open %s on %s", config.Durable, own)
			}
		})
	}
}
