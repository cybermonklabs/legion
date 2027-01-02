//go:build unix

package natsgrant_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// migrationNamesRead is bus.StreamConsumerNamesSubject written out, so a change to the constant
// fails this test rather than moves it along.
const migrationNamesRead = "$JS.API.CONSUMER.NAMES.ENVOY_NOTIFICATIONS"

func TestTheMigrationNamesGrantIsLimitedToItsOwningServices(t *testing.T) {
	t.Parallel()
	require.Equal(t, migrationNamesRead, bus.StreamConsumerNamesSubject)
	session, err := natsgrant.Session("ses_names")
	require.NoError(t, err)
	type user struct {
		name  string
		grant natsgrant.Permissions
		seed  string
	}
	allowed := []user{
		{name: "Listener", grant: natsgrant.Listener("example-host-a", storeWords)},
		{name: "WebhookListener", grant: natsgrant.WebhookListener("example-host-c", storeWords)},
		{name: "DispatchListener", grant: natsgrant.DispatchListener("example-dispatch-listener", storeWords)},
	}
	refused := []user{
		{name: "Host", grant: natsgrant.Host("example-host-d")},
		{name: "Session", grant: session},
		{name: "Dispatch", grant: natsgrant.Dispatch("example-dispatch", storeWords)},
	}
	var granted []testnats.GrantedUser
	for _, list := range [][]user{allowed, refused} {
		for i := range list {
			seed, public := testnats.User(t)
			list[i].seed = seed
			granted = append(granted, testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(list[i].grant)})
		}
	}
	server := testnats.StartGranted(t, granted...)
	admin := testnats.Connect(t, server.AdminURL)
	js, err := jetstream.New(admin)
	require.NoError(t, err)
	ctx := testwait.Context(t)
	_, err = js.CreateStream(ctx, jetstream.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: jetstream.MemoryStorage})
	require.NoError(t, err)
	_, err = js.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{Durable: "svc-listed", AckPolicy: jetstream.AckExplicitPolicy})
	require.NoError(t, err)
	const otherNames = "$JS.API.CONSUMER.NAMES.OTHER_STREAM"

	for _, u := range allowed {
		conn, errs := streamNamesConnection(t, server.URL(), u.seed, u.name)
		answer := requestUnrefused(t, ctx, conn, errs, migrationNamesRead, []byte(`{"offset":0}`), u.name)
		require.JSONEq(t, `{"type":"io.nats.jetstream.api.v1.consumer_names_response","total":1,"offset":0,"limit":1024,"consumers":["svc-listed"]}`, string(answer.Data),
			"%s's page of the stream's consumer names", u.name)
		requireNoViolation(t, conn, errs, u.name)
		require.NoError(t, conn.Publish(otherNames, nil))
		require.NoError(t, conn.Flush())
		refusal := testwait.Receive(t, "the server's refusal of "+u.name+"'s "+otherNames, errs)
		require.True(t, errors.Is(refusal, natsgo.ErrPermissionViolation) && strings.Contains(refusal.Error(), `Publish to "`+otherNames+`"`),
			"%s's publish to %s: got %v, want the permissions violation naming it", u.name, otherNames, refusal)
	}
	for _, u := range refused {
		conn, errs := streamNamesConnection(t, server.URL(), u.seed, u.name)
		require.NoError(t, conn.Publish(migrationNamesRead, nil))
		require.NoError(t, conn.Flush())
		refusal := testwait.Receive(t, "the server's refusal of "+u.name+"'s "+migrationNamesRead, errs)
		require.True(t, errors.Is(refusal, natsgo.ErrPermissionViolation) && strings.Contains(refusal.Error(), `Publish to "`+migrationNamesRead+`"`),
			"%s's publish to %s: got %v, want the permissions violation naming it", u.name, migrationNamesRead, refusal)
	}
}

// requestUnrefused is conn's request on subject with body, its answer within ctx, and fails the
// test naming who as soon as errs, conn's asynchronous errors, carries the server's refusal of a
// publish, rather than when ctx's wait for an answer the refusal keeps from coming ends.
func requestUnrefused(t *testing.T, ctx context.Context, conn *natsgo.Conn, errs <-chan error, subject string, body []byte, who string) *natsgo.Msg {
	t.Helper()
	type answer struct {
		msg *natsgo.Msg
		err error
	}
	answered := make(chan answer, 1)
	go func() {
		msg, err := conn.RequestWithContext(ctx, subject, body)
		answered <- answer{msg, err}
	}()
	for {
		select {
		case got := <-answered:
			require.NoError(t, got.err, "%s's request on %s", who, subject)
			return got.msg
		case err := <-errs:
			require.False(t, errors.Is(err, natsgo.ErrPermissionViolation), "the server refused %s's request on %s: %v", who, subject, err)
		}
	}
}

// requireNoViolation fails the test on a permissions violation the server reported to the
// connection whose errors errs carries, once a flush has crossed every call it made.
func requireNoViolation(t *testing.T, conn *natsgo.Conn, errs <-chan error, who string) {
	t.Helper()
	require.NoError(t, conn.Flush())
	for {
		select {
		case err := <-errs:
			require.False(t, errors.Is(err, natsgo.ErrPermissionViolation), "the server refused %s a call its grant should hold: %v", who, err)
		default:
			return
		}
	}
}

func TestAListenersStartLeavesAnotherServicesConsumerOfTheRoleLanesAsItIs(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(natsgrant.DispatchListener("example-dispatch", storeWords))})
	admin := testnats.Connect(t, server.AdminURL)
	js, err := jetstream.New(admin)
	require.NoError(t, err)
	ctx := testwait.Context(t)
	_, err = js.CreateStream(ctx, jetstream.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: jetstream.FileStorage, MaxAge: 72 * time.Hour})
	require.NoError(t, err)
	const foreign = "svc-foreign"
	consumer, err := js.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{Durable: foreign, FilterSubject: "notifications.>", AckPolicy: jetstream.AckExplicitPolicy})
	require.NoError(t, err)

	client, err := bus.ConnectOwningStream([]string{server.URL()}, bus.WithName(t.Name()), bus.WithEnvironment(testnats.SeedOnly(seed)))
	if client != nil {
		t.Cleanup(client.Close)
	}
	refusedChange := "$JS.API.CONSUMER.CREATE." + bus.Stream + "." + foreign
	require.ErrorIs(t, err, bus.ErrPublishDenied, "the listener's start against a stream that carries the role lanes")
	require.ErrorContains(t, err, refusedChange)
	violations := func() []string {
		var lines []string
		for line := range strings.SplitSeq(server.Log(), "\n") {
			if strings.Contains(line, "Publish Violation") {
				lines = append(lines, line)
			}
		}
		return lines
	}
	testwait.Until(t, "the server's log line of its refusal of "+refusedChange, func() ([]string, bool) {
		lines := violations()
		for _, line := range lines {
			if strings.Contains(line, `"`+refusedChange+`"`) {
				return lines, true
			}
		}
		return lines, false
	})
	logged := violations()
	require.Len(t, logged, 1, "the server refused the listener's start the change of %s alone", foreign)
	require.Contains(t, logged[0], `"`+refusedChange+`"`)

	info, err := consumer.Info(ctx)
	require.NoError(t, err)
	require.Equal(t, "notifications.>", info.Config.FilterSubject, "the start rewrote %s's filter", foreign)
	stream, err := js.Stream(ctx, bus.Stream)
	require.NoError(t, err)
	require.Equal(t, []string{"notifications.>"}, stream.CachedInfo().Config.Subjects, "the start changed the stream's subjects")
}
