package roleservice

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// Claim gives by the role, or says who holds it.
func (e *Engine) Claim(ctx context.Context, by rolelease.Caller, ask native.RoleClaimRequest) native.RoleClaimAnswer {
	answer, err := afterStop(ctx, e, func() (native.RoleClaimAnswer, error) { return e.claim(ctx, by, ask) })
	if err != nil {
		return native.RoleClaimAnswer{Result: native.RoleClaimResultUnavailable, RetryAfterMs: e.later(ctx, native.RoleCallVerbClaim, ask.Role, err)}
	}
	return answer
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
		f, revision, seen, err := e.read(ctx, rolelease.ActClaim, group, role)
		if err != nil {
			return native.RoleClaimAnswer{}, err
		}
		decision := rolelease.Claim(rolelease.ClaimInput{Facts: f, By: by, Ask: ask, Public: e.public(ctx)})
		if decision.Link != nil {
			landed, err := e.writeLink(ctx, *decision.Link)
			if err != nil {
				return native.RoleClaimAnswer{}, err
			}
			if !landed {
				continue
			}
		}
		stands := f.Lease
		if next := decision.Next; next != nil {
			landed, err := e.writeLease(ctx, *next, revision)
			if err != nil {
				return native.RoleClaimAnswer{}, err
			}
			if !landed {
				continue
			}
			e.changed(ctx, f.Lease, *next)
			stands = *next
		}
		again := false
		switch decision.Answer.Result {
		case native.RoleClaimResultHeld:
			again, err = e.look(ctx, rolelease.ActClaim, seen, stands, decision.Next != nil)
		case native.RoleClaimResultRefused:
			_, err = e.goesOn(ctx, rolelease.ActAnswer, seen)
		}
		if err != nil {
			return native.RoleClaimAnswer{}, err
		}
		if !again {
			return decision.Answer, nil
		}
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
	answer, err := afterStop(ctx, e, func() (native.RoleEndAnswer, error) { return e.release(ctx, by, ask) })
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
		f, revision, seen, err := e.read(ctx, rolelease.ActRelease, group, role)
		if err != nil {
			return native.RoleEndAnswer{}, err
		}
		decision := rolelease.Release(f, by, ask.HolderEpoch, ask.Mode)
		if decision.Next == nil {
			_, err := e.goesOn(ctx, rolelease.ActAnswer, seen)
			return decision.Answer, err
		}
		landed, err := e.writeLease(ctx, *decision.Next, revision)
		if err != nil {
			return native.RoleEndAnswer{}, err
		}
		if !landed {
			continue
		}
		e.changed(ctx, f.Lease, *decision.Next)
		again, err := e.look(ctx, rolelease.ActRelease, seen, *decision.Next, true)
		if err != nil {
			return native.RoleEndAnswer{}, err
		}
		if !again {
			return decision.Answer, nil
		}
	}
	return native.RoleEndAnswer{}, errContended
}

// ReadHolder says who holds a role. It is ErrListenerServes if a listener has to say it.
func (e *Engine) ReadHolder(ctx context.Context, by rolelease.Caller, ask native.RoleLeaseReadRequest) (native.RoleLeaseRead, error) {
	answer, err := afterStop(ctx, e, func() (native.RoleLeaseRead, error) { return e.readHolder(ctx, by, ask) })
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
	f, _, _, err := e.read(ctx, rolelease.ActReadHolder, group, role)
	if err != nil {
		return native.RoleLeaseRead{}, err
	}
	return rolelease.ReadHolder(f, by, e.public(ctx)), nil
}
