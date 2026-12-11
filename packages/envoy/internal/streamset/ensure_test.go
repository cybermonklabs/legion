package streamset_test

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

// ensureHub is a test's own account of the shared server: an admin connection, its JetStream
// context, and a subscription to every stream create and update the account is sent, which a test
// reads with sent.
type ensureHub struct {
	conn   *nats.Conn
	js     nats.JetStreamContext
	writes *nats.Subscription
}

func startEnsureHub(t *testing.T) *ensureHub {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	writes, err := conn.SubscribeSync("$JS.API.STREAM.*.*")
	require.NoError(t, err)
	t.Cleanup(func() { _ = writes.Unsubscribe() })
	return &ensureHub{conn: conn, js: js, writes: writes}
}

// sent are the creates and updates of stream the account was sent since the last call, each by
// its action, CREATE or UPDATE, with the configuration it carried, read as nats-server reads it.
func (h *ensureHub) sent(t *testing.T, stream string) map[string][]map[string]json.RawMessage {
	t.Helper()
	require.NoError(t, h.conn.FlushWithContext(testnats.Context(t)))
	sent := map[string][]map[string]json.RawMessage{}
	for {
		msg, err := h.writes.NextMsg(0)
		if err != nil {
			return sent
		}
		for _, action := range []string{"CREATE", "UPDATE"} {
			if msg.Subject != "$JS.API.STREAM."+action+"."+stream {
				continue
			}
			var config map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(msg.Data, &config), "the %s of %s", action, stream)
			sent[action] = append(sent[action], config)
		}
	}
}

// info is stream's info as the server answers it, read whole (streamset.Info).
func (h *ensureHub) info(t *testing.T, stream string) streamset.Info {
	t.Helper()
	reply, err := h.conn.RequestWithContext(testnats.Context(t), "$JS.API.STREAM.INFO."+stream, nil)
	require.NoError(t, err)
	var info streamset.Info
	require.NoError(t, json.Unmarshal(reply.Data, &info), "the info of %s: %s", stream, reply.Data)
	require.Equal(t, stream, info.Config.Name, "the info of %s: %s", stream, reply.Data)
	return info
}

// update has the admin send config as the update of its stream, and fails t on any error the
// server answers.
func (h *ensureHub) update(t *testing.T, config topology.WireConfig) {
	t.Helper()
	body, err := json.Marshal(config)
	require.NoError(t, err)
	reply, err := h.conn.RequestWithContext(testnats.Context(t), "$JS.API.STREAM.UPDATE."+config.Name, body)
	require.NoError(t, err)
	var answer struct {
		Error json.RawMessage `json:"error"`
	}
	require.NoError(t, json.Unmarshal(reply.Data, &answer))
	require.Nil(t, answer.Error, "the update of %s", config.Name)
}

// notificationStream is the declared notification stream at one copy, under a deployment byte
// limit (Settings.StreamMaxBytes) the shared test server has room for.
func notificationStream(t *testing.T) streamset.Stream {
	t.Helper()
	stream, ok := streamset.Find(streamset.Declared(streamset.Settings{Replicas: 1, StreamMaxBytes: 1 << 20}), bus.Stream)
	require.True(t, ok, "the declared set holds no %s", bus.Stream)
	return stream
}

// The operator's update adds to an existing notification stream each subject its row declares that
// the stream lacks, after the subjects the stream carries, and removes none: a subject the build
// does not compile stays, and so does the stream's id (bus.StreamIDMetadataKey). Control: a stream
// that already carries every declared subject, and is otherwise as declared, is sent no update.
func TestStreamsUpdateAddsADeclaredSubjectAndKeepsTheStreamID(t *testing.T) {
	t.Parallel()
	stream := notificationStream(t)
	declared := stream.Config.Subjects
	require.NotEmpty(t, declared)
	missing := declared[len(declared)-1]
	const foreign = "envoy.foreign.subject"

	h := startEnsureHub(t)
	deployed := stream.Config
	deployed.Subjects = append(slices.Clone(declared[:len(declared)-1]), foreign)
	deployed.Metadata = map[string]string{bus.StreamIDMetadataKey: "deployed-id"}
	_, err := h.js.AddStream(&deployed)
	require.NoError(t, err)
	h.sent(t, bus.Stream)
	require.NoError(t, streamset.Ensure(testwait.Context(t), h.conn, h.js, stream))
	sent := h.sent(t, bus.Stream)
	require.Empty(t, sent["CREATE"], "the update made a stream the server holds")
	require.Len(t, sent["UPDATE"], 1, "the update sent %d updates, want one", len(sent["UPDATE"]))
	made := h.info(t, bus.Stream).Config
	require.Equal(t, append(slices.Clone(deployed.Subjects), missing), made.Subjects,
		"the stream's subjects, want the deployed ones, then %s", missing)
	require.Equal(t, "deployed-id", made.Metadata[bus.StreamIDMetadataKey], "the update changed the stream's id")

	complete := made
	complete.Subjects = append(slices.Clone(declared), foreign)
	_, err = h.js.UpdateStream(&complete)
	require.NoError(t, err)
	h.sent(t, bus.Stream)
	require.NoError(t, streamset.Ensure(testwait.Context(t), h.conn, h.js, stream))
	require.Empty(t, h.sent(t, bus.Stream)["UPDATE"], "a stream that carries every declared subject was sent an update")
}

// The operator's update makes a missing notification stream with its row's configuration and a
// fresh stream id (bus.StreamIDMetadataKey), keeping every metadata key the row declares, its
// topology stamps among them.
func TestStreamsUpdateMakesTheNotificationStreamWithAStreamID(t *testing.T) {
	t.Parallel()
	stream := notificationStream(t)
	h := startEnsureHub(t)
	require.NoError(t, streamset.Ensure(testwait.Context(t), h.conn, h.js, stream))
	require.Len(t, h.sent(t, bus.Stream)["CREATE"], 1, "the update made the stream other than once")
	made := h.info(t, bus.Stream).Config
	require.NotEmpty(t, made.Metadata[bus.StreamIDMetadataKey], "the stream was made with no id")
	for key, value := range stream.Config.Metadata {
		require.Equal(t, value, made.Metadata[key], "the stream was made without the row's %s", key)
	}
	require.Equal(t, stream.Config.Subjects, made.Subjects)
	require.Empty(t, stream.Config.Metadata[bus.StreamIDMetadataKey], "the make wrote its id into the declared row")
}

// A stream row and a bucket row that take atomic batch publishes (topology.Store.AllowAtomic), test
// profiles and not rows of the table, are made with allow_atomic, the bucket by one create of its
// stream configuration that carries it, never by nats.go's bucket create, which cannot send it. A
// raise of each, after an admin halved its byte limit and kept the flag, keeps it; and one after an
// admin's legacy update turned it off, nats.go's StreamConfig lacking it, turns it on again.
// Control: the same rows with the flag unset are made without it.
func TestEnsureMakesAndRaisesARowThatTakesAtomicPublishes(t *testing.T) {
	t.Parallel()
	rows := []topology.Store{
		{Stream: &nats.StreamConfig{Name: "ATOMIC_PROFILE", Subjects: []string{"atomic.profile.>"}, Storage: nats.FileStorage, MaxBytes: 1 << 20}},
		{Bucket: &nats.KeyValueConfig{Bucket: "atomic_profile", Storage: nats.FileStorage, MaxBytes: 1 << 20}},
	}
	for _, atomic := range []bool{true, false} {
		t.Run(fmt.Sprintf("allow_atomic %t", atomic), func(t *testing.T) {
			t.Parallel()
			h := startEnsureHub(t)
			for _, row := range rows {
				row.AllowAtomic = atomic
				stream := streamset.Row(row, streamset.Settings{})
				require.Equal(t, atomic, stream.AllowAtomicPublish, "the declared %s", stream.Name)
				require.NoError(t, streamset.Ensure(testwait.Context(t), h.conn, h.js, stream))
				made := h.info(t, stream.Name)
				require.Equal(t, atomic, made.AllowAtomicPublish, "%s as made", stream.Name)
				if !atomic {
					continue
				}
				creates := h.sent(t, stream.Name)["CREATE"]
				require.Len(t, creates, 1, "%s was made other than by one create", stream.Name)
				require.JSONEq(t, "true", string(creates[0]["allow_atomic"]), "the create of %s", stream.Name)

				halved := made.Config
				halved.MaxBytes /= 2
				h.update(t, topology.WireConfig{StreamConfig: halved, AllowAtomicPublish: true})
				require.True(t, h.info(t, stream.Name).AllowAtomicPublish, "the admin's halving of %s turned allow_atomic off", stream.Name)
				require.NoError(t, streamset.Ensure(testwait.Context(t), h.conn, h.js, stream))
				raised := h.info(t, stream.Name)
				require.Equal(t, stream.Config.MaxBytes, raised.Config.MaxBytes, "%s's byte limit after the raise", stream.Name)
				require.True(t, raised.AllowAtomicPublish, "the raise of %s turned allow_atomic off", stream.Name)

				legacy := raised.Config
				_, err := h.js.UpdateStream(&legacy)
				require.NoError(t, err)
				require.False(t, h.info(t, stream.Name).AllowAtomicPublish, "the admin's legacy update of %s kept allow_atomic", stream.Name)
				require.NoError(t, streamset.Ensure(testwait.Context(t), h.conn, h.js, stream))
				require.True(t, h.info(t, stream.Name).AllowAtomicPublish, "the raise of %s left allow_atomic off", stream.Name)
			}
		})
	}
}

// A no-rollup bucket test profile is made by one create of its rendered stream, not by
// CreateKeyValue, which would enable roll-ups. A second ensure sends nothing; a raise keeps
// roll-ups disabled. A deployed bucket allowing roll-ups still reports that mismatch as a stop.
func TestEnsureMakesABucketThatRefusesRollups(t *testing.T) {
	t.Parallel()
	h := startEnsureHub(t)
	store := topology.Store{
		Bucket:   &nats.KeyValueConfig{Bucket: "no_rollup_profile", Storage: nats.FileStorage, MaxBytes: 1 << 20},
		NoRollup: true,
	}
	row := streamset.Row(store, streamset.Settings{})
	require.NoError(t, streamset.Ensure(testwait.Context(t), h.conn, h.js, row))
	made := h.info(t, row.Name)
	require.False(t, made.Config.AllowRollup, "Ensure enabled allow_rollup_hdrs")
	sent := h.sent(t, row.Name)
	require.Len(t, sent["CREATE"], 1, "the bucket was made other than by one create")
	require.Empty(t, sent["UPDATE"], "the create needed an update to turn roll-ups off")
	require.NoError(t, streamset.Ensure(testwait.Context(t), h.conn, h.js, row))
	require.Empty(t, h.sent(t, row.Name), "a second ensure sent a create or update")

	halved := made.Config
	halved.MaxBytes /= 2
	h.update(t, made.UpdateConfig(halved))
	require.NoError(t, streamset.Ensure(testwait.Context(t), h.conn, h.js, row))
	raised := h.info(t, row.Name)
	require.Equal(t, row.Config.MaxBytes, raised.Config.MaxBytes)
	require.False(t, raised.Config.AllowRollup, "the raise enabled allow_rollup_hdrs")

	wrong := raised
	wrong.Config.AllowRollup = true
	drift := streamset.Drift(row, wrong)
	require.Len(t, drift, 1)
	require.Equal(t, "allow_rollup_hdrs", drift[0].Setting)
	require.False(t, drift[0].Raise, "roll-up drift must remain a stop")
}
