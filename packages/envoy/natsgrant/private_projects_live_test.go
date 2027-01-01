//go:build unix

package natsgrant_test

import (
	"context"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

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

func TestTheAuthServicesAnswersReadAndWriteThePrivateProjectsBucket(t *testing.T) {
	t.Parallel()
	const machine = "private-projects-machine"
	dispatchSeed, dispatchKey := testnats.User(t)
	listenerSeed, listenerKey := testnats.User(t)
	staticDispatchSeed, staticDispatchKey := testnats.User(t)
	staticListenerSeed, staticListenerKey := testnats.User(t)
	dispatch, listener := natsgrant.Dispatch(machine, storeWords), natsgrant.Listener(machine, storeWords)
	dispatch.Publish = append(dispatch.Publish, natsgrant.PrivateProjectsWrite()...)
	listener.Publish = append(listener.Publish, natsgrant.PrivateProjectsRead()...)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: dispatchKey, Grant: streamNamesServerGrant(dispatch)},
		testnats.GrantedUser{Public: listenerKey, Grant: streamNamesServerGrant(listener)},
		testnats.GrantedUser{Public: staticDispatchKey, Grant: streamNamesServerGrant(natsgrant.Dispatch(machine, storeWords))},
		testnats.GrantedUser{Public: staticListenerKey, Grant: streamNamesServerGrant(natsgrant.Listener(machine, storeWords))},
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
	held, err := kv.HeldEntries(ctx, ">")
	require.NoError(t, err, "Dispatch's answer lists the bucket")
	require.Equal(t, []string{"PRIV"}, entryKeys(held.Entries))

	stream, err := adminJS.StreamInfo("KV_" + bus.PrivateProjectsBucket)
	require.NoError(t, err)
	changed := stream.Config
	changed.Description = "writer must not change the topology"
	updateCtx, cancelUpdate := context.WithCancel(ctx)
	_, err = writer.JS().UpdateStream(&changed, natsgo.Context(updateCtx))
	cancelUpdate()
	requireRefused(t, err, "$JS.API.STREAM.UPDATE."+changed.Name, "Dispatch's grant")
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
	held, err = read.HeldEntries(ctx, ">")
	require.NoError(t, err, "a listener's answer lists the bucket")
	require.Equal(t, []string{"PRIV"}, entryKeys(held.Entries))
	entry, err := read.GetFromLeader(ctx, "PRIV")
	require.NoError(t, err, "a listener's answer reads a key from the stream's leader")
	require.Equal(t, "private", string(entry.Value()))
	put := "$KV." + bus.PrivateProjectsBucket + ".PRIV"
	_, err = reader.APIRequester().RequestWithContext(ctx, put, []byte("must not be stored"))
	requireRefused(t, err, put, "the listener's grant")
	entry, err = read.GetFromLeader(ctx, "PRIV")
	require.NoError(t, err)
	require.Equal(t, "private", string(entry.Value()))

	t.Run("the static grants are refused the bucket", func(t *testing.T) {
		staticWriter := privateProjectsClient(t, server.URL(), staticDispatchSeed, "static-dispatch")
		_, err := bus.OpenKeyValue(ctx, staticWriter.Connection(), staticWriter.JS(), bus.PrivateProjectsBucket)
		requireRefused(t, err, info, "natsgrant.Dispatch alone")
		staticReader := privateProjectsClient(t, server.URL(), staticListenerSeed, "static-listener")
		_, err = bus.OpenKeyValue(ctx, staticReader.Connection(), staticReader.JS(), bus.PrivateProjectsBucket)
		requireRefused(t, err, info, "natsgrant.Listener alone")
	})
}

func requireRefused(t *testing.T, err error, subject, who string) {
	t.Helper()
	require.ErrorIs(t, err, bus.ErrPublishDenied, "%s was not refused the bucket", who)
	refused, ok := bus.RefusedPublishSubject(err)
	require.True(t, ok && refused == subject, "%s was refused %q, want %q: %v", who, refused, subject, err)
}

func entryKeys(entries []natsgo.KeyValueEntry) []string {
	keys := make([]string, 0, len(entries))
	for _, entry := range entries {
		keys = append(keys, entry.Key())
	}
	return keys
}
