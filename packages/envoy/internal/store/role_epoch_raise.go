package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

// HolderEpochRaise counts the outcomes of one RaiseHolderEpochs pass over the
// standing claims of the role bucket.
type HolderEpochRaise struct {
	Raised     int
	Changed    int
	Unreadable int
	Failed     int
}

// RaiseHolderEpochs gives each standing claim listed by roleClaimsUntil a raise
// in one conditional write: grant_id becomes `<raise>-<same id>` where it
// carried an epoch, else holder_epoch takes the raise. A write refused because
// the claim changed first counts Changed; a record DecodeRoleClaim refuses is
// left untouched and counts Unreadable; a raise whose clock wait outlasts ctx
// or a write that fails otherwise counts Failed. Safe to run more than once.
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
		newEpoch, _, err := r.raiseHolderEpoch(ctx, claim.HolderEpoch())
		if err != nil {
			result.Failed++
			continue
		}
		raised := claim
		applyRaisedEpoch(&raised, newEpoch)
		data, err := json.Marshal(raised)
		if err != nil {
			result.Failed++
			continue
		}
		viewEpoch := r.roleViewEpoch()
		roles := r.roles()
		revision, answered, err := bus.Bounded(ctx, roles.Conn(), func() (uint64, error) {
			return roles.Update(scanned.Role, data, claim.Revision)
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
