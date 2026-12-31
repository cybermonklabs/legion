//go:build unix

package natsgrant_test

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

func TestDispatchAloneReadsAndWritesTheAccessList(t *testing.T) {
	t.Parallel()
	const machine = "access-list"
	edge, err := natsgrant.Edge(machine, []string{"PRIV"})
	require.NoError(t, err)
	session, err := natsgrant.Session("access-list-session")
	require.NoError(t, err)
	others := []struct {
		name  string
		grant natsgrant.Permissions
		seed  string
	}{
		{name: "listener", grant: natsgrant.Listener(machine, storeWords)},
		{name: "webhook listener", grant: natsgrant.WebhookListener(machine, storeWords)},
		{name: "host", grant: natsgrant.Host(machine)},
		{name: "edge", grant: edge},
		{name: "session", grant: session},
	}
	seed, public := testnats.User(t)
	users := []testnats.GrantedUser{{Public: public, Grant: streamNamesServerGrant(natsgrant.Dispatch(machine, storeWords))}}
	for i := range others {
		other, public := testnats.User(t)
		others[i].seed = other
		users = append(users, testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(others[i].grant)})
	}
	server := testnats.StartGranted(t, users...)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&natsgo.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	client, err := bus.Connect([]string{server.URL()}, bus.WithName("dispatch"), bus.WithEnvironment(testnats.SeedOnly(seed)),
		bus.WithInboxPrefix(natsgrant.DispatchReplyPrefix(machine)))
	require.NoError(t, err)
	t.Cleanup(client.Close)
	ctx := testnats.Context(t)
	_, err = bus.ReadAccessList(ctx, client)
	require.True(t, bus.BucketMissing(err), "a read without the bucket: %v", err)
	for _, store := range topology.Declared() {
		if store.Bucket != nil && store.Bucket.Bucket == bus.AccessListBucket {
			config := store.Config()
			config.Replicas, config.Storage = 1, natsgo.MemoryStorage
			_, err = js.AddStream(&config)
			require.NoError(t, err)
		}
	}

	entry, err := bus.ReadAccessList(ctx, client)
	require.NoError(t, err)
	require.Equal(t, bus.LeaderEntry{Kind: bus.LeaderAbsent}, entry)
	require.NoError(t, bus.WriteAccessList(ctx, client, []byte("first"), 0))
	entry, err = bus.ReadAccessList(ctx, client)
	require.NoError(t, err)
	require.Equal(t, bus.LeaderPut, entry.Kind)
	require.Equal(t, "first", string(entry.Value))
	require.NoError(t, bus.WriteAccessList(ctx, client, []byte("second"), entry.Revision))
	err = bus.WriteAccessList(ctx, client, []byte("third"), entry.Revision)
	require.True(t, bus.IsCASConflict(err), "a write over a list that was replaced: %v", err)
	for _, subject := range []string{
		"$KV.envoy_access_list.other", "$JS.API.STREAM.CREATE.KV_envoy_access_list", "$JS.API.STREAM.UPDATE.KV_envoy_access_list",
		"$JS.API.STREAM.DELETE.KV_envoy_access_list", "$JS.API.STREAM.PURGE.KV_envoy_access_list", "$JS.API.DIRECT.GET.KV_envoy_access_list",
		"$JS.API.CONSUMER.CREATE.KV_envoy_access_list",
	} {
		_, err := client.APIRequester().RequestWithContext(ctx, subject, nil)
		requireRefused(t, err, subject, "Dispatch beyond its three calls")
	}

	for _, other := range others {
		t.Run(other.name, func(t *testing.T) {
			intruder, refusals := streamNamesConnection(t, server.URL(), other.seed, other.name)
			for _, subject := range []string{"$JS.API.STREAM.MSG.GET.KV_envoy_access_list", "$JS.API.DIRECT.GET.KV_envoy_access_list", "$KV.envoy_access_list.list"} {
				require.NoError(t, intruder.Publish(subject, []byte(`{"last_by_subj":"$KV.envoy_access_list.list"}`)))
				require.NoError(t, intruder.Flush())
				denied := testwait.Receive(t, "the refused call", refusals)
				require.ErrorContains(t, denied, "Permissions Violation")
				require.ErrorContains(t, denied, subject)
			}
		})
	}
}
