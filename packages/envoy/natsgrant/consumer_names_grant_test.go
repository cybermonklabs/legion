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

// migrationNamesRead is the read of a page of the notification stream's consumer names
// (bus.StreamConsumerNamesSubject) that a start's migration of the role lanes off a stream that
// still carries them lists the stream's consumers with, written out literally. Listener lists it
// after the session consumers' calls, Dispatch at the end of its publish list.
const migrationNamesRead = "$JS.API.CONSUMER.NAMES.ENVOY_NOTIFICATIONS"

// grantedUser is a NATS user of a test server: the name a test gives it, its grant, and its seed.
type grantedUser struct {
	name  string
	grant natsgrant.Permissions
	seed  string
}

// startGrantedServer starts a server with JetStream that holds each of users to its grant, as a
// hub renders a static user, beside an admin user that may do anything, gives each user its seed,
// and returns the server, its URL and the admin's connection.
func startGrantedServer(t *testing.T, users ...[]grantedUser) (*testnats.Server, string, *natsgo.Conn) {
	t.Helper()
	adminSeed, adminPublic := testnats.User(t)
	static := []testnats.StaticUser{{NKey: adminPublic, Publish: []string{">"}, Subscribe: []string{">"}}}
	for _, list := range users {
		for i := range list {
			seed, public := testnats.User(t)
			list[i].seed = seed
			static = append(static, testnats.StaticUser{NKey: public, Publish: list[i].grant.Publish, Subscribe: list[i].grant.Subscribe})
		}
	}
	server, uri := testnats.StartConfig(t, testnats.GrantedUsersConfig(static...), []string{"-js"}, false)
	admin, _ := namesGrantedConnection(t, uri, adminSeed)
	return server, uri, admin
}

// namesGrantedConnection connects to uri as the nkey user whose seed is seed, and returns the
// connection and the asynchronous errors the server sends it, a permissions violation among them.
func namesGrantedConnection(t *testing.T, uri, seed string) (*natsgo.Conn, <-chan error) {
	t.Helper()
	errs := make(chan error, 256)
	conn, err := testnats.ConnectSeed(t, uri, seed, natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
		select {
		case errs <- err:
		default:
		}
	}))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn, errs
}

// requirePublishRefused waits for the server's permissions violation of a publish to subject among
// errs, the refusal itself and not a timeout.
func requirePublishRefused(t *testing.T, errs <-chan error, subject string) {
	t.Helper()
	want := `Publish to "` + subject + `"`
	for {
		err := testwait.Receive(t, "the server's permissions violation naming "+want, errs)
		if errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), want) {
			return
		}
		t.Logf("another asynchronous error: %v", err)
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

// The exact read of a page of the notification stream's consumer names is in Listener's and
// Dispatch's grants, the users of the listeners whose starts own the stream and migrate it (the
// listener beside envoy-dispatch connects as Dispatch's user), and so in ListenerHost and
// WebhookListener, which are built on Listener, and in no other set: Host, which a host's sessions
// share, a session's set and Edge, which takes it out of Listener's. On one server enforcing each
// grant as this package builds it, a user holding Listener, ListenerHost, WebhookListener or
// Dispatch reads a page of the stream's names, which names the stream's consumer, with no
// permissions violation, and is refused the names of another stream, so its read is the one
// stream's; a user holding Host, a session's set or Edge is refused the read of the stream's names,
// each refusal the server's own permissions violation naming the subject.
func TestTheMigrationNamesGrantIsLimitedToItsOwningServices(t *testing.T) {
	t.Parallel()
	require.Equal(t, migrationNamesRead, bus.StreamConsumerNamesSubject)
	session, err := natsgrant.Session("ses_names")
	require.NoError(t, err)
	allowed := []grantedUser{
		{name: "Listener", grant: natsgrant.Listener("example-host-a")},
		{name: "ListenerHost", grant: natsgrant.ListenerHost("example-host-b")},
		{name: "WebhookListener", grant: natsgrant.WebhookListener("example-host-c")},
		{name: "Dispatch", grant: natsgrant.Dispatch("example-dispatch")},
	}
	refused := []grantedUser{
		{name: "Host", grant: natsgrant.Host("example-host-d")},
		{name: "Session", grant: session},
		{name: "Edge", grant: edge(t, "example-edge", "PRIV")},
	}
	_, uri, admin := startGrantedServer(t, allowed, refused)
	js, err := jetstream.New(admin)
	require.NoError(t, err)
	ctx := testwait.Context(t)
	_, err = js.CreateStream(ctx, jetstream.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: jetstream.MemoryStorage})
	require.NoError(t, err)
	_, err = js.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{Durable: "svc-listed", AckPolicy: jetstream.AckExplicitPolicy})
	require.NoError(t, err)
	const otherNames = "$JS.API.CONSUMER.NAMES.OTHER_STREAM"

	for _, u := range allowed {
		conn, errs := namesGrantedConnection(t, uri, u.seed)
		answer := requestUnrefused(t, ctx, conn, errs, migrationNamesRead, []byte(`{"offset":0}`), u.name)
		require.JSONEq(t, `{"type":"io.nats.jetstream.api.v1.consumer_names_response","total":1,"offset":0,"limit":1024,"consumers":["svc-listed"]}`, string(answer.Data),
			"%s's page of the stream's consumer names", u.name)
		requireNoViolation(t, conn, errs, u.name)
		require.NoError(t, conn.Publish(otherNames, nil))
		require.NoError(t, conn.Flush())
		requirePublishRefused(t, errs, otherNames)
	}
	for _, u := range refused {
		conn, errs := namesGrantedConnection(t, uri, u.seed)
		require.NoError(t, conn.Publish(migrationNamesRead, nil))
		require.NoError(t, conn.Flush())
		requirePublishRefused(t, errs, migrationNamesRead)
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

// Under the Dispatch grant, which reads the stream's consumer names and still reads no consumer but
// Dispatch's durables and its listener's, the owning start of the listener beside envoy-dispatch
// against a stream an older listener made, whose one subject still takes the role lanes, lists the
// stream's consumers and returns the refusal of the info of another service's consumer it listed to
// its caller, naming that consumer, rather than reading a list it may not take as one with no
// consumer. The server refused that read alone, the read of the names among the ones it allowed,
// and the start rewrote no filter and moved no lane.
func TestAStartUnderTheDispatchGrantListsTheNamesAndReturnsTheRefusalOfAnotherServicesConsumer(t *testing.T) {
	t.Parallel()
	dispatch := []grantedUser{{name: "Dispatch", grant: natsgrant.Dispatch("example-dispatch")}}
	server, uri, admin := startGrantedServer(t, dispatch)
	js, err := jetstream.New(admin)
	require.NoError(t, err)
	ctx := testwait.Context(t)
	_, err = js.CreateStream(ctx, jetstream.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: jetstream.FileStorage, MaxAge: 72 * time.Hour})
	require.NoError(t, err)
	const foreign = "svc-foreign"
	consumer, err := js.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{Durable: foreign, FilterSubject: "notifications.>", AckPolicy: jetstream.AckExplicitPolicy})
	require.NoError(t, err)

	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithName(t.Name()), bus.WithEnvironment(testnats.SeedOnly(dispatch[0].seed)))
	if client != nil {
		t.Cleanup(client.Close)
	}
	refusedInfo := "$JS.API.CONSUMER.INFO." + bus.Stream + "." + foreign
	require.ErrorIs(t, err, bus.ErrPublishDenied, "the Dispatch-user listener's start against a stream that carries the role lanes")
	require.ErrorContains(t, err, refusedInfo)
	require.Equal(t, []testnats.PermissionViolation{{Subject: refusedInfo, Class: testnats.APIViolation}}, server.PermissionViolations(),
		"the server refused the Dispatch-user listener's start the read of %s alone", foreign)

	info, err := consumer.Info(ctx)
	require.NoError(t, err)
	require.Equal(t, "notifications.>", info.Config.FilterSubject, "the start rewrote %s's filter", foreign)
	stream, err := js.Stream(ctx, bus.Stream)
	require.NoError(t, err)
	require.Equal(t, []string{"notifications.>"}, stream.CachedInfo().Config.Subjects, "the start changed the stream's subjects")
}
