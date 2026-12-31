package natsgrant_test

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestTheEdgeWritesSessionRecordsAndItsOwnDurablesAlone(t *testing.T) {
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
			adminStore, err := consumernames.CreateSessionBucket(ctx, admin, bus.ConnRequester{Conn: admin}, 1,
				consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1, ReplayFrom: 4})
			require.NoError(t, err)
			conn, err := testnats.ConnectSeed(t, server.URL(), seed, natsgo.CustomInboxPrefix(tc.prefix))
			require.NoError(t, err)
			t.Cleanup(conn.Close)
			store := consumernames.NewKVStore(bus.ConnRequester{Conn: conn})

			for _, key := range []string{"ses_edge_selection", consumernames.DurableKey(bus.ListenerDurable(machine))} {
				_, err := store.Write(ctx, key, consumernames.Record{Start: 1}, 0)
				require.NoError(t, err, "write %s's record", key)
			}
			other := consumernames.DurableKey(bus.ListenerDurable("other-machine"))
			_, otherErr := store.Write(ctx, other, consumernames.Record{Start: 1}, 0)
			over, replayErr := store.EndReplay(ctx, func(string) bool { return false })
			state, err := adminStore.State(ctx)
			require.NoError(t, err)
			if tc.edge {
				require.ErrorIs(t, otherErr, bus.ErrPublishDenied, "another listener's record")
				require.ErrorIs(t, replayErr, bus.ErrPublishDenied, "the selection bucket sentinel")
				require.Equal(t, uint64(4), state.ReplayFrom, "the denied writes left the sentinel unchanged")
				return
			}
			require.NoError(t, otherErr, "control: the listener can write another listener's record")
			require.NoError(t, replayErr)
			require.True(t, over)
			require.Zero(t, state.ReplayFrom, "control: the listener ended replay")
		})
	}
}
