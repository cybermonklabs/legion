package store

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

func OpenRoleClaims(ctx context.Context, conn *nats.Conn, options ...OpenOption) (*Registry, error) {
	opts := newOpenOpts(options)
	js, err := conn.JetStream(nats.MaxWait(opts.requestWait))
	if err != nil {
		return nil, err
	}
	roleKV, err := bus.OpenKeyValue(ctx, conn, js, bus.RoleClaimBucket)
	if err != nil {
		return nil, err
	}
	return &Registry{roleKV: roleKV, log: opts.log, now: opts.now, epochNow: opts.epochNow, timers: opts.timers, openedAt: opts.now(), requestWait: opts.requestWait}, nil
}

type HolderEpochRaise struct {
	Raised     int
	Changed    int
	Unreadable int
	Failed     int
}

func (r *Registry) RaiseHolderEpochs(ctx context.Context) (HolderEpochRaise, error) {
	claims, err := r.roleClaimsUntil(ctx)
	if err != nil {
		return HolderEpochRaise{}, err
	}
	var result HolderEpochRaise
	for _, scanned := range claims {
		if scanned.Err != nil {
			result.Unreadable++
			continue
		}
		claim := scanned.Claim
		newEpoch, _, err := r.raiseHolderEpoch(ctx, claim.epochFloor())
		if err != nil {
			result.Failed++
			continue
		}
		raised := claim
		applyRaisedEpoch(&raised, newEpoch)
		data, err := encodeRoleClaim(raised)
		if err != nil {
			result.Failed++
			continue
		}
		viewEpoch := r.roleViewEpoch()
		roles := r.roles()
		revision, answered, err := bus.BoundedOn(ctx, roles, func() (uint64, error) {
			return writeRoleMutation(ctx, roles, roleMutation{
				kind:       roleMutationEpochRewrite,
				role:       scanned.Role,
				revision:   claim.Revision,
				before:     knownRoleClaim(claim),
				after:      knownRoleClaim(raised),
				epochFloor: claim.epochFloor(),
				body:       data,
			})
		})
		switch {
		case !answered:
			result.Failed++
		case err == nil:
			r.setOwnRoleHolder(scanned.Role, raised.HolderSessionID, revision, viewEpoch)
			result.Raised++
		case bus.IsCASConflict(err), errors.Is(err, nats.ErrKeyNotFound):
			result.Changed++
		default:
			result.Failed++
		}
	}
	return result, nil
}
