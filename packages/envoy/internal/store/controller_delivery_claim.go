package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// WithControllerDeliveryClaims orders controller membership changes with durable delivery reservations.
func WithControllerDeliveryClaims(client *bus.Client) OpenOption {
	return func(options *openOpts) { options.controllerDelivery = client }
}

// WithEdgeControllerClaimAuthority routes controller membership changes through a shared listener.
func WithEdgeControllerClaimAuthority(machineID string) OpenOption {
	return func(options *openOpts) { options.controllerClaimMachine = bus.ListenerSpelling(machineID) }
}

func (r *Registry) takeRoleClaim(ctx context.Context, roles bus.KeyValue, role string, previous RoleClaim, next string, expected uint64, value []byte) (uint64, error) {
	if _, controller := bus.ControllerNoticeLane(role); r.controllerDelivery == nil || !controller || previous.HolderSessionID == next {
		return roles.UpdateWithin(ctx, role, value, expected)
	}
	return r.changeControllerRole(ctx, listenerwire.ControllerClaimChange{
		ID: uuid.NewString(), Role: role, Key: role, OldHolder: previous.HolderSessionID,
		NewHolder: next, Revision: expected, Value: value,
	})
}

func (r *Registry) deleteRoleClaimKey(ctx context.Context, roles bus.KeyValue, role string, previous RoleClaim) error {
	header := epochDeleteHeader(previous.epochFloor())
	if _, controller := bus.ControllerNoticeLane(role); r.controllerDelivery == nil || !controller {
		return roles.DeleteWithHeader(ctx, role, previous.Revision, header)
	}
	_, err := r.changeControllerRole(ctx, listenerwire.ControllerClaimChange{
		ID: uuid.NewString(), Role: role, Key: role, OldHolder: previous.HolderSessionID,
		Revision: previous.Revision, Delete: true, Headers: header,
	})
	return err
}

func (r *Registry) changeControllerRole(ctx context.Context, change listenerwire.ControllerClaimChange) (uint64, error) {
	if r.controllerClaimMachine != "" {
		project := contracts.RoleProject(change.Role)
		answer, err := r.controllerDelivery.RequestControllerDeliveryRPC(ctx,
			bus.EdgeControllerClaimPrefix+project+"."+r.controllerClaimMachine,
			bus.EdgeControllerClaimReplyPrefix+r.controllerClaimMachine+".", change)
		if err != nil {
			return 0, err
		}
		if answer.Code == "contended" {
			return 0, nats.ErrKeyExists
		}
		if answer.Error != "" {
			return 0, errors.New(answer.Error)
		}
		var revision uint64
		err = json.Unmarshal(answer.Value, &revision)
		return revision, err
	}
	return r.changePrimaryControllerRole(ctx, change)
}

// ApplyEdgeControllerClaim applies the exact role update named by a project's trusted edge route.
func (r *Registry) ApplyEdgeControllerClaim(ctx context.Context, project string, change listenerwire.ControllerClaimChange) (uint64, error) {
	_, controller := bus.ControllerNoticeLane(change.Role)
	if r.controllerDelivery == nil || !controller || change.Role != change.Key || contracts.RoleProject(change.Role) != project {
		return 0, errors.New("controller claim does not match the granted project and key")
	}
	if !change.Delete {
		claim, err := DecodeRoleClaim(change.Value)
		if err != nil || claim.HolderSessionID != change.NewHolder || change.NewHolder == "" {
			return 0, errors.New("controller claim value does not name its new holder")
		}
	}
	return r.changePrimaryControllerRole(ctx, change)
}

func (r *Registry) changePrimaryControllerRole(ctx context.Context, change listenerwire.ControllerClaimChange) (uint64, error) {
	reservations, err := bus.ControllerDeliveryRequest[[]listenerwire.ControllerDeliveryReservation](ctx, r.controllerDelivery, bus.ControllerDeliveryBeginClaimOperation, change)
	if err != nil {
		return 0, err
	}
	return r.applyControllerClaimChange(ctx, listenerwire.ControllerPendingClaimChange{Change: change, Reservations: reservations})
}

func (r *Registry) applyControllerClaimChange(ctx context.Context, pending listenerwire.ControllerPendingClaimChange) (uint64, error) {
	client, change := r.controllerDelivery, pending.Change
	for _, reserved := range pending.Reservations {
		result, err := client.ResolveDeliveryPermit(ctx, reserved.Permit)
		if err != nil {
			return 0, fmt.Errorf("settle delivery before changing %s: %w", change.Role, err)
		}
		if err := client.FinishControllerDelivery(ctx, reserved.Permit, result); err != nil {
			return 0, err
		}
	}
	standing, revision, _, err := r.readRoleRecordFromLeader(ctx, change.Role)
	if err != nil {
		return 0, err
	}
	if revision < change.Revision {
		return 0, fmt.Errorf("role %s no longer holds the revision of the pending claim change", change.Role)
	}
	if revision == change.Revision {
		if standing.HolderSessionID != change.OldHolder {
			return 0, fmt.Errorf("role %s changed holder without advancing its revision", change.Role)
		}
		if change.Delete {
			err = r.roles().DeleteWithHeader(ctx, change.Key, change.Revision, change.Headers)
		} else {
			_, err = r.roles().UpdateWithin(ctx, change.Key, change.Value, change.Revision)
		}
		if err != nil && !bus.IsCASConflict(err) {
			return 0, err
		}
		standing, revision, _, err = r.readRoleRecordFromLeader(ctx, change.Role)
		if err != nil {
			return 0, err
		}
		if revision <= change.Revision {
			return 0, fmt.Errorf("role %s did not advance past the pending change's revision", change.Role)
		}
	}
	if standing.HolderSessionID != change.NewHolder && standing.HolderSessionID != change.OldHolder {
		return 0, fmt.Errorf("role %s has a holder outside its pending delivery transition", change.Role)
	}
	_, err = bus.ControllerDeliveryRequest[struct{}](ctx, client, bus.ControllerDeliveryCompleteOperation, bus.ControllerDeliveryCompleteRequest{
		Role: change.Role, OperationID: change.ID, ObservedHolder: standing.HolderSessionID,
	})
	if err != nil {
		return 0, err
	}
	if standing.HolderSessionID != change.NewHolder {
		return 0, nats.ErrKeyExists
	}
	return revision, nil
}

// RecoverControllerClaimChanges completes outstanding fixed mutations after a listener restarts.
func (r *Registry) RecoverControllerClaimChanges(ctx context.Context) error {
	if r.controllerDelivery == nil {
		return nil
	}
	changes, err := bus.ControllerDeliveryRequest[[]listenerwire.ControllerPendingClaimChange](ctx, r.controllerDelivery, bus.ControllerDeliveryPendingClaimsOperation, struct{}{})
	if err != nil {
		return err
	}
	for _, pending := range changes {
		if _, err := r.applyControllerClaimChange(ctx, pending); err != nil && !bus.IsCASConflict(err) {
			r.logger().Warn("could not recover a pending controller claim change", "role", pending.Change.Role, "error", err)
		}
	}
	return nil
}
