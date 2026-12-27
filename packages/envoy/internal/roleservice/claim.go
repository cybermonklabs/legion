package roleservice

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

var errContended = errors.New("another write of the lease came first each time")

func retryAfterMs() uint64 { return uint64(rolelease.RetryAfter.Milliseconds()) }

// Claim gives by the role, or says who holds it.
func (e *Engine) Claim(ctx context.Context, by rolelease.Caller, ask native.RoleClaimRequest) native.RoleClaimAnswer {
	ctx, cancel := context.WithTimeout(ctx, actLimit)
	defer cancel()
	answer, err := e.claim(ctx, by, ask)
	if err != nil {
		e.undecided(ctx, native.RoleCallVerbClaim, ask.Role, err)
		return native.RoleClaimAnswer{Result: native.RoleClaimResultUnavailable, RetryAfterMs: retryAfterMs()}
	}
	return answer
}

func (e *Engine) claim(ctx context.Context, by rolelease.Caller, ask native.RoleClaimRequest) (native.RoleClaimAnswer, error) {
	role, err := rolelease.NewRole(ask.Project, ask.Role)
	if err != nil {
		return native.RoleClaimAnswer{}, err
	}
	for range writeTries {
		f, err := e.read(ctx, role, true)
		if err != nil {
			return native.RoleClaimAnswer{}, err
		}
		decision := rolelease.Claim(rolelease.ClaimInput{Facts: f.Facts, By: by, Ask: ask, Public: e.public(ctx)})
		if decision.Link != nil {
			if err := e.writeLink(ctx, *decision.Link); err != nil {
				return native.RoleClaimAnswer{}, err
			}
		}
		if next := decision.Next; next != nil {
			landed, err := e.writeLease(ctx, *next, f.lease)
			if err != nil {
				return native.RoleClaimAnswer{}, err
			}
			if !landed {
				continue
			}
			e.changed(ctx, f.Lease, *next)
		}
		if decision.DropKey {
			if _, err := e.stores.Links.Delete(ctx, rolelease.SuspendedKey(role), f.key); err != nil {
				e.logger.WarnContext(ctx, "the key of a suspended role stays until the next pass", "role", role.Key(), "error", err)
			}
		}
		return decision.Answer, nil
	}
	return native.RoleClaimAnswer{}, errContended
}

func (e *Engine) changed(ctx context.Context, before, after rolelease.Lease) {
	session := func(l rolelease.Lease) string {
		if l.Holder == nil {
			return ""
		}
		return l.Holder.Session
	}
	if before.Epoch == after.Epoch && session(before) == session(after) {
		return
	}
	e.logger.InfoContext(ctx, "role holder changed", "role", after.Role.Key(),
		"from", session(before), "from_epoch", before.Epoch, "to", session(after), "to_epoch", after.Epoch)
}

// Release gives a role up at once, or hands it back.
func (e *Engine) Release(ctx context.Context, by rolelease.Caller, ask native.RoleReleaseRequest) native.RoleEndAnswer {
	ctx, cancel := context.WithTimeout(ctx, actLimit)
	defer cancel()
	answer, err := e.release(ctx, by, ask)
	if err != nil {
		e.undecided(ctx, native.RoleCallVerbRelease, ask.Role, err)
		return native.RoleEndAnswer{Result: native.RoleEndResultUnavailable, RetryAfterMs: retryAfterMs()}
	}
	return answer
}

func (e *Engine) release(ctx context.Context, by rolelease.Caller, ask native.RoleReleaseRequest) (native.RoleEndAnswer, error) {
	role, err := rolelease.NewRole(ask.Project, ask.Role)
	if err != nil {
		return native.RoleEndAnswer{}, err
	}
	for range writeTries {
		f, err := e.read(ctx, role, true)
		if err != nil {
			return native.RoleEndAnswer{}, err
		}
		decision := rolelease.Release(f.Facts, by, ask.HolderEpoch, ask.Mode)
		if decision.Next == nil {
			return decision.Answer, nil
		}
		if decision.DropKey {
			landed, err := e.stores.Links.Delete(ctx, rolelease.SuspendedKey(role), f.key)
			if err != nil {
				return native.RoleEndAnswer{}, err
			}
			if !landed {
				continue
			}
		}
		landed, err := e.writeLease(ctx, *decision.Next, f.lease)
		if err != nil {
			return native.RoleEndAnswer{}, err
		}
		if landed {
			e.changed(ctx, f.Lease, *decision.Next)
			return decision.Answer, nil
		}
	}
	return native.RoleEndAnswer{}, errContended
}

// ReadHolder says who holds a role.
func (e *Engine) ReadHolder(ctx context.Context, by rolelease.Caller, ask native.RoleLeaseReadRequest) native.RoleLeaseRead {
	ctx, cancel := context.WithTimeout(ctx, actLimit)
	defer cancel()
	role, err := rolelease.NewRole(ask.Project, ask.Role)
	if err == nil {
		var f facts
		if f, err = e.read(ctx, role, false); err == nil {
			return rolelease.ReadHolder(f.Facts, by, e.public(ctx))
		}
	}
	e.undecided(ctx, native.RoleCallVerbRead, ask.Role, err)
	return native.RoleLeaseRead{Result: native.LeaseResultUnavailable, RetryAfterMs: retryAfterMs()}
}
