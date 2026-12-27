package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

type roleMutationKind uint8

const (
	roleMutationClaim roleMutationKind = iota
	roleMutationReclaim
	roleMutationRenewal
	roleMutationAdoption
	roleMutationRelease
	roleMutationHandback
	roleMutationExpiryReap
	roleMutationUnreadableReap
	roleMutationReset
	roleMutationEpochRewrite
)

type roleClaimSnapshot struct {
	claim RoleClaim
	known bool
}

func knownRoleClaim(claim RoleClaim) roleClaimSnapshot {
	return roleClaimSnapshot{claim: claim, known: true}
}

type roleMutation struct {
	kind       roleMutationKind
	role       string
	revision   uint64
	before     roleClaimSnapshot
	after      roleClaimSnapshot
	epochFloor uint64
	body       []byte
	header     nats.Header
	guard      bus.JetStreamAPI
}

func writeRoleMutation(ctx context.Context, roles bus.KeyValue, mutation roleMutation) (uint64, error) {
	body := mutation.body
	if mutation.after.known && body == nil && mutation.kind != roleMutationReset {
		claim := mutation.after.claim
		if mutation.before.known {
			claim.unknown = mutation.before.claim.unknown
		}
		var err error
		body, err = encodeRoleClaim(claim)
		if err != nil {
			return 0, err
		}
	}
	switch mutation.kind {
	case roleMutationClaim, roleMutationReclaim:
		if mutation.revision == 0 {
			revision, err := bus.CreateIfAbsentKeepingRead(ctx, mutation.guard, "KV_"+roles.Bucket(), "$KV."+roles.Bucket()+"."+mutation.role, roleClaimWriter, func(ctx context.Context) (uint64, error) {
				return roles.UpdateWithin(ctx, mutation.role, body, 0)
			})
			if errors.Is(err, bus.ErrSubjectExists) || errors.Is(err, bus.ErrChangedSinceRead) {
				return 0, fmt.Errorf("%w: %w", err, nats.ErrKeyExists)
			}
			return revision, err
		}
		return roles.UpdateWithin(ctx, mutation.role, body, mutation.revision)
	case roleMutationRenewal, roleMutationAdoption, roleMutationHandback, roleMutationEpochRewrite:
		return roles.UpdateWithin(ctx, mutation.role, body, mutation.revision)
	case roleMutationRelease, roleMutationExpiryReap:
		floor := mutation.epochFloor
		if mutation.before.known {
			floor = max(floor, mutation.before.claim.epochFloor())
		}
		return 0, roles.DeleteWithHeader(ctx, mutation.role, mutation.revision, epochDeleteHeader(floor))
	case roleMutationUnreadableReap:
		return 0, roles.DeleteWithin(ctx, mutation.role, jetstream.LastRevision(mutation.revision))
	case roleMutationReset:
		if !mutation.after.known {
			return roles.DeleteWithHeaderAck(ctx, mutation.role, mutation.revision, mutation.header)
		}
		return roles.UpdateWithin(ctx, mutation.role, body, mutation.revision)
	default:
		return 0, fmt.Errorf("unknown role mutation kind %d", mutation.kind)
	}
}
