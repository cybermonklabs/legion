package roleservice

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

var errNoHolder = errors.New("no listener says who holds the role")

// AtListener asks a listener who holds a role, for the caller of a receipt or a refusal. Its answer is unavailable
// while no listener says it.
type AtListener func(ctx context.Context, ask native.RoleLeaseReadRequest) native.RoleLeaseRead

// Receipt ends a copy that the holder has handled. A copy that is gone, or that the caller may not see,
// is done too: a caller does not learn that a hidden copy exists.
//
// A copy that was given out before the group went to a listener still lies here, and no listener can end it. So a
// receipt is taken then too, from the holder that listener names.
func (e *Engine) Receipt(ctx context.Context, by rolelease.Caller, ask native.RoleReceiptRequest, listener AtListener) native.RoleEndAnswer {
	return e.settle(ctx, by, ask, listener, rolelease.ActReceipt, native.RoleCallVerbReceipt,
		func(ctx context.Context, of rolemailbox.Name, r rolemailbox.Reader, ends rolemailbox.Ender, ref rolemailbox.Ref) error {
			_, err := e.mail.Confirm(ctx, of, r, ends, ref)
			return err
		})
}

// Refuse ends a copy that the holder can never take, and tells its sender. It is answered as a receipt.
func (e *Engine) Refuse(ctx context.Context, by rolelease.Caller, ask native.RoleRefuseRequest, listener AtListener) native.RoleEndAnswer {
	return e.settle(ctx, by, ask.RoleReceiptRequest, listener, rolelease.ActRefusal, native.RoleCallVerbRefuse,
		func(ctx context.Context, of rolemailbox.Name, r rolemailbox.Reader, ends rolemailbox.Ender, ref rolemailbox.Ref) error {
			_, err := e.mail.Refuse(ctx, of, r, ends, ref, loggedCase(ask.Reason))
			return err
		})
}

func loggedCase(reason native.DeadLetterReason) string {
	if native.KnownRefusalCase(reason.Case) {
		return reason.Case
	}
	return "other"
}

type endCopy = func(ctx context.Context, of rolemailbox.Name, r rolemailbox.Reader, ends rolemailbox.Ender, ref rolemailbox.Ref) error

func (e *Engine) settle(ctx context.Context, by rolelease.Caller, ask native.RoleReceiptRequest, listener AtListener, act rolelease.Act, call string, end endCopy) native.RoleEndAnswer {
	_, err := afterStop(ctx, e, func() (struct{}, error) { return struct{}{}, e.endCopy(ctx, by, ask, listener, act, end) })
	if refusal, ok := errors.AsType[refused](err); ok {
		return native.RoleEndAnswer{Result: string(refusal)}
	}
	if err != nil {
		return native.RoleEndAnswer{Result: native.RoleEndResultUnavailable, RetryAfterMs: e.later(ctx, call, ask.Role, err)}
	}
	return native.RoleEndAnswer{Result: native.RoleEndResultDone}
}

func (e *Engine) endCopy(ctx context.Context, by rolelease.Caller, ask native.RoleReceiptRequest, listener AtListener, act rolelease.Act, end endCopy) error {
	role, err := rolelease.NewRole(ask.Project, ask.Role)
	if err != nil {
		return err
	}
	ctx, done, group, err := e.beginOn(ctx, role, false, SideService, SideMoving, SideListener)
	if err != nil {
		return err
	}
	defer done()
	f, _, seen, err := e.read(ctx, act, group, role)
	if err != nil {
		return err
	}
	own := &reader{Engine: e, facts: f, by: by, epoch: ask.HolderEpoch, may: rolelease.MayAct}
	if act == rolelease.ActRefusal {
		own.may = rolelease.MayDecide
	}
	var r rolemailbox.Reader = own
	ends := e.ender(role, seen.group.note().Side)
	if seen.group.Side == SideListener {
		left := leftCopy{reader: own, Ender: ends, listener: listener}
		r, ends = left, left
	}
	return end(ctx, rolemailbox.Name(role.Mailbox()), r, ends, rolemailbox.Ref{ID: rolemailbox.ID(ask.Copy), Sequence: ask.Seq})
}

type leftCopy struct {
	*reader
	rolemailbox.Ender
	listener AtListener
}

// MayAct leaves the holder to Decide, which comes only to a copy that is still there. A copy that is gone is done
// without a listener.
func (leftCopy) MayAct(context.Context) error { return nil }

func (l leftCopy) Decide(ctx context.Context, c rolemailbox.Copy, how rolemailbox.End) (rolemailbox.End, error) {
	role := l.facts.Lease.Role
	switch said := l.listener(ctx, native.RoleLeaseReadRequest{Role: role.Name, Project: role.Project}); said.Result {
	case native.LeaseResultLease:
		if said.Holder == nil || said.Holder.Session != l.by.Session || said.HolderEpoch != l.epoch {
			return rolemailbox.End{}, refused(native.RoleEndResultSuperseded)
		}
		return l.Ender.Decide(ctx, c, how)
	case native.LeaseResultNoLease:
		return rolemailbox.End{}, refused(native.RoleEndResultClaimAgain)
	}
	return rolemailbox.End{}, errNoHolder
}
