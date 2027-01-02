package roleservice

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// Claim gives by the role, or says who holds it. A session's own claim of a role that a listener serves waits
// laterBeforeLeases; one that a listener passed on waits as every other unavailable answer.
func (e *Engine) Claim(ctx context.Context, by rolelease.Caller, ask native.RoleClaimRequest) native.RoleClaimAnswer {
	answer, err := e.claim(ctx, by, ask)
	if err == nil {
		return answer
	}
	wait := e.later(ctx, native.RoleCallVerbClaim, ask.Role, err)
	if errors.Is(err, ErrListenerServes) && by.Context != "" {
		wait = uint64(laterBeforeLeases.Milliseconds())
	}
	return native.RoleClaimAnswer{Result: native.RoleClaimResultUnavailable, RetryAfterMs: wait}
}

func (e *Engine) claim(ctx context.Context, by rolelease.Caller, ask native.RoleClaimRequest) (native.RoleClaimAnswer, error) {
	role, err := rolelease.NewRole(ask.Project, ask.Role)
	if err != nil {
		return native.RoleClaimAnswer{}, err
	}
	ctx, end, group, err := e.begin(ctx, role, true)
	if err != nil {
		return native.RoleClaimAnswer{}, err
	}
	defer end()
	for range writeTries {
		f, err := e.read(ctx, group, role, true)
		if err != nil {
			return native.RoleClaimAnswer{}, err
		}
		decision := rolelease.Claim(rolelease.ClaimInput{Facts: f.Facts, By: by, Ask: ask, Public: e.public(ctx)})
		if decision.Link != nil {
			landed, err := e.writeLink(ctx, *decision.Link)
			if err != nil {
				return native.RoleClaimAnswer{}, err
			}
			if !landed {
				continue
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
	answer, err := e.release(ctx, by, ask)
	if err != nil {
		return native.RoleEndAnswer{Result: native.RoleEndResultUnavailable, RetryAfterMs: e.later(ctx, native.RoleCallVerbRelease, ask.Role, err)}
	}
	return answer
}

func (e *Engine) release(ctx context.Context, by rolelease.Caller, ask native.RoleReleaseRequest) (native.RoleEndAnswer, error) {
	role, err := rolelease.NewRole(ask.Project, ask.Role)
	if err != nil {
		return native.RoleEndAnswer{}, err
	}
	ctx, end, group, err := e.begin(ctx, role, true)
	if err != nil {
		return native.RoleEndAnswer{}, err
	}
	defer end()
	for range writeTries {
		f, err := e.read(ctx, group, role, true)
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

// ReadHolder says who holds a role. It is ErrListenerServes if a listener has to say it.
func (e *Engine) ReadHolder(ctx context.Context, by rolelease.Caller, ask native.RoleLeaseReadRequest) (native.RoleLeaseRead, error) {
	answer, err := e.readHolder(ctx, by, ask)
	switch {
	case errors.Is(err, ErrListenerServes):
		return native.RoleLeaseRead{}, ErrListenerServes
	case err != nil:
		return native.RoleLeaseRead{Result: native.LeaseResultUnavailable, RetryAfterMs: e.later(ctx, native.RoleCallVerbRead, ask.Role, err)}, nil
	}
	return answer, nil
}

func (e *Engine) readHolder(ctx context.Context, by rolelease.Caller, ask native.RoleLeaseReadRequest) (native.RoleLeaseRead, error) {
	role, err := rolelease.NewRole(ask.Project, ask.Role)
	if err != nil {
		return native.RoleLeaseRead{}, err
	}
	ctx, end, group, err := e.begin(ctx, role, false)
	if err != nil {
		return native.RoleLeaseRead{}, err
	}
	defer end()
	f, err := e.read(ctx, group, role, false)
	if err != nil {
		return native.RoleLeaseRead{}, err
	}
	return rolelease.ReadHolder(f.Facts, by, e.public(ctx)), nil
}
