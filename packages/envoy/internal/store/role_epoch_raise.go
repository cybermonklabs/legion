package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

// OpenRoleClaims opens the role claim bucket (bus.RoleClaimBucket) alone on conn, as the server
// holds it, for RaiseHolderEpochs: it creates no bucket and no stream, raises no bucket's copies,
// opens no other bucket, starts no watcher and restores nothing, since the raise runs while no
// listener serves the bucket (envoy-listener raise-holder-epochs). A bucket the server does not
// hold ends the open with the error that says so (bus.OpenKeyValue). Of options it reads the
// clocks (WithClock, WithEpochClock, WithTimerClock), the logger (WithLogger) and the request wait
// (WithRequestWait).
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
	return &Registry{roleKV: roleKV, log: opts.log, now: opts.now, epochNow: opts.epochNow, timers: opts.timers, openedAt: opts.now(), requestWait: opts.requestWait}, nil
}

// HolderEpochRaise counts the outcomes of one RaiseHolderEpochs pass over the
// standing claims of the role bucket. Failures joins (errors.Join) the error of
// each raise counted in Failed, each naming its role, so it is non-nil exactly
// when Failed > 0; it is an error rather than a slice so that HolderEpochRaise
// stays comparable.
type HolderEpochRaise struct {
	Raised     int
	Changed    int
	Unreadable int
	Failed     int
	Failures   error
}

// RaiseHolderEpochs gives each standing claim listed by roleClaimsUntil a raise
// in one conditional write: grant_id becomes `<raise>-<same id>` where it
// carried an epoch, else holder_epoch and holder_epoch_grant_id take the raise
// (rising above claim.epochFloor()), and every key of the claim this build does
// not know is written back (encodeRoleClaim). A write
// refused because the claim changed first counts Changed; a record
// DecodeRoleClaim refuses is left untouched and counts Unreadable; a raise
// whose clock wait outlasts ctx or a write that fails otherwise counts Failed,
// and its error goes into Failures.
// Safe to run more than once.
func (r *Registry) RaiseHolderEpochs(ctx context.Context) (HolderEpochRaise, error) {
	claims, err := r.roleClaimsUntil(ctx)
	if err != nil {
		return HolderEpochRaise{}, err
	}
	var (
		result   HolderEpochRaise
		failures []error
	)
	fail := func(role string, err error) {
		result.Failed++
		failures = append(failures, fmt.Errorf("raise role %s's holder epoch: %w", role, err))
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
	result.Failures = errors.Join(failures...)
	return result, nil
}
