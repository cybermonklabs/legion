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

// movedStores are stores the layout's steps move, written here from the approved spec's text
// rather than read from the declaration: the notification and mailbox streams, the barrier stream,
// a copied bucket, the role-lease bucket, the context records' bucket and the CI events stream.
var movedStores = []string{
	"ENVOY_NOTIFICATIONS", "ENVOY_MAILBOXES", "ENVOY_HOLD_BARRIER", "KV_envoy_interests",
	"KV_envoy_role_leases", "KV_envoy_context_records", "ENVOY_CI_EVENTS",
}

// moveSourceRows are a moved store's rows in the account its move takes it out of, as the spec
// writes them: the snapshot, the acknowledgements of its chunks and the store's delete.
func moveSourceRows(store string) []string {
	return []string{"$JS.API.STREAM.SNAPSHOT." + store, "$JS.SNAPSHOT.ACK." + store + ".>", "$JS.API.STREAM.DELETE." + store}
}

// moveDestinationRows are a moved store's rows in the account its move brings it into: the
// restore, the chunks it sends and the store's delete.
func moveDestinationRows(store string) []string {
	return []string{"$JS.API.STREAM.RESTORE." + store, "$JS.SNAPSHOT.RESTORE." + store + ".*", "$JS.API.STREAM.DELETE." + store}
}

// literal is a subject entry matches, its wildcards written as tokens, so a server's matcher
// judges whether a grant publishes it.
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

// Each move function names only its store: the source's snapshot, its chunks' acknowledgements and
// the delete, and the destination's restore, its chunks and the delete, as the spec writes them,
// each entry naming the store's stream, and none reaching another store's rows.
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

// The global source's move rows are the source rows of the stores it gives up, each once, less
// every entry Operator(held) already holds: a copied bucket, whose snapshot and delete the held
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
	for _, row := range natsgrant.GlobalSourceMoveRows(movedStores) {
		require.NotContains(t, held, row)
	}
}

// No grant this package builds but the held operator's publishes a moved store's row: neither the
// operator's released or prepared grant, nor a phase outside the three, nor any other grant of
// the table, judged by nats-server's matcher on a subject each row matches.
func TestTheMovedStoreRowsAreHeldOnly(t *testing.T) {
	t.Parallel()
	grants := grantTable(t)
	grants["Operator(paused)"] = natsgrant.Operator("paused")
	for name, grant := range grants {
		if heldOperator(name) {
			continue
		}
		for _, store := range movedStores {
			rows := slices.Concat(natsgrant.MoveSourceRows(store), natsgrant.MoveDestinationRows(store), natsgrant.GlobalSourceMoveRows([]string{store}))
			for _, row := range rows {
				require.False(t, serverPublishes(grant, literal(row)), "%s publishes %s's move row %q", name, store, row)
			}
		}
	}
}

// The held operator alone puts the role-lease key accounts.moved, and only under a hold: the held
// grant holds it as an entry of its own and publishes it, and no other key of the bucket; the
// operator user of the account that holds the role-lease bucket holds it, and no other store
// account's; and no other phase and no other grant of the table publishes it.
func TestTheAccountsMovedPublishIsHeldOnly(t *testing.T) {
	t.Parallel()
	require.Equal(t, accountsMoved, bus.RoleLeaseAccountsMovedKey)
	held := natsgrant.Operator(natsgrant.OperatorPhaseHeld)
	require.Contains(t, held.Publish, accountsMoved)
	require.True(t, serverPublishes(held, accountsMoved), "Operator(held) does not publish %s: deny %q", accountsMoved, held.PublishDeny)
	for _, other := range []string{"$KV.envoy_role_leases.dropped.rebuilt.g1", "$KV.envoy_role_leases.hold.barrier", "$KV.envoy_role_leases.r1"} {
		require.False(t, serverPublishes(held, other), "Operator(held) publishes %s", other)
	}
	require.True(t, serverPublishes(natsgrant.OperatorHeldIn([]string{"KV_envoy_role_leases"}), accountsMoved), "the role-lease bucket's account")
	require.False(t, serverPublishes(natsgrant.OperatorHeldIn([]string{"ENVOY_NOTIFICATIONS"}), accountsMoved), "the notification stream's account")
	for _, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare, "paused"} {
		require.False(t, serverPublishes(natsgrant.Operator(phase), accountsMoved), "Operator(%s) publishes %s", phase, accountsMoved)
	}
	for name, grant := range grantTable(t) {
		if heldOperator(name) {
			continue
		}
		require.False(t, serverPublishes(grant, accountsMoved), "%s publishes %s", name, accountsMoved)
	}
}
