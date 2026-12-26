//go:build unix

package natsgrant_test

import (
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestRoleTurnFamiliesEnforceActualIssuedGrants(t *testing.T) {
	var users []testnats.GrantedUser
	seeds := map[string]string{}
	for _, builder := range natsgrant.Builders() {
		seed, public := testnats.User(t)
		seeds[builder.Name] = seed
		users = append(users, testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(builder.Grant)})
	}
	hub := testnats.StartGranted(t, users...)
	admin := testnats.Connect(t, hub.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: "TURN_FAMILIES", Subjects: []string{"notifications.envoy.kept.>"}, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	for _, name := range []string{"Host", "Dispatch", "Edge", "Daemon", "Session", "kind:role-service-rpc", "kind:role-service-storage"} {
		conn, errs := streamNamesConnection(t, hub.URL(), seeds[name], name)
		intakePublishRefused(t, conn, errs, "notifications.envoy.kept.binding.digest", nil)
		if name != "Dispatch" && name != "kind:role-service-storage" {
			intakePublishRefused(t, conn, errs, "notifications.envoy.kept.fence.worker", nil)
		}
	}
	for _, name := range []string{"Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost", "Dispatch", "kind:role-service-storage"} {
		options := []nats.Option{}
		if name == "kind:role-service-storage" {
			options = append(options, nats.CustomInboxPrefix(natsgrant.RoleStorageInbox))
		}
		conn, _ := streamNamesConnection(t, hub.URL(), seeds[name], name, options...)
		client, err := conn.JetStream(testnats.MaxWait(t))
		require.NoError(t, err)
		_, err = client.Publish("notifications.envoy.kept.fence.worker", []byte(name), nats.Context(testnats.Context(t)))
		require.NoError(t, err, name)
		if name != "Dispatch" && name != "kind:role-service-storage" {
			_, err = client.Publish("notifications.envoy.kept.binding.digest", []byte(name), nats.Context(testnats.Context(t)))
			require.NoError(t, err, name)
		}
	}
	last, err := js.GetLastMsg("TURN_FAMILIES", "notifications.envoy.kept.fence.worker")
	require.NoError(t, err)
	require.Equal(t, "kind:role-service-storage", string(last.Data))
	last, err = js.GetLastMsg("TURN_FAMILIES", "notifications.envoy.kept.binding.digest")
	require.NoError(t, err)
	require.Equal(t, "WebhookListenerHost", string(last.Data))
}
