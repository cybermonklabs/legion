package natsgrant_test

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestTheEdgeWritesSessionRecordsAlone(t *testing.T) {
	const machine = "m"
	for _, tc := range []struct {
		name   string
		grant  natsgrant.Permissions
		prefix string
		edge   bool
	}{
		{name: "edge", grant: edge(t, machine, "PRIV"), prefix: natsgrant.EdgeInboxPrefix(machine), edge: true},
		{name: "listener", grant: natsgrant.Listener(machine, storeWords), prefix: "_INBOX"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := testnats.Context(t)
			seed, public := testnats.User(t)
			server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(tc.grant)})
			admin := testnats.Connect(t, server.AdminURL)
			t.Cleanup(admin.Close)
			adminStore, err := consumernames.CreateSessionBucket(ctx, admin, bustest.ConnRequester{Conn: admin}, 1,
				consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1, ReplayFrom: 4})
			require.NoError(t, err)
			conn, err := testnats.ConnectSeed(t, server.URL(), seed, natsgo.CustomInboxPrefix(tc.prefix))
			require.NoError(t, err)
			t.Cleanup(conn.Close)
			store := consumernames.NewKVStore(bustest.ConnRequester{Conn: conn})

			_, err = store.Write(ctx, "ses_edge_selection", consumernames.Record{Start: 1}, 0)
			require.NoError(t, err, "write a session's record")
			for _, key := range []string{"durable." + bus.ListenerDurable(machine), "durable." + bus.ListenerDurable("other-machine")} {
				_, err := store.Write(ctx, key, consumernames.Record{Start: 1}, 0)
				if tc.edge {
					require.ErrorIs(t, err, bus.ErrPublishDenied, key)
				} else {
					require.NoError(t, err, "control: the listener can write %s", key)
				}
			}
			over, replayErr := store.EndReplay(ctx, func(string) bool { return false })
			state, err := adminStore.State(ctx)
			require.NoError(t, err)
			if tc.edge {
				require.ErrorIs(t, replayErr, bus.ErrPublishDenied, "the selection bucket sentinel")
				require.Equal(t, uint64(4), state.ReplayFrom, "the denied writes left the sentinel unchanged")
				return
			}
			require.NoError(t, replayErr)
			require.True(t, over)
			require.Zero(t, state.ReplayFrom, "control: the listener ended replay")
		})
	}
}
