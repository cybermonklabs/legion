package natsgrant_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/censusstate"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// listenerCensusCalls are the census bucket's calls that Listener and the sets built on it list
// after the read of the stream's consumer names, written out literally: the calls nats.go makes on the bucket
// with the create and the keeper's raise of its stream, and the purge of its stream that the census
// store's marker pass sends. Host, Dispatch, the session's set, Edge and Measure hold none of them.
var listenerCensusCalls = []string{
	"$JS.API.STREAM.INFO.KV_envoy_census",
	"$JS.API.STREAM.CREATE.KV_envoy_census",
	"$JS.API.STREAM.UPDATE.KV_envoy_census",
	"$JS.API.DIRECT.GET.KV_envoy_census.>",
	"$JS.API.STREAM.MSG.GET.KV_envoy_census",
	"$KV.envoy_census.>",
	"$JS.API.CONSUMER.CREATE.KV_envoy_census.>",
	"$JS.API.CONSUMER.DELETE.KV_envoy_census.>",
	"$JS.FC.KV_envoy_census.>",
	"$JS.API.STREAM.PURGE.KV_envoy_census",
}

// censusSubjects are the subjects of every call a client makes on the census bucket, each as one
// literal subject a call sends: its stream's info, create, update and purge, a direct get and a
// stored-message get of its record, the writes of its two records, its watch's consumer create
// and delete, and a flow-control reply.
var censusSubjects = []string{
	"$JS.API.STREAM.INFO.KV_envoy_census",
	"$JS.API.STREAM.CREATE.KV_envoy_census",
	"$JS.API.STREAM.UPDATE.KV_envoy_census",
	"$JS.API.STREAM.PURGE.KV_envoy_census",
	"$JS.API.DIRECT.GET.KV_envoy_census.$KV.envoy_census.census/frontier",
	"$JS.API.STREAM.MSG.GET.KV_envoy_census",
	"$KV.envoy_census.census/frontier",
	"$KV.envoy_census.floor-v1",
	"$JS.API.CONSUMER.CREATE.KV_envoy_census.example.$KV.envoy_census.census/frontier",
	"$JS.API.CONSUMER.DELETE.KV_envoy_census.example",
	"$JS.FC.KV_envoy_census.example.1.2",
}

// measureCensusReads are the census subjects Measure holds already: the stream info of any stream
// ($JS.API.STREAM.INFO.*), the account's JetStream state it reads, which reads no record and
// writes nothing.
var measureCensusReads = []string{"$JS.API.STREAM.INFO.KV_envoy_census"}

// Census is what Listener lists after the read of the stream's consumer names, followed only by the selection
// bucket's calls (KVRecordStore of consumernames.SessionBucket), and nothing else lists it: no other
// set's publish list collides, by nats-server's own rule for two subjects one literal subject could
// match (SubjectsCollide), with a call on the bucket, but Measure's account-wide stream info
// (measureCensusReads), which reads no record and writes nothing.
func TestOnlyTheListenersSetsHoldTheCensusBucket(t *testing.T) {
	t.Parallel()
	require.Equal(t, listenerCensusCalls, natsgrant.Census())
	listener := natsgrant.Listener("example-host-a").Publish
	selection := natsgrant.KVRecordStore(consumernames.SessionBucket)
	require.Equal(t, selection, listener[len(listener)-len(selection):], "Listener's publish list ends with the selection bucket's calls")
	require.Equal(t, listenerCensusCalls, listener[len(listener)-len(selection)-len(listenerCensusCalls):len(listener)-len(selection)], "Listener's publish list holds the census bucket's calls just before the selection bucket's")
	session, err := natsgrant.Session("ses_census")
	require.NoError(t, err)
	for name, grant := range map[string]natsgrant.Permissions{
		"Host":     natsgrant.Host("example-host-a"),
		"Dispatch": natsgrant.Dispatch("example-dispatch"),
		"Session":  session,
		"Edge":     edge(t, "example-hub", "PRIV"),
	} {
		require.Empty(t, collisions(grant, censusSubjects), "%s publishes a subject of the census bucket", name)
	}
	require.Equal(t, []string{"$JS.API.STREAM.INFO.* collides with $JS.API.STREAM.INFO.KV_envoy_census"}, collisions(natsgrant.Measure(), censusSubjects),
		"Measure publishes a subject of the census bucket beside its account-wide stream info")
	for name, grant := range map[string]natsgrant.Permissions{
		"Listener":            natsgrant.Listener("example-host-a"),
		"ListenerHost":        natsgrant.ListenerHost("example-host-a"),
		"WebhookListener":     natsgrant.WebhookListener("example-host-a"),
		"WebhookListenerHost": natsgrant.WebhookListenerHost("example-host-a"),
	} {
		require.Len(t, collisions(grant, censusSubjects), len(censusSubjects), "%s holds every call on the census bucket", name)
	}
}

// censusGrantedConnection connects to uri as the nkey user whose seed is seed, and returns the
// connection and the asynchronous errors the server sends it, a permissions violation among them.
func censusGrantedConnection(t *testing.T, uri, seed string) (*natsgo.Conn, <-chan error) {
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

// On one server enforcing every user's grant as this package builds it, a NATS user holding
// Listener, ListenerHost or WebhookListener opens the census store, creating the bucket for the
// first of them, commits the census record and the floor checkpoint, and sends a purge of the
// bucket's stream filtered to one chunk's subject, with no permissions violation. A user holding
// Host, Dispatch, a session's set, Edge or Measure is refused each call on the bucket, its purge
// and its record writes included, each refusal read as the server's own permissions violation
// naming the subject - but for Measure's account-wide stream info (measureCensusReads) - and its
// census store reads no record.
func TestTheCensusCheckpointGrantAllowsItsStoreButNoSessionWrite(t *testing.T) {
	t.Parallel()
	session, err := natsgrant.Session("ses_census")
	require.NoError(t, err)
	type user struct {
		name  string
		grant natsgrant.Permissions
		seed  string
	}
	allowed := []user{
		{name: "Listener", grant: natsgrant.Listener("example-host-a")},
		{name: "ListenerHost", grant: natsgrant.ListenerHost("example-host-b")},
		{name: "WebhookListener", grant: natsgrant.WebhookListener("example-host-c")},
	}
	refused := []user{
		{name: "Host", grant: natsgrant.Host("example-host-d")},
		{name: "Dispatch", grant: natsgrant.Dispatch("example-dispatch")},
		{name: "Session", grant: session},
		{name: "Edge", grant: edge(t, "example-edge", "PRIV")},
		{name: "Measure", grant: natsgrant.Measure()},
	}
	var static []testnats.StaticUser
	for _, users := range [][]user{allowed, refused} {
		for i := range users {
			seed, public := testnats.User(t)
			users[i].seed = seed
			static = append(static, testnats.StaticUser{NKey: public, Publish: users[i].grant.Publish, Subscribe: users[i].grant.Subscribe})
		}
	}
	_, uri := testnats.StartConfig(t, testnats.GrantedUsersConfig(static...), []string{"-js"}, false)
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))

	for i, u := range allowed {
		conn, errs := censusGrantedConnection(t, uri, u.seed)
		store, err := censusstate.New(conn, censusstate.WithLogger(quiet), censusstate.WithOpenWait(10*time.Second))
		require.NoError(t, err)
		t.Cleanup(store.StopWatch)
		store.Open(testwait.Context(t))
		require.True(t, store.Opened(), "%s's census store did not open the bucket", u.name)
		testwait.Eventually(t, u.name+"'s census store serving the bucket", func() bool {
			_, ok := store.Snapshot()
			return ok
		})
		read, err := store.ReadFrontier(testwait.Context(t))
		require.NoError(t, err, "%s's read of the census record", u.name)
		var commit censusstate.FrontierCommit
		if read.Record == nil {
			commit, err = store.StartBaseline(testwait.Context(t), read, censusstate.Baseline{Stream: "stream-a", Sequence: 1})
		} else {
			commit, err = store.CommitFrontier(testwait.Context(t), read, censusstate.FrontierUpdate{Frontier: read.Record.Frontier + 1, Uncounted: uint64(i)})
		}
		require.NoError(t, err)
		require.True(t, commit.Committed, "%s's commit of the census record = %+v", u.name, commit)
		floor, err := store.ReadFloor(testwait.Context(t))
		require.NoError(t, err, "%s's read of the floor checkpoint", u.name)
		checkpoint, err := store.CommitFloor(testwait.Context(t), floor, censusstate.FloorProposal{Stream: "stream-a", Owner: u.name, State: []byte(`{"totals":1}`)})
		require.NoError(t, err)
		require.True(t, checkpoint.Committed, "%s's commit of the floor checkpoint = %+v", u.name, checkpoint)

		js, err := jetstream.New(conn)
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		stream, err := js.Stream(ctx, "KV_envoy_census")
		require.NoError(t, err, "%s's read of the census bucket's stream", u.name)
		require.NoError(t, stream.Purge(ctx, jetstream.WithPurgeSubject("$KV.envoy_census.=chunk.ABCDEFGHIJKLMNOPQRSTUVWXYZ.0")),
			"%s's purge filtered to one chunk's subject", u.name)
		cancel()
		requireNoViolation(t, conn, errs, u.name)
	}

	for _, u := range refused {
		conn, errs := censusGrantedConnection(t, uri, u.seed)
		for _, subject := range censusSubjects {
			if u.name == "Measure" && slices.Contains(measureCensusReads, subject) {
				continue
			}
			require.NoError(t, conn.Publish(subject, nil))
			require.NoError(t, conn.Flush())
			requirePublishRefused(t, errs, subject)
		}
		opening, _ := censusGrantedConnection(t, uri, u.seed)
		store, err := censusstate.New(opening, censusstate.WithLogger(quiet), censusstate.WithOpenWait(500*time.Millisecond), censusstate.WithServeWait(500*time.Millisecond))
		require.NoError(t, err)
		store.Open(testwait.Context(t))
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, err = store.ReadFrontier(ctx)
		cancel()
		require.Error(t, err, "%s's census store read the census record", u.name)
		store.StopWatch()
	}
}
