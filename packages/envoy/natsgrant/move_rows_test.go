package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

var movedStores = []string{
	"ENVOY_NOTIFICATIONS", "ENVOY_MAILBOXES", "ENVOY_HOLD_BARRIER", "KV_envoy_interests",
	"KV_envoy_role_leases", "KV_envoy_context_records", "KV_envoy_session_marks", "ENVOY_CI_EVENTS",
}

func moveSourceRows(store string) []string {
	return []string{"$JS.API.STREAM.SNAPSHOT." + store, "$JS.SNAPSHOT.ACK." + store + ".>"}
}

func moveDestinationRows(store string) []string {
	return []string{"$JS.API.STREAM.RESTORE." + store, "$JS.SNAPSHOT.RESTORE." + store + ".*", "$JS.API.STREAM.DELETE." + store}
}

func literal(entry string) string {
	tokens := strings.Split(entry, ".")
	for i, token := range tokens {
		switch token {
		case "*":
			tokens[i] = "x"
		case ">":
			tokens[i] = "x.y"
		}
	}
	return strings.Join(tokens, ".")
}

// Each move function names only its store: the source's snapshot and its chunks' acknowledgements,
// and the destination's restore, its chunks and the delete, each entry naming the store's stream,
// and none reaching another store's rows.
func TestTheMoveRowsAreTheStoresOwn(t *testing.T) {
	t.Parallel()
	for _, store := range movedStores {
		require.Equal(t, moveSourceRows(store), natsgrant.MoveSourceRows(store), "MoveSourceRows(%s)", store)
		require.Equal(t, moveDestinationRows(store), natsgrant.MoveDestinationRows(store), "MoveDestinationRows(%s)", store)
		for _, row := range slices.Concat(natsgrant.MoveSourceRows(store), natsgrant.MoveDestinationRows(store)) {
			require.Equal(t, store, natsgrant.HeldEntryStream(row), "%s's move row %q names another stream", store, row)
			for _, other := range movedStores {
				if other == store {
					continue
				}
				for _, others := range slices.Concat(moveSourceRows(other), moveDestinationRows(other)) {
					require.False(t, natsserver.SubjectsCollide(row, others), "%s's move row %q reaches %s's %q", store, row, other, others)
				}
			}
		}
	}
}

// The rows that read a mirrored stream's consumers are the stream's info, its consumers' names and
// list, and each consumer's info, for each stream in turn, and no other call.
func TestTheMoveReaderRowsOnlyReadConsumers(t *testing.T) {
	t.Parallel()
	require.Equal(t, []string{
		"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", "$JS.API.CONSUMER.NAMES.ENVOY_NOTIFICATIONS",
		"$JS.API.CONSUMER.LIST.ENVOY_NOTIFICATIONS", "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.*",
		"$JS.API.STREAM.INFO.ENVOY_CI_EVENTS", "$JS.API.CONSUMER.NAMES.ENVOY_CI_EVENTS",
		"$JS.API.CONSUMER.LIST.ENVOY_CI_EVENTS", "$JS.API.CONSUMER.INFO.ENVOY_CI_EVENTS.*",
	}, natsgrant.MoveReaderRows([]string{"ENVOY_NOTIFICATIONS", "ENVOY_CI_EVENTS"}))
	require.Empty(t, natsgrant.MoveReaderRows(nil))
}

// The global source's move rows are the source rows of the stores it gives up, each once, less
// every entry Operator(held) already holds: a copied bucket, whose snapshot the held
// operator already holds, adds none, and neither does an empty list.
func TestGlobalSourceMoveRowsAreTheAdditions(t *testing.T) {
	t.Parallel()
	held := natsgrant.Operator(natsgrant.OperatorPhaseHeld).Publish
	var want []string
	for _, store := range movedStores {
		for _, row := range moveSourceRows(store) {
			if !slices.Contains(held, row) && !slices.Contains(want, row) {
				want = append(want, row)
			}
		}
	}
	require.NotEmpty(t, want, "Operator(held) already holds every source row")
	require.Equal(t, want, natsgrant.GlobalSourceMoveRows(movedStores))
	require.Equal(t, want, natsgrant.GlobalSourceMoveRows(slices.Concat(movedStores, movedStores)), "a store named twice")
	require.Empty(t, natsgrant.GlobalSourceMoveRows([]string{"KV_envoy_interests"}), "a copied bucket's source rows")
	require.Empty(t, natsgrant.GlobalSourceMoveRows(nil))
}

// No grant this package builds but the held operator's publishes a moved store's row: neither the
// operator's released or prepared grant, nor a phase outside the three, nor any other grant of
// the table, judged by nats-server's matcher on a subject each row matches.
func TestTheMovedStoreRowsAreHeldOnly(t *testing.T) {
	t.Parallel()
	grants := grantTable(t)
	grants["Operator(paused)"] = natsgrant.Operator("paused")
	for _, store := range movedStores {
		t.Run(store, func(t *testing.T) {
			t.Parallel()
			rows := slices.Concat(natsgrant.MoveSourceRows(store), natsgrant.MoveDestinationRows(store), natsgrant.GlobalSourceMoveRows([]string{store}))
			for name, grant := range grants {
				if heldOperator(name) {
					continue
				}
				for _, row := range rows {
					require.False(t, serverPublishes(grant, literal(row)), "%s publishes %s's move row %q", name, store, row)
				}
			}
		})
	}
}

// The held operator alone puts the role-lease keys accounts.moved and hold.barrier, and only under a
// hold: the held grant holds each as an entry of its own and publishes it, and no other key of the
// bucket; the operator user of the account that holds the role-lease bucket holds both, and no other
// store account's holds either; and no other phase and no other grant of the table publishes one.
func TestTheHeldOperatorAlonePutsItsRoleLeaseKeys(t *testing.T) {
	t.Parallel()
	require.Equal(t, accountsMoved, bus.RoleLeaseAccountsMovedKey)
	require.Equal(t, leaseBarrier, bus.RoleLeaseHoldBarrierKey)
	held := natsgrant.Operator(natsgrant.OperatorPhaseHeld)
	for _, other := range []string{"$KV.envoy_role_leases.dropped.rebuilt.g1", "$KV.envoy_role_leases.hold.barrier.hold-1", "$KV.envoy_role_leases.r1"} {
		require.False(t, serverPublishes(held, other), "Operator(held) publishes %s", other)
	}
	for _, key := range []string{accountsMoved, leaseBarrier} {
		require.Contains(t, held.Publish, key)
		require.True(t, serverPublishes(held, key), "Operator(held) does not publish %s: deny %q", key, held.PublishDeny)
		require.True(t, serverPublishes(natsgrant.OperatorHeldIn([]string{"KV_envoy_role_leases"}), key), "the role-lease bucket's account and %s", key)
		require.False(t, serverPublishes(natsgrant.OperatorHeldIn([]string{"ENVOY_NOTIFICATIONS"}), key), "the notification stream's account and %s", key)
		for _, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare, "paused"} {
			require.False(t, serverPublishes(natsgrant.Operator(phase), key), "Operator(%s) publishes %s", phase, key)
		}
		for name, grant := range grantTable(t) {
			if heldOperator(name) {
				continue
			}
			require.False(t, serverPublishes(grant, key), "%s publishes %s", name, key)
		}
	}
}
