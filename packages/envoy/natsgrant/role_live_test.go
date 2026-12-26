//go:build unix

package natsgrant_test

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestRoleGrantsSeparateActualRPCStorageAndSubscriptions(t *testing.T) {
	rpcSeed, rpcKey := testnats.User(t)
	storeSeed, storeKey := testnats.User(t)
	hub := testnats.StartGranted(t,
		testnats.GrantedUser{Public: rpcKey, Grant: streamNamesServerGrant(natsgrant.RoleRPC())},
		testnats.GrantedUser{Public: storeKey, Grant: streamNamesServerGrant(natsgrant.RoleStorage())},
	)
	admin := testnats.Connect(t, hub.AdminURL)
	t.Cleanup(admin.Close)
	adminJS, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = adminJS.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: "envoy_role_leases", Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	rpc, rpcErrors := streamNamesConnection(t, hub.URL(), rpcSeed, "role-rpc", natsgo.CustomInboxPrefix(natsgrant.RoleRPCInbox))
	storage, storageErrors := streamNamesConnection(t, hub.URL(), storeSeed, "role-storage", natsgo.CustomInboxPrefix(natsgrant.RoleStorageInbox))
	service, err := micro.AddService(rpc, micro.Config{Name: native.RoleServiceName, Version: "1.0.0"})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, service.Stop()) })
	const read = "envoy.roles.v1.read.dispatch.dispatch-a"
	require.NoError(t, service.AddEndpoint("read", micro.HandlerFunc(func(request micro.Request) {
		require.NoError(t, request.Respond([]byte("read-answer")))
	}), micro.WithEndpointSubject(read)))
	require.NoError(t, rpc.FlushWithContext(testnats.Context(t)))
	caller, err := natsgo.Connect(hub.AdminURL, natsgo.CustomInboxPrefix("_INBOX_envoy.dispatch.dispatch-a"))
	require.NoError(t, err)
	t.Cleanup(caller.Close)
	answer, err := caller.RequestWithContext(testnats.Context(t), read, nil)
	require.NoError(t, err)
	require.Equal(t, "read-answer", string(answer.Data))
	for _, subject := range []string{"$SRV.PING.envoy-roles", "$SRV.INFO.envoy-roles", "$SRV.STATS.envoy-roles"} {
		answer, err := caller.RequestWithContext(testnats.Context(t), subject, nil)
		require.NoError(t, err, subject)
		require.NotEmpty(t, answer.Data)
	}
	storeJS, err := storage.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = storeJS.Publish("$KV.envoy_role_leases.probe", []byte("stored"), natsgo.Context(testnats.Context(t)))
	require.NoError(t, err)
	stored, err := adminJS.GetLastMsg("KV_envoy_role_leases", "$KV.envoy_role_leases.probe")
	require.NoError(t, err)
	require.Equal(t, "stored", string(stored.Data))
	for _, subject := range []string{"$KV.envoy_role_leases.probe", "$JS.API.STREAM.INFO.KV_envoy_role_leases", "notifications.envoy.mailbox.role.INFRA.worker", "envoy.roles.v1.execute", "_INBOX_envoy.role-storage.service.reply", "_INBOX_envoy.listener.listener-a.roleleases.reply"} {
		intakePublishRefused(t, rpc, rpcErrors, subject, nil)
	}
	for _, subject := range []string{"$KV.envoy_role_leases.accounts.moved", "$KV.envoy_role_leases.hold.barrier", "$KV.envoy_role_leases.dropped.rebuilt.1", "$KV.envoy_role_leases.dropped.stream", "_INBOX_envoy.dispatch.dispatch-a.reply", "$JS.API.STREAM.CREATE.KV_envoy_role_leases"} {
		intakePublishRefused(t, storage, storageErrors, subject, nil)
	}
	requireSubscribeRefused(t, "storage", storage, storageErrors, "envoy.roles.v1.read.dispatch.dispatch-b", admin)
	requireSubscribeRefused(t, "rpc", rpc, rpcErrors, "_R_.probe", admin)
}
