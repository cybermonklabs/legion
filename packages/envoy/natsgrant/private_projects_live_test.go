//go:build unix

package natsgrant_test

import (
	"context"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnkeys"
)

// privateProjectsClient is a bus client of uri connected as the nkey user seed signs for, closed
// when t ends: the client whose record of the server's refusals names a refused request at once.
func privateProjectsClient(t *testing.T, uri, seed, name string) *bus.Client {
	t.Helper()
	client, err := bus.Connect([]string{uri}, bus.WithName(name), bus.WithEnvironment(func(key string) (string, bool) {
		if key == bus.NkeySeedEnvVar {
			return seed, true
		}
		return "", false
	}))
	require.NoError(t, err, "connect as %s", name)
	t.Cleanup(client.Close)
	return client
}

// On a real server, Dispatch's granted user binds the provisioned bucket, puts, deletes and lists
// keys, while a listener reads them but cannot write. Static grants cannot open the bucket.
func TestTheAuthServicesAnswersReadAndWriteThePrivateProjectsBucket(t *testing.T) {
	t.Parallel()
	const machine = "private-projects-machine"
	dispatchSeed, dispatchKey := testnkeys.User(t)
	listenerSeed, listenerKey := testnkeys.User(t)
	staticDispatchSeed, staticDispatchKey := testnkeys.User(t)
	staticListenerSeed, staticListenerKey := testnkeys.User(t)
	dispatch, listener := natsgrant.Dispatch(machine), natsgrant.Listener(machine)
	dispatch.Publish = append(dispatch.Publish, natsgrant.PrivateProjectsWrite()...)
	listener.Publish = append(listener.Publish, natsgrant.PrivateProjectsRead()...)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: dispatchKey, Grant: streamNamesServerGrant(dispatch)},
		testnats.GrantedUser{Public: listenerKey, Grant: streamNamesServerGrant(listener)},
		testnats.GrantedUser{Public: staticDispatchKey, Grant: streamNamesServerGrant(natsgrant.Dispatch(machine))},
		testnats.GrantedUser{Public: staticListenerKey, Grant: streamNamesServerGrant(natsgrant.Listener(machine))},
	)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	adminJS, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = adminJS.AddStream(&natsgo.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: natsgo.MemoryStorage})
	require.NoError(t, err, "the notification stream every bus client reads at connect")
	require.NoError(t, bustest.ProvisionPrivateProjects(adminJS, 1))
	ctx := testnats.Context(t)
	info := "$JS.API.STREAM.INFO.KV_" + bus.PrivateProjectsBucket

	writer := privateProjectsClient(t, server.URL(), dispatchSeed, "dispatch")
	kv, err := bus.OpenKeyValue(ctx, writer.Connection(), writer.JS(), bus.PrivateProjectsBucket)
	require.NoError(t, err, "Dispatch's answer opens the provisioned bucket")
	_, err = kv.PutWithin(ctx, "PRIV", []byte("private"))
	require.NoError(t, err, "Dispatch's answer puts a key")
	gone, err := kv.PutWithin(ctx, "GONE", []byte("private"))
	require.NoError(t, err, "Dispatch's answer puts a second key")
	require.NoError(t, kv.DeleteWithin(ctx, "GONE", jetstream.LastRevision(gone)), "Dispatch's answer deletes a key at its revision")
	_, held, err := kv.HeldEntries(ctx, ">")
	require.NoError(t, err, "Dispatch's answer lists the bucket")
	require.Equal(t, []string{"PRIV"}, entryKeys(held))

	// The same live grant that wrote keys must not change the provisioner's stream.
	stream, err := adminJS.StreamInfo("KV_" + bus.PrivateProjectsBucket)
	require.NoError(t, err)
	changed := stream.Config
	changed.Description = "writer must not change the topology"
	_, err = writer.JS().UpdateStream(&changed, natsgo.MaxWait(2*time.Second))
	require.Error(t, err, "Dispatch's grant allowed a stream update")
	unchanged, err := adminJS.StreamInfo(changed.Name)
	require.NoError(t, err)
	require.NotEqual(t, changed.Description, unchanged.Config.Description)
	_, err = adminJS.UpdateStream(&changed)
	require.NoError(t, err, "control: the administrator can make the same update")

	reader := privateProjectsClient(t, server.URL(), listenerSeed, "listener")
	read, err := bus.OpenKeyValue(ctx, reader.Connection(), reader.JS(), bus.PrivateProjectsBucket)
	require.NoError(t, err, "a listener's answer opens the bucket")
	state, err := read.ReadStreamState(ctx)
	require.NoError(t, err, "a listener's answer reads the bucket's stream")
	require.NotZero(t, state.LastSeq)
	_, held, err = read.HeldEntries(ctx, ">")
	require.NoError(t, err, "a listener's answer lists the bucket")
	require.Equal(t, []string{"PRIV"}, entryKeys(held))
	entry, err := read.GetFromLeader(ctx, "PRIV")
	require.NoError(t, err, "a listener's answer reads a key from the stream's leader")
	require.Equal(t, "private", string(entry.Value()))
	// A refused write waits out its context for a stream that takes it, so this one has a short one.
	putCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, err = read.PutWithin(putCtx, "PRIV", []byte("private"))
	require.ErrorIs(t, err, bus.ErrPublishDenied, "a listener's answer writes the bucket")

	t.Run("the static grants are refused the bucket", func(t *testing.T) {
		staticWriter := privateProjectsClient(t, server.URL(), staticDispatchSeed, "static-dispatch")
		_, err := bus.OpenKeyValue(ctx, staticWriter.Connection(), staticWriter.JS(), bus.PrivateProjectsBucket)
		requireRefused(t, err, info, "natsgrant.Dispatch alone")
		staticReader := privateProjectsClient(t, server.URL(), staticListenerSeed, "static-listener")
		_, err = bus.OpenKeyValue(ctx, staticReader.Connection(), staticReader.JS(), bus.PrivateProjectsBucket)
		requireRefused(t, err, info, "natsgrant.Listener alone")
	})
}

// requireRefused fails t unless err is the server's refusal of a publish to subject.
func requireRefused(t *testing.T, err error, subject, who string) {
	t.Helper()
	require.ErrorIs(t, err, bus.ErrPublishDenied, "%s was not refused the bucket", who)
	refused, ok := bus.RefusedPublishSubject(err)
	require.True(t, ok && refused == subject, "%s was refused %q, want %q: %v", who, refused, subject, err)
}

// entryKeys are the keys of entries, in their order.
func entryKeys(entries []natsgo.KeyValueEntry) []string {
	keys := make([]string, 0, len(entries))
	for _, entry := range entries {
		keys = append(keys, entry.Key())
	}
	return keys
}
