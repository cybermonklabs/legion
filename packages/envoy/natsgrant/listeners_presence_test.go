//go:build unix

package natsgrant_test

import (
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestOnlyListenersWriteTheirSharedPresenceKey(t *testing.T) {
	t.Parallel()
	session, err := natsgrant.Session("ses_presence")
	require.NoError(t, err)
	for _, row := range []struct {
		name   string
		grant  natsgrant.Permissions
		writes bool
	}{
		{"listener", natsgrant.Listener("hub"), true},
		{"webhook-listener", natsgrant.WebhookListener("hub"), true},
		{"edge-listener", edge(t, "edge", "PRIV"), true},
		{"shared-host", natsgrant.Host("host"), false},
		{"session", session, false},
		{"old-shared-login", natsgrant.SessionPattern(), false},
		{"dispatch", natsgrant.Dispatch("dispatch"), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed, public := testnats.User(t)
			server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(row.grant)})
			admin := testnats.Connect(t, server.AdminURL)
			t.Cleanup(admin.Close)
			received, err := admin.SubscribeSync("$KV.envoy_presence.*")
			require.NoError(t, err)
			require.NoError(t, admin.FlushWithContext(testnats.Context(t)))
			conn, errs := streamNamesConnection(t, server.URL(), seed, row.name)
			for _, subject := range []string{
				"$KV.envoy_presence._listeners",
				"$KV.envoy_presence._read_service",
				"$KV.envoy_presence._another",
			} {
				require.NoError(t, conn.Publish(subject, []byte(`{"protocol":1}`)))
				require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
				if row.writes && subject == "$KV.envoy_presence._listeners" {
					msg, err := received.NextMsgWithContext(testwait.Context(t))
					require.NoError(t, err)
					require.Equal(t, subject, msg.Subject)
				} else {
					require.ErrorIs(t, testwait.Receive(t, "the server to refuse "+subject, errs), nats.ErrPermissionViolation)
				}
			}
		})
	}
}
