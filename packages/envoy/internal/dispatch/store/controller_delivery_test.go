package store_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestControllerDeliveryGateRefusesUntilInitialized(t *testing.T) {
	ctx := t.Context()
	ungated := store.NewControllerDeliveryGate(store.OpenEmptyTestStore(t).Pool)
	state, err := ungated.State(ctx, "session-a")
	require.Error(t, err)
	require.Zero(t, state)

	db := store.OpenLatestMigratedTestStore(t)
	gate := store.NewControllerDeliveryGate(db.Pool)
	role := "legion-test-controller"
	change := listenerwire.ControllerClaimChange{
		ID: "initial-claim", Role: role, Key: "role." + role, NewHolder: "session-a", Value: []byte(`{"holder_session_id":"session-a"}`),
	}
	permit := bus.DeliveryPermit{ID: "send-before-init", Sequence: 10}
	state, err = gate.State(ctx, "session-a")
	require.ErrorIs(t, err, store.ErrControllerDeliveryUninitialized)
	require.Zero(t, state)
	require.ErrorIs(t, gate.Reserve(ctx, "session-a", 1, permit), store.ErrControllerDeliveryUninitialized)
	_, err = gate.BeginClaimChange(ctx, change)
	require.ErrorIs(t, err, store.ErrControllerDeliveryUninitialized)
	_, err = gate.PendingClaimChange(ctx, role)
	require.ErrorIs(t, err, store.ErrControllerDeliveryUninitialized)

	require.NoError(t, gate.Initialize(ctx, map[string]string{role: "session-a"}))
	current := controllerState(t, gate, "session-a")
	require.True(t, current.Controller)
	require.NotZero(t, current.Epoch)
	require.NoError(t, gate.Initialize(ctx, map[string]string{role: "session-b"}))
	require.Equal(t, current, controllerState(t, gate, "session-a"))
	require.False(t, controllerState(t, gate, "session-b").Controller)
}

func TestControllerDeliveryGateWaitsForExactBrokerSettlement(t *testing.T) {
	ctx := t.Context()
	db := store.OpenLatestMigratedTestStore(t)
	gate := store.NewControllerDeliveryGate(db.Pool)
	const role = "legion-test-controller"
	require.NoError(t, gate.Initialize(ctx, map[string]string{role: "session-a"}))
	oldState := controllerState(t, gate, "session-a")
	newState := controllerState(t, gate, "session-b")
	unrelated := controllerState(t, gate, "session-c")
	secondPermit := bus.DeliveryPermit{ID: "new-holder-second-send", Sequence: ^uint64(0)}
	newPermit := bus.DeliveryPermit{ID: "new-holder-send", Sequence: 23}
	require.ErrorIs(t, gate.Reserve(ctx, "session-a", oldState.Epoch, newPermit), store.ErrControllerDeliveryMember)
	require.NoError(t, gate.Reserve(ctx, "session-b", newState.Epoch, secondPermit))
	require.NoError(t, gate.Reserve(ctx, "session-b", newState.Epoch, newPermit))
	require.NoError(t, gate.Reserve(ctx, "session-b", newState.Epoch, newPermit))
	require.Error(t, gate.Reserve(ctx, "session-c", unrelated.Epoch, newPermit))
	require.Error(t, gate.Reserve(ctx, "session-b", newState.Epoch, bus.DeliveryPermit{ID: newPermit.ID, Sequence: newPermit.Sequence + 1}))
	require.Error(t, gate.Reserve(ctx, "session-c", unrelated.Epoch, bus.DeliveryPermit{ID: "missing-broker-sequence"}))

	change := listenerwire.ControllerClaimChange{
		ID: "replace-a", Role: role, Key: "role." + role, OldHolder: "session-a", NewHolder: "session-b", Revision: 41,
		Value: []byte("{\n  \"holder_session_id\": \"session-b\"\n}"),
	}
	wrongPrior := change
	wrongPrior.OldHolder = "session-c"
	_, err := gate.BeginClaimChange(ctx, wrongPrior)
	require.Error(t, err)
	reservations, err := gate.BeginClaimChange(ctx, change)
	require.NoError(t, err)
	wantReservations := []listenerwire.ControllerDeliveryReservation{
		{Permit: listenerwire.ControllerDeliveryPermit{ID: secondPermit.ID, Sequence: secondPermit.Sequence}, SessionID: "session-b", Epoch: newState.Epoch},
		{Permit: listenerwire.ControllerDeliveryPermit{ID: newPermit.ID, Sequence: newPermit.Sequence}, SessionID: "session-b", Epoch: newState.Epoch},
	}
	require.ElementsMatch(t, wantReservations, reservations)

	helper := store.NewControllerDeliveryGate(storetest.SecondProcess(t, db).Pool)
	pending, err := helper.PendingClaimChange(ctx, role)
	require.NoError(t, err)
	require.NotNil(t, pending)
	require.Equal(t, change, pending.Change)
	require.ElementsMatch(t, wantReservations, pending.Reservations)
	allPending, err := helper.PendingClaimChanges(ctx)
	require.NoError(t, err)
	require.Equal(t, []listenerwire.ControllerPendingClaimChange{*pending}, allPending)
	_, err = helper.BeginClaimChange(ctx, change)
	require.NoError(t, err)
	different := change
	different.Value = []byte(`{"holder_session_id":"session-b"}`)
	_, err = helper.BeginClaimChange(ctx, different)
	require.Error(t, err)
	different = change
	different.ID = "replace-a-again"
	_, err = helper.BeginClaimChange(ctx, different)
	require.Error(t, err)

	require.ErrorIs(t, helper.CompleteClaimChange(ctx, role, change.ID, "session-b"), store.ErrControllerClaimReservations)
	require.ErrorIs(t, helper.Reserve(ctx, "session-a", oldState.Epoch, bus.DeliveryPermit{ID: "new-for-old-holder", Sequence: 30}), store.ErrControllerDeliveryPending)
	require.ErrorIs(t, helper.Reserve(ctx, "session-b", newState.Epoch, bus.DeliveryPermit{ID: "new-for-new-holder", Sequence: 31}), store.ErrControllerDeliveryPending)
	require.Equal(t, unrelated, controllerState(t, helper, "session-c"))
	require.NoError(t, helper.Reserve(ctx, "session-c", unrelated.Epoch, bus.DeliveryPermit{ID: "unrelated-send", Sequence: 32}))

	wrongSequence := bus.DeliveryPermit{ID: newPermit.ID, Sequence: newPermit.Sequence + 1}
	require.Error(t, helper.FinishReservation(ctx, wrongSequence, bus.DeliveryPermitCanceled))
	require.Error(t, helper.FinishReservation(ctx, newPermit, bus.DeliveryPermitPending))
	require.NoError(t, helper.FinishReservation(ctx, secondPermit, bus.DeliveryPermitCommitted))
	require.ErrorIs(t, helper.CompleteClaimChange(ctx, role, change.ID, "session-b"), store.ErrControllerClaimReservations)
	require.NoError(t, helper.FinishReservation(ctx, newPermit, bus.DeliveryPermitCanceled))
	require.NoError(t, helper.FinishReservation(ctx, newPermit, bus.DeliveryPermitCanceled))
	require.Error(t, helper.FinishReservation(ctx, newPermit, bus.DeliveryPermitCommitted))
	require.Error(t, helper.CompleteClaimChange(ctx, role, change.ID, "session-c"))
	pending, err = helper.PendingClaimChange(ctx, role)
	require.NoError(t, err)
	require.NotNil(t, pending)
	require.Equal(t, change, pending.Change)
	require.Empty(t, pending.Reservations)

	require.NoError(t, helper.CompleteClaimChange(ctx, role, change.ID, "session-b"))
	pending, err = helper.PendingClaimChange(ctx, role)
	require.NoError(t, err)
	require.Nil(t, pending)
	oldCurrent := controllerState(t, helper, "session-a")
	newCurrent := controllerState(t, helper, "session-b")
	require.False(t, oldCurrent.Controller)
	require.True(t, newCurrent.Controller)
	require.Greater(t, oldCurrent.Epoch, oldState.Epoch)
	require.Greater(t, newCurrent.Epoch, newState.Epoch)
	require.Equal(t, unrelated, controllerState(t, helper, "session-c"))
	require.Error(t, helper.Reserve(ctx, "session-c", unrelated.Epoch, newPermit))

	release := listenerwire.ControllerClaimChange{
		ID: "release-b", Role: role, Key: change.Key, OldHolder: "session-b", Revision: 42, Delete: true,
		Headers: map[string][]string{"KV-Operation": {"DEL"}, "Envoy-Holder-Epoch": {"315"}},
	}
	_, err = helper.BeginClaimChange(ctx, release)
	changedMarker := release
	changedMarker.Headers = map[string][]string{"KV-Operation": {"DEL"}, "Envoy-Holder-Epoch": {"316"}}
	_, changedErr := helper.BeginClaimChange(ctx, changedMarker)
	require.Error(t, changedErr)
	require.NoError(t, err)
	require.NoError(t, helper.CompleteClaimChange(ctx, role, change.ID, "session-b"))
	pending, err = helper.PendingClaimChange(ctx, role)
	require.NoError(t, err)
	require.NotNil(t, pending)
	require.Equal(t, release, pending.Change)
	require.Equal(t, newCurrent.Epoch, controllerState(t, helper, "session-b").Epoch)
}

func TestControllerDeliveryGateKeepsSeparateMemberships(t *testing.T) {
	ctx := t.Context()
	gate := store.NewControllerDeliveryGate(store.OpenLatestMigratedTestStore(t).Pool)
	const roleA, roleB, session = "legion-a-controller", "legion-b-controller", "session-a"
	require.NoError(t, gate.Initialize(ctx, map[string]string{roleA: session, roleB: session}))
	original := controllerState(t, gate, session)
	require.True(t, original.Controller)

	releaseA := listenerwire.ControllerClaimChange{
		ID: "release-a", Role: roleA, Key: "role." + roleA, OldHolder: session, Revision: 19, Delete: true,
	}
	_, err := gate.BeginClaimChange(ctx, releaseA)
	require.NoError(t, err)
	require.NoError(t, gate.CompleteClaimChange(ctx, roleA, releaseA.ID, ""))
	oneRole := controllerState(t, gate, session)
	require.True(t, oneRole.Controller)
	require.Greater(t, oneRole.Epoch, original.Epoch)

	releaseB := listenerwire.ControllerClaimChange{
		ID: "release-b", Role: roleB, Key: "role." + roleB, OldHolder: session, Revision: 24, Delete: true,
	}
	_, err = gate.BeginClaimChange(ctx, releaseB)
	require.NoError(t, err)
	require.NoError(t, gate.CompleteClaimChange(ctx, roleB, releaseB.ID, ""))
	vacant := controllerState(t, gate, session)
	require.False(t, vacant.Controller)
	require.Greater(t, vacant.Epoch, oneRole.Epoch)
	permit := bus.DeliveryPermit{ID: "held-before-reacquire", Sequence: 26}
	require.NoError(t, gate.Reserve(ctx, session, vacant.Epoch, permit))
	require.NoError(t, gate.FinishReservation(ctx, permit, bus.DeliveryPermitCommitted))

	reacquire := listenerwire.ControllerClaimChange{
		ID: "reacquire-a", Role: roleA, Key: releaseA.Key, NewHolder: session, Revision: 25, Value: []byte(`{"holder_session_id":"session-a"}`),
	}
	_, err = gate.BeginClaimChange(ctx, reacquire)
	require.NoError(t, err)
	require.NoError(t, gate.CompleteClaimChange(ctx, roleA, reacquire.ID, session))
	current := controllerState(t, gate, session)
	require.True(t, current.Controller)
	require.Greater(t, current.Epoch, vacant.Epoch)
	stale := bus.DeliveryPermit{ID: "stale-after-reacquire", Sequence: 27}
	require.ErrorIs(t, gate.Reserve(ctx, session, vacant.Epoch, stale), store.ErrControllerDeliveryStale)
	require.ErrorIs(t, gate.Reserve(ctx, session, current.Epoch, stale), store.ErrControllerDeliveryMember)
}

func controllerState(t *testing.T, gate *store.ControllerDeliveryGate, session string) listenerwire.ControllerDeliveryState {
	t.Helper()
	state, err := gate.State(t.Context(), session)
	require.NoError(t, err)
	return state
}
