package natsgrant_test

import (
	"encoding/json"
	"fmt"
	"testing"

	nats "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// A daemon that gives its consumers the filters of its own project runs beside one that reads every
// project, and follows one on the same durables: it takes them over at their place, with the message
// that the one before it did not acknowledge.
func TestAScopedDaemonMayNarrowItsDispatchConsumersToItsOwnProjectInPlace(t *testing.T) {
	t.Parallel()
	const create = "$JS.API.CONSUMER.CREATE." + bus.Stream + "."
	grant, err := natsgrant.WithinProjects(natsgrant.Daemon(), scopedProjects, scopedAccount)
	require.NoError(t, err)
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: intakeTestGrant(grant)})
	ctx := testnats.Context(t)
	hub, err := jetstream.New(testnats.Connect(t, server.AdminURL))
	require.NoError(t, err)
	_, err = hub.CreateStream(ctx, jetstream.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}})
	require.NoError(t, err)
	conn, refusals := intakeSeedConnection(t, server.URL(), seed, nats.CustomInboxPrefix(natsgrant.InboxPrefix(scopedAccount)))
	daemon, err := jetstream.New(conn)
	require.NoError(t, err)

	for _, row := range []struct{ name, every, of, event string }{
		{"dispatch", "notifications.dispatch.issue.>", "notifications.dispatch.issue.%s.>", "notifications.dispatch.issue.%[1]s.%[1]s-1.issue.updated"},
		{"project", "notifications.dispatch.project.*.project.updated", "notifications.dispatch.project.%s.project.updated", "notifications.dispatch.project.%s.project.updated"},
		{"project-access", "notifications.dispatch.project.*.project.access_changed", "notifications.dispatch.project.%s.project.access_changed", "notifications.dispatch.project.%s.project.access_changed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			durable := "legion-go-ACME-" + row.name
			own, foreign := fmt.Sprintf(row.of, "ACME"), fmt.Sprintf(row.of, "PEER")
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
			store(foreignEvent, "another project's second")
			store(ownEvent, "own second")
			require.NoError(t, next(newer, "own first").DoubleAck(ctx))
			require.NoError(t, next(newer, "own second").DoubleAck(ctx))
			info, err := newer.Info(ctx)
			require.NoError(t, err)
			require.Zero(t, info.NumPending, "the narrowed consumer still has another project's event to read")

			for _, suffix := range []string{"", "-probe", "-probe-leader"} {
				if suffix != "" {
					for _, filter := range []string{row.every, own} {
						_, err := daemon.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{Durable: durable + suffix, FilterSubject: filter, AckPolicy: jetstream.AckExplicitPolicy})
						require.NoError(t, err, "open %s%s on %s", durable, suffix, filter)
						require.NoError(t, hub.DeleteConsumer(ctx, bus.Stream, durable+suffix))
					}
				}
				subject := create + durable + suffix + "." + foreign
				require.NoError(t, conn.Publish(subject, []byte("{}")))
				awaitRefused(t, refusals, subject, "a consumer of another project's events")
			}
			body, err := json.Marshal(map[string]any{"stream_name": bus.Stream, "config": map[string]any{
				"durable_name": durable, "ack_policy": "explicit", "filter_subject": foreign,
			}})
			require.NoError(t, err)
			reply, err := conn.RequestWithContext(ctx, create+durable+"."+own, body)
			require.NoError(t, err)
			var answer struct{ Error *jetstream.APIError }
			require.NoError(t, json.Unmarshal(reply.Data, &answer))
			require.NotNil(t, answer.Error, "JetStream took another project's filter in the body of a create on the own one's subject")
		})
	}
}
