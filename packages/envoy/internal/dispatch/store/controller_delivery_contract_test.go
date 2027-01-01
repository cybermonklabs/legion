package store_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/controllerdeliverytest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

type controllerDeliveryAuthority interface {
	Initialize(context.Context, map[string]string) error
	State(context.Context, string) (listenerwire.ControllerDeliveryState, error)
	Reserve(context.Context, string, uint64, bus.DeliveryPermit) error
	FinishReservation(context.Context, bus.DeliveryPermit, bus.DeliveryPermitResult) error
	BeginClaimChange(context.Context, listenerwire.ControllerClaimChange) ([]listenerwire.ControllerDeliveryReservation, error)
	PendingClaimChange(context.Context, string) (*listenerwire.ControllerPendingClaimChange, error)
	PendingClaimChanges(context.Context) ([]listenerwire.ControllerPendingClaimChange, error)
	CompleteClaimChange(context.Context, string, string, string) error
}

var (
	_ controllerDeliveryAuthority = (*store.ControllerDeliveryGate)(nil)
	_ controllerDeliveryAuthority = (*controllerdeliverytest.Authority)(nil)
)

type contractRefusal int

const (
	contractAdmits contractRefusal = iota
	contractUninitialized
	contractPending
	contractMember
	contractStale
	contractPermit
	contractConflict
	contractCompleted
	contractReservations
)

var gateRefusals = map[contractRefusal]error{
	contractUninitialized: store.ErrControllerDeliveryUninitialized,
	contractPending:       store.ErrControllerDeliveryPending,
	contractMember:        store.ErrControllerDeliveryMember,
	contractStale:         store.ErrControllerDeliveryStale,
	contractPermit:        store.ErrControllerDeliveryPermit,
	contractConflict:      store.ErrControllerClaimConflict,
	contractCompleted:     store.ErrControllerClaimCompleted,
	contractReservations:  store.ErrControllerClaimReservations,
}

var memoryRefusals = map[contractRefusal]error{
	contractUninitialized: controllerdeliverytest.ErrUninitialized,
	contractPending:       controllerdeliverytest.ErrPending,
	contractMember:        controllerdeliverytest.ErrMember,
	contractStale:         controllerdeliverytest.ErrStale,
	contractPermit:        controllerdeliverytest.ErrPermit,
	contractConflict:      controllerdeliverytest.ErrClaimConflict,
	contractCompleted:     controllerdeliverytest.ErrClaimCompleted,
	contractReservations:  controllerdeliverytest.ErrClaimReservations,
}

type contractStep struct {
	what    string
	call    func(context.Context, controllerDeliveryAuthority) (any, error)
	want    any
	refusal contractRefusal
}

func (s contractStep) admits(want any) contractStep {
	s.want = want
	return s
}

func (s contractStep) refused(refusal contractRefusal) contractStep {
	s.refusal = refusal
	return s
}

func initializeWith(holders map[string]string) contractStep {
	return contractStep{what: fmt.Sprintf("initialize %v", holders), call: func(ctx context.Context, a controllerDeliveryAuthority) (any, error) {
		return nil, a.Initialize(ctx, holders)
	}}
}

func stateOf(session string) contractStep {
	return contractStep{what: "state of " + session, call: func(ctx context.Context, a controllerDeliveryAuthority) (any, error) {
		return a.State(ctx, session)
	}}
}

func reserveFor(session string, epoch uint64, permit bus.DeliveryPermit) contractStep {
	return contractStep{what: fmt.Sprintf("reserve %+v for %q at epoch %d", permit, session, epoch), call: func(ctx context.Context, a controllerDeliveryAuthority) (any, error) {
		return nil, a.Reserve(ctx, session, epoch, permit)
	}}
}

func finishWith(permit bus.DeliveryPermit, result bus.DeliveryPermitResult) contractStep {
	return contractStep{what: fmt.Sprintf("finish %+v as %q", permit, result), call: func(ctx context.Context, a controllerDeliveryAuthority) (any, error) {
		return nil, a.FinishReservation(ctx, permit, result)
	}}
}

func beginChange(change listenerwire.ControllerClaimChange) contractStep {
	return contractStep{what: fmt.Sprintf("begin %+v", change), call: func(ctx context.Context, a controllerDeliveryAuthority) (any, error) {
		return a.BeginClaimChange(ctx, change)
	}}
}

func pendingOf(role string) contractStep {
	return contractStep{what: fmt.Sprintf("pending change of %q", role), call: func(ctx context.Context, a controllerDeliveryAuthority) (any, error) {
		return a.PendingClaimChange(ctx, role)
	}}
}

func everyPending() contractStep {
	return contractStep{what: "every pending change", call: func(ctx context.Context, a controllerDeliveryAuthority) (any, error) {
		return a.PendingClaimChanges(ctx)
	}}
}

func completeChange(role, operationID, observed string) contractStep {
	return contractStep{what: fmt.Sprintf("complete %s of %s observing %q", operationID, role, observed), call: func(ctx context.Context, a controllerDeliveryAuthority) (any, error) {
		return nil, a.CompleteClaimChange(ctx, role, operationID, observed)
	}}
}

func contractState(epoch uint64, controller, pending bool) listenerwire.ControllerDeliveryState {
	return listenerwire.ControllerDeliveryState{Epoch: epoch, Controller: controller, Pending: pending}
}

func contractReservation(permit bus.DeliveryPermit, session string, epoch uint64) listenerwire.ControllerDeliveryReservation {
	return listenerwire.ControllerDeliveryReservation{Permit: permit, SessionID: session, Epoch: epoch}
}

func claimOf(id, role, oldHolder, newHolder string, revision uint64) listenerwire.ControllerClaimChange {
	return listenerwire.ControllerClaimChange{
		ID: id, Role: role, Key: role, OldHolder: oldHolder, NewHolder: newHolder, Revision: revision,
		Value: []byte(`{"holder_session_id":"` + newHolder + `"}`),
	}
}

func releaseOf(id, role, oldHolder string, revision uint64) listenerwire.ControllerClaimChange {
	return listenerwire.ControllerClaimChange{
		ID: id, Role: role, Key: role, OldHolder: oldHolder, Revision: revision, Delete: true,
		Headers: map[string][]string{"KV-Operation": {"DEL"}},
	}
}

var (
	noPendingChange  = (*listenerwire.ControllerPendingClaimChange)(nil)
	noPendingChanges = []listenerwire.ControllerPendingClaimChange(nil)
	noReservations   = []listenerwire.ControllerDeliveryReservation{}
)

func controllerDeliveryContract() []struct {
	name  string
	steps []contractStep
} {
	permitA := bus.DeliveryPermit{ID: "permit-a", Sequence: 22}
	permitB := bus.DeliveryPermit{ID: "permit-b", Sequence: 20}
	permitC := bus.DeliveryPermit{ID: "permit-c", Sequence: 21}
	permitD := bus.DeliveryPermit{ID: "permit-d", Sequence: 23}
	permitE := bus.DeliveryPermit{ID: "permit-e", Sequence: 24}
	permitF := bus.DeliveryPermit{ID: "permit-f", Sequence: ^uint64(0)}
	move := claimOf("move-a", "role-a", "ses-a", "ses-b", 7)
	wrongOld := claimOf("move-a", "role-a", "ses-c", "ses-b", 7)
	changedValue := move
	changedValue.Value = []byte(`{"holder_session_id":"ses-b","client_instance_id":"other"}`)
	secondForRole := move
	secondForRole.ID = "move-a-again"
	sameKey := claimOf("claim-key", "role-b", "", "ses-c", 1)
	sameKey.Key = "role-a"
	releaseA, releaseB := releaseOf("release-a", "role-a", "ses-a", 3), releaseOf("release-b", "role-b", "ses-a", 5)
	releaseWithValue := releaseA
	releaseWithValue.Value = []byte("{}")
	releaseAtZero := releaseA
	releaseAtZero.Revision = 0
	putWithoutValue := claimOf("put-empty", "role-a", "ses-a", "ses-b", 8)
	putWithoutValue.Value = nil
	unnamed := claimOf("", "role-a", "ses-a", "ses-b", 8)
	reacquire := claimOf("reacquire-a", "role-a", "", "ses-a", 4)
	claimA, claimB := claimOf("claim-a", "role-a", "", "ses-c", 1), claimOf("claim-b", "role-b", "", "ses-b", 1)
	return []struct {
		name  string
		steps []contractStep
	}{
		{name: "uninitialized", steps: []contractStep{
			stateOf("ses-a").refused(contractUninitialized),
			reserveFor("ses-a", 1, permitA).refused(contractUninitialized),
			finishWith(permitA, bus.DeliveryPermitCommitted).refused(contractUninitialized),
			beginChange(move).refused(contractUninitialized),
			pendingOf("role-a").refused(contractUninitialized),
			everyPending().refused(contractUninitialized),
			completeChange("role-a", move.ID, "ses-b").refused(contractUninitialized),
			initializeWith(map[string]string{"": "ses-a"}).refused(contractConflict),
			stateOf("ses-a").refused(contractUninitialized),
			initializeWith(map[string]string{"role-a": "ses-a", "role-b": ""}).admits(nil),
			stateOf("ses-a").admits(contractState(1, true, false)),
			initializeWith(map[string]string{"role-a": "ses-b"}).admits(nil),
			stateOf("ses-a").admits(contractState(1, true, false)),
			stateOf("ses-b").admits(contractState(1, false, false)),
			pendingOf("role-b").admits(noPendingChange),
			pendingOf("").refused(contractConflict),
			everyPending().admits(noPendingChanges),
		}},
		{name: "epoch_and_membership", steps: []contractStep{
			initializeWith(map[string]string{"role-a": "ses-a"}).admits(nil),
			stateOf("ses-never-claimed").admits(contractState(1, false, false)),
			reserveFor("ses-a", 1, permitA).refused(contractMember),
			reserveFor("ses-b", 1, permitA).admits(nil),
			reserveFor("ses-b", 2, permitB).refused(contractStale),
			reserveFor("ses-b", 0, permitB).refused(contractStale),
			reserveFor("ses-a", 2, permitB).refused(contractStale),
			stateOf("ses-b").admits(contractState(1, false, false)),
		}},
		{name: "reserve_refusals_and_retries", steps: []contractStep{
			initializeWith(nil).admits(nil),
			reserveFor("", 1, permitA).refused(contractPermit),
			reserveFor("ses-b", 1, bus.DeliveryPermit{ID: permitA.ID}).refused(contractPermit),
			reserveFor("ses-b", 1, bus.DeliveryPermit{ID: "permit.a", Sequence: 1}).refused(contractPermit),
			reserveFor("ses-b", 1, bus.DeliveryPermit{ID: "*", Sequence: 1}).refused(contractPermit),
			reserveFor("ses-b", 1, permitF).admits(nil),
			reserveFor("ses-b", 1, permitA).admits(nil),
			reserveFor("ses-b", 1, permitA).admits(nil),
			reserveFor("ses-b", 1, bus.DeliveryPermit{ID: permitA.ID, Sequence: permitA.Sequence + 1}).refused(contractPermit),
			reserveFor("ses-c", 1, permitA).refused(contractPermit),
			finishWith(permitA, bus.DeliveryPermitPending).refused(contractPermit),
			finishWith(bus.DeliveryPermit{ID: permitA.ID, Sequence: permitA.Sequence + 1}, bus.DeliveryPermitCommitted).refused(contractPermit),
			finishWith(permitB, bus.DeliveryPermitCommitted).refused(contractPermit),
			finishWith(permitA, bus.DeliveryPermitCommitted).admits(nil),
			finishWith(permitA, bus.DeliveryPermitCommitted).admits(nil),
			finishWith(permitA, bus.DeliveryPermitCanceled).refused(contractPermit),
			reserveFor("ses-b", 1, permitA).refused(contractPermit),
			finishWith(permitF, bus.DeliveryPermitCanceled).admits(nil),
		}},
		{name: "pending_claim_change", steps: []contractStep{
			initializeWith(map[string]string{"role-a": "ses-a"}).admits(nil),
			reserveFor("ses-b", 1, permitB).admits(nil),
			reserveFor("ses-c", 1, permitC).admits(nil),
			reserveFor("ses-b", 1, permitA).admits(nil),
			beginChange(wrongOld).refused(contractConflict),
			beginChange(move).admits([]listenerwire.ControllerDeliveryReservation{
				contractReservation(permitA, "ses-b", 1), contractReservation(permitB, "ses-b", 1),
			}),
			beginChange(move).admits([]listenerwire.ControllerDeliveryReservation{
				contractReservation(permitA, "ses-b", 1), contractReservation(permitB, "ses-b", 1),
			}),
			beginChange(changedValue).refused(contractConflict),
			beginChange(secondForRole).refused(contractConflict),
			beginChange(sameKey).refused(contractConflict),
			stateOf("ses-a").admits(contractState(1, true, true)),
			stateOf("ses-b").admits(contractState(1, false, true)),
			stateOf("ses-c").admits(contractState(1, false, false)),
			reserveFor("ses-b", 1, permitD).refused(contractPending),
			reserveFor("ses-b", 5, permitD).refused(contractPending),
			reserveFor("ses-a", 1, permitD).refused(contractPending),
			reserveFor("ses-c", 1, permitD).admits(nil),
			pendingOf("role-a").admits(&listenerwire.ControllerPendingClaimChange{Change: move, Reservations: []listenerwire.ControllerDeliveryReservation{
				contractReservation(permitA, "ses-b", 1), contractReservation(permitB, "ses-b", 1),
			}}),
			everyPending().admits([]listenerwire.ControllerPendingClaimChange{{Change: move, Reservations: []listenerwire.ControllerDeliveryReservation{
				contractReservation(permitA, "ses-b", 1), contractReservation(permitB, "ses-b", 1),
			}}}),
			completeChange("role-a", move.ID, "ses-b").refused(contractReservations),
			completeChange("role-b", move.ID, "ses-b").refused(contractConflict),
			completeChange("role-a", "move-missing", "ses-b").refused(contractConflict),
			completeChange("role-a", move.ID, "ses-c").refused(contractConflict),
			finishWith(permitA, bus.DeliveryPermitCanceled).admits(nil),
			pendingOf("role-a").admits(&listenerwire.ControllerPendingClaimChange{Change: move, Reservations: []listenerwire.ControllerDeliveryReservation{
				contractReservation(permitB, "ses-b", 1),
			}}),
			completeChange("role-a", move.ID, "ses-b").refused(contractReservations),
			finishWith(permitB, bus.DeliveryPermitCommitted).admits(nil),
			pendingOf("role-a").admits(&listenerwire.ControllerPendingClaimChange{Change: move}),
			completeChange("role-a", move.ID, "ses-b").admits(nil),
			completeChange("role-a", move.ID, "ses-b").admits(nil),
			completeChange("role-a", move.ID, "ses-a").refused(contractConflict),
			beginChange(move).refused(contractCompleted),
			pendingOf("role-a").admits(noPendingChange),
			everyPending().admits(noPendingChanges),
			stateOf("ses-a").admits(contractState(2, false, false)),
			stateOf("ses-b").admits(contractState(2, true, false)),
			stateOf("ses-c").admits(contractState(1, false, false)),
			reserveFor("ses-a", 1, permitE).refused(contractStale),
			reserveFor("ses-a", 2, permitE).admits(nil),
			reserveFor("ses-b", 2, permitF).refused(contractMember),
			reserveFor("ses-b", 1, permitF).refused(contractStale),
		}},
		{name: "change_observing_its_old_holder", steps: []contractStep{
			initializeWith(map[string]string{"role-a": "ses-a"}).admits(nil),
			beginChange(move).admits(noReservations),
			stateOf("ses-b").admits(contractState(1, false, true)),
			completeChange("role-a", move.ID, "ses-a").admits(nil),
			stateOf("ses-a").admits(contractState(1, true, false)),
			stateOf("ses-b").admits(contractState(1, false, false)),
			pendingOf("role-a").admits(noPendingChange),
			completeChange("role-a", move.ID, "ses-b").refused(contractConflict),
		}},
		{name: "separate_memberships_and_releases", steps: []contractStep{
			initializeWith(map[string]string{"role-a": "ses-a", "role-b": "ses-a"}).admits(nil),
			beginChange(releaseWithValue).refused(contractConflict),
			beginChange(releaseAtZero).refused(contractConflict),
			beginChange(putWithoutValue).refused(contractConflict),
			beginChange(unnamed).refused(contractConflict),
			beginChange(releaseA).admits(noReservations),
			stateOf("ses-a").admits(contractState(1, true, true)),
			pendingOf("role-a").admits(&listenerwire.ControllerPendingClaimChange{Change: releaseA}),
			completeChange("role-a", releaseA.ID, "").admits(nil),
			stateOf("ses-a").admits(contractState(2, true, false)),
			beginChange(releaseB).admits(noReservations),
			completeChange("role-b", releaseB.ID, "").admits(nil),
			stateOf("ses-a").admits(contractState(3, false, false)),
			reserveFor("ses-a", 3, permitA).admits(nil),
			finishWith(permitA, bus.DeliveryPermitCommitted).admits(nil),
			beginChange(reacquire).admits(noReservations),
			everyPending().admits([]listenerwire.ControllerPendingClaimChange{{Change: reacquire}}),
			completeChange("role-a", reacquire.ID, "ses-a").admits(nil),
			stateOf("ses-a").admits(contractState(4, true, false)),
			reserveFor("ses-a", 3, permitB).refused(contractStale),
			reserveFor("ses-a", 4, permitB).refused(contractMember),
		}},
		{name: "pending_changes_in_role_order", steps: []contractStep{
			initializeWith(nil).admits(nil),
			reserveFor("ses-c", 1, permitC).admits(nil),
			reserveFor("ses-b", 1, permitB).admits(nil),
			reserveFor("ses-d", 1, permitD).admits(nil),
			beginChange(claimB).admits([]listenerwire.ControllerDeliveryReservation{contractReservation(permitB, "ses-b", 1)}),
			beginChange(claimA).admits([]listenerwire.ControllerDeliveryReservation{contractReservation(permitC, "ses-c", 1)}),
			everyPending().admits([]listenerwire.ControllerPendingClaimChange{
				{Change: claimA, Reservations: []listenerwire.ControllerDeliveryReservation{contractReservation(permitC, "ses-c", 1)}},
				{Change: claimB, Reservations: []listenerwire.ControllerDeliveryReservation{contractReservation(permitB, "ses-b", 1)}},
			}),
			pendingOf("role-b").admits(&listenerwire.ControllerPendingClaimChange{Change: claimB, Reservations: []listenerwire.ControllerDeliveryReservation{
				contractReservation(permitB, "ses-b", 1),
			}}),
			stateOf("ses-d").admits(contractState(1, false, false)),
		}},
	}
}

func TestTheInMemoryControllerDeliveryAuthorityAnswersAsTheGate(t *testing.T) {
	t.Parallel()
	implementations := []struct {
		name     string
		open     func(*testing.T) controllerDeliveryAuthority
		refusals map[contractRefusal]error
	}{
		{name: "postgres", refusals: gateRefusals, open: func(t *testing.T) controllerDeliveryAuthority {
			return store.NewControllerDeliveryGate(store.OpenLatestMigratedTestStore(t).Pool)
		}},
		{name: "memory", refusals: memoryRefusals, open: func(*testing.T) controllerDeliveryAuthority {
			return controllerdeliverytest.New()
		}},
	}
	for _, row := range controllerDeliveryContract() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, implementation := range implementations {
				t.Run(implementation.name, func(t *testing.T) {
					ctx := t.Context()
					authority := implementation.open(t)
					for i, step := range row.steps {
						got, err := step.call(ctx, authority)
						if step.refusal == contractAdmits {
							require.NoError(t, err, "step %d: %s", i, step.what)
							require.Equal(t, step.want, got, "step %d: %s", i, step.what)
							continue
						}
						require.ErrorIs(t, err, implementation.refusals[step.refusal], "step %d: %s", i, step.what)
						require.EqualError(t, err, gateRefusals[step.refusal].Error(), "step %d: %s", i, step.what)
						require.Zero(t, got, "step %d: %s", i, step.what)
					}
				})
			}
		})
	}
}
