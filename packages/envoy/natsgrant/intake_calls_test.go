//go:build unix

package natsgrant_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	nats "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/bodies"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func intakeTestGrant(p natsgrant.Permissions) testnats.Grant {
	return testnats.Grant{
		Publish:   testnats.GrantRules{Allow: p.Publish, Deny: p.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: p.Subscribe, Deny: p.SubscribeDeny},
	}
}

func intakeTestServer(t *testing.T) (*testnats.Granted, nats.JetStreamContext, string) {
	t.Helper()
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: public, Grant: intakeTestGrant(natsgrant.IntakeReceiver())})
	admin := testnats.Connect(t, server.AdminURL)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: bus.IntakeDeliveriesStream, Subjects: []string{bus.IntakeDeliverySubjects + ".>"}, Retention: nats.InterestPolicy, Storage: nats.FileStorage})
	require.NoError(t, err)
	for _, route := range []delivery.Route{delivery.GitHub, delivery.Slack} {
		_, err = js.AddConsumer(bus.IntakeDeliveriesStream, &nats.ConsumerConfig{Durable: delivery.Durable(route), FilterSubject: delivery.Filter(route), AckPolicy: nats.AckExplicitPolicy})
		require.NoError(t, err)
	}
	_, err = js.CreateObjectStore(&nats.ObjectStoreConfig{Bucket: bus.IntakeBodiesBucket, Storage: nats.FileStorage})
	require.NoError(t, err)
	return server, js, seed
}

func intakeSeedConnection(t *testing.T, uri, seed string, opts ...nats.Option) (*nats.Conn, <-chan error) {
	t.Helper()
	errs := make(chan error, 32)
	opts = append([]nats.Option{nats.Name(t.Name()), nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { errs <- err })}, opts...)
	conn, err := testnats.ConnectSeed(t, uri, seed, opts...)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn, errs
}

func intakeStartReads(t *testing.T, js nats.JetStreamContext) {
	t.Helper()
	for _, stream := range []string{bus.IntakeDeliveriesStream, "OBJ_" + bus.IntakeBodiesBucket} {
		_, err := js.StreamInfo(stream, nats.Context(testwait.Context(t)))
		require.NoError(t, err, "start reads %s", stream)
	}
	for _, durable := range []string{bus.IntakeGitHubDurable, bus.IntakeSlackDurable} {
		_, err := js.ConsumerInfo(bus.IntakeDeliveriesStream, durable, nats.Context(testwait.Context(t)))
		require.NoError(t, err, "start reads %s", durable)
	}
}

// If this test fails because it is brittle, delete it.
func TestEachIntakeGrantAllowsEachCallItsProgramMakes(t *testing.T) {
	t.Parallel()
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"envoy.intake.deliveries.>",
			"$JS.API.STREAM.INFO.ENVOY_INTAKE_DELIVERIES",
			"$JS.API.CONSUMER.INFO.ENVOY_INTAKE_DELIVERIES.envoy-intake-github",
			"$JS.API.CONSUMER.INFO.ENVOY_INTAKE_DELIVERIES.envoy-intake-slack",
			"$JS.API.STREAM.INFO.OBJ_envoy_intake_bodies",
			"$JS.API.STREAM.MSG.GET.OBJ_envoy_intake_bodies",
			"$JS.API.STREAM.PURGE.OBJ_envoy_intake_bodies",
			"$O.envoy_intake_bodies.C.>", "$O.envoy_intake_bodies.M.>",
		},
		Subscribe: []string{"_INBOX_envoy._intake_receiver.>"},
	}, natsgrant.IntakeReceiver(), "receiver must hold exactly its runtime calls")
	server, admin, seed := intakeTestServer(t)
	receiver, errs := intakeSeedConnection(t, server.URL(), seed, nats.CustomInboxPrefix(bus.IntakeReceiverInbox))
	js, err := receiver.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	intakeStartReads(t, js)
	bodyStore, err := bodies.Open(js, bus.IntakeBodiesBucket)
	require.NoError(t, err)
	payload := bytes.Repeat([]byte("a nonempty body\n"), 50_000)
	d := delivery.Delivery{Route: delivery.GitHub, SenderID: "receiver-deletes", Digest: strings.Repeat("a", 64)}
	identity, err := d.Identity()
	require.NoError(t, err)
	name := delivery.ObjectName(identity, "attempt")
	require.NoError(t, bodyStore.Put(testwait.Context(t), name, payload))
	require.NoError(t, bodyStore.Delete(testwait.Context(t), name))
	for _, route := range []delivery.Route{delivery.GitHub, delivery.Slack} {
		d := delivery.Delivery{Route: route, SenderID: "example-sender", Digest: strings.Repeat("a", 64)}
		identity, err := d.Identity()
		require.NoError(t, err)
		subject := delivery.Subject(identity, "attempt-1")
		_, err = js.Publish(subject, []byte("stored delivery"), nats.Context(testwait.Context(t)))
		require.NoError(t, err)
		stored, err := admin.GetLastMsg(bus.IntakeDeliveriesStream, subject)
		require.NoError(t, err)
		require.Equal(t, []byte("stored delivery"), stored.Data)
	}
	require.NoError(t, receiver.FlushWithContext(testnats.Context(t)))
	select {
	case err := <-errs:
		t.Fatalf("the receiver's call was refused: %v", err)
	default:
	}
	info, err := admin.StreamInfo(bus.IntakeDeliveriesStream)
	require.NoError(t, err)
	require.EqualValues(t, 2, info.State.Consumers, "only the two provisioned durables remain")
}

// refusalWait is how long intakePublishRefused waits for the server's refusal once a flush has
// crossed the publish. The server sends the refusal before its answer to that flush, so the wait only
// covers the client's delivery of its asynchronous error.
const refusalWait = 10 * time.Second

// intakePublishRefused publishes value on subject and requires the server's refusal of that publish
// within refusalWait of the flush that follows it, so a grant that admits subject fails the test in
// seconds and not at its deadline.
func intakePublishRefused(t *testing.T, conn *nats.Conn, errs <-chan error, subject string, value any) {
	t.Helper()
	body, err := json.Marshal(value)
	require.NoError(t, err)
	require.NoError(t, conn.Publish(subject, body))
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
	wait := time.NewTimer(refusalWait)
	defer wait.Stop()
	for {
		select {
		case err := <-errs:
			if errors.Is(err, nats.ErrPermissionViolation) && strings.Contains(err.Error(), `Publish to "`+subject+`"`) {
				return
			}
		case <-wait.C:
			t.Fatalf("the server did not refuse the publish to %s within %s of the flush that followed it", subject, refusalWait)
		}
	}
}

func TestNeitherIntakeGrantCreatesOrChangesAStream(t *testing.T) {
	t.Parallel()
	server, admin, seed := intakeTestServer(t)
	grant := natsgrant.IntakeReceiver()
	forbidden := []string{
		"$JS.API.STREAM.CREATE.>", "$JS.API.STREAM.UPDATE.>",
		"$JS.API.CONSUMER.CREATE.>", "$JS.API.CONSUMER.DURABLE.CREATE.>",
	}
	for _, call := range forbidden {
		for _, allow := range grant.Publish {
			require.False(t, natsserver.SubjectsCollide(allow, call), "%s allows %s", call, allow)
		}
	}
	conn, errs := intakeSeedConnection(t, server.URL(), seed, nats.CustomInboxPrefix(bus.IntakeReceiverInbox))
	for _, operation := range []string{"CREATE", "UPDATE"} {
		for _, copyKind := range []string{"source", "mirror", "republish"} {
			name := "COPY_receiver_" + copyKind
			if operation == "UPDATE" {
				_, err := admin.AddStream(&nats.StreamConfig{Name: name, Subjects: []string{"example.copy.receiver." + copyKind}})
				require.NoError(t, err)
			}
			cfg := nats.StreamConfig{Name: name}
			switch copyKind {
			case "source":
				cfg.Sources = []*nats.StreamSource{{Name: bus.IntakeDeliveriesStream}}
			case "mirror":
				cfg.Mirror = &nats.StreamSource{Name: bus.IntakeDeliveriesStream}
			case "republish":
				cfg.Subjects = []string{"example.copy.receiver." + copyKind}
				cfg.RePublish = &nats.RePublish{Source: ">", Destination: bus.IntakeDeliverySubjects + ".github.copied.attempt"}
			}
			intakePublishRefused(t, conn, errs, "$JS.API.STREAM."+operation+"."+name, cfg)
			info, err := admin.StreamInfo(name)
			if operation == "CREATE" {
				require.ErrorIs(t, err, nats.ErrStreamNotFound)
			} else {
				require.NoError(t, err)
				require.Empty(t, info.Config.Sources)
				require.Nil(t, info.Config.Mirror)
				require.Nil(t, info.Config.RePublish)
			}
		}
	}
	for _, route := range []delivery.Route{delivery.GitHub, delivery.Slack} {
		filter := delivery.Filter(route)
		stream := bus.IntakeDeliveriesStream
		durable := delivery.Durable(route)
		for _, suffix := range []string{
			"CONSUMER.CREATE." + stream,
			"CONSUMER.CREATE." + stream + ".stolen",
			"CONSUMER.CREATE." + stream + ".stolen." + filter,
			"CONSUMER.DURABLE.CREATE." + stream + ".stolen",
			"CONSUMER.CREATE." + stream + "." + durable,
			"CONSUMER.CREATE." + stream + "." + durable + "." + filter,
		} {
			intakePublishRefused(t, conn, errs, "$JS.API."+suffix, map[string]any{"stream_name": stream, "config": nats.ConsumerConfig{DeliverSubject: conn.NewInbox(), FilterSubject: filter}})
		}
	}
	for _, bucket := range []string{"envoy_intake_held", bus.CIStateBucket, "envoy_ci_evidence", bus.WebhookRedeliveryBucket} {
		intakePublishRefused(t, conn, errs, "$JS.API.DIRECT.GET.KV_"+bucket+".$KV."+bucket+".kept", nil)
	}
	info, err := admin.StreamInfo(bus.IntakeDeliveriesStream)
	require.NoError(t, err)
	require.EqualValues(t, 2, info.State.Consumers, "only the two provisioned durables remain")
}
