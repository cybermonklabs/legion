package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/kvwatch"
	"github.com/nats-io/nats.go"
)

func OpenRoleClaims(ctx context.Context, conn *nats.Conn, options ...OpenOption) (*Registry, error) {
	opts := newOpenOpts(options)
	js, err := bus.JetStreamOn(conn, nats.MaxWait(opts.requestWait))
	if err != nil {
		return nil, err
	}
	roleKV, err := bus.OpenKeyValue(ctx, conn, js, bus.RoleClaimBucket)
	if err != nil {
		return nil, err
	}
	r := &Registry{roleKV: roleKV, log: opts.log, now: opts.now, epochNow: opts.epochNow, timers: opts.timers, started: opts.now(), requestWait: opts.requestWait}
	r.subjectGuard = bus.JetStreamAPI{Requests: roleStreamRequests{registry: r}}
	return r, nil
}

type HolderEpochRaise struct {
	Raised     int
	Changed    int
	Unreadable int
	Failures   []error
}

func (r *Registry) RaiseHolderEpochs(ctx context.Context) (HolderEpochRaise, error) {
	var stops kvwatch.ScanStops
	claims, err := r.roleClaimsUntil(stops.Context(ctx), kvwatch.ScanFailOnUnread())
	stops.Wait()
	if err != nil {
		return HolderEpochRaise{}, err
	}
	var result HolderEpochRaise
	fail := func(role string, err error) {
		result.Failures = append(result.Failures, fmt.Errorf("raise role %s's holder epoch: %w", role, err))
	}
	for _, scanned := range claims {
		if scanned.Err != nil {
			result.Unreadable++
			continue
		}
		claim := scanned.Claim
		newEpoch, _, err := r.raiseHolderEpoch(ctx, claim.epochFloor())
		if err != nil {
			fail(scanned.Role, err)
			continue
		}
		raised := claim
		applyRaisedEpoch(&raised, newEpoch)
		data, err := encodeRoleClaim(raised)
		if err != nil {
			fail(scanned.Role, err)
			continue
		}
		viewEpoch := r.roleViewEpoch()
		roles := r.roles()
		revision, answered, err := bus.BoundedOn(ctx, roles, func() (uint64, error) {
			return roles.UpdateWithin(ctx, scanned.Role, data, claim.Revision)
		})
		switch {
		case !answered:
			fail(scanned.Role, err)
		case err == nil:
			r.setOwnRoleHolder(scanned.Role, raised.HolderSessionID, revision, viewEpoch)
			result.Raised++
		case bus.IsCASConflict(err), errors.Is(err, nats.ErrKeyNotFound):
			result.Changed++
		default:
			fail(scanned.Role, err)
		}
	}
	return result, nil
}
