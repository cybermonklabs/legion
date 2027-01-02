package roleservice

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// Receipt ends a copy that the holder has handled. A copy that is gone, or that the caller may not see,
// is done too: a caller does not learn that a hidden copy exists.
func (e *Engine) Receipt(ctx context.Context, by rolelease.Caller, ask native.RoleReceiptRequest) native.RoleEndAnswer {
	return e.settle(ctx, by, ask, rolelease.ActReceipt, native.RoleCallVerbReceipt,
		func(ctx context.Context, of rolemailbox.Name, r *reader, ends rolemailbox.Ender, ref rolemailbox.Ref) error {
			_, err := e.mail.Confirm(ctx, of, r, ends, ref)
			return err
		})
}

// Refuse ends a copy that the holder can never take, and tells its sender. It is answered as a receipt.
func (e *Engine) Refuse(ctx context.Context, by rolelease.Caller, ask native.RoleRefuseRequest) native.RoleEndAnswer {
	return e.settle(ctx, by, ask.RoleReceiptRequest, rolelease.ActRefusal, native.RoleCallVerbRefuse,
		func(ctx context.Context, of rolemailbox.Name, r *reader, ends rolemailbox.Ender, ref rolemailbox.Ref) error {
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

type endCopy = func(ctx context.Context, of rolemailbox.Name, r *reader, ends rolemailbox.Ender, ref rolemailbox.Ref) error

func (e *Engine) settle(ctx context.Context, by rolelease.Caller, ask native.RoleReceiptRequest, act rolelease.Act, call string, end endCopy) native.RoleEndAnswer {
	err := e.endCopy(ctx, by, ask, act, end)
	if refusal, ok := errors.AsType[refused](err); ok {
		return native.RoleEndAnswer{Result: string(refusal)}
	}
	if err != nil {
		return native.RoleEndAnswer{Result: native.RoleEndResultUnavailable, RetryAfterMs: e.later(ctx, call, ask.Role, err)}
	}
	return native.RoleEndAnswer{Result: native.RoleEndResultDone}
}

func (e *Engine) endCopy(ctx context.Context, by rolelease.Caller, ask native.RoleReceiptRequest, act rolelease.Act, end endCopy) error {
	role, err := rolelease.NewRole(ask.Project, ask.Role)
	if err != nil {
		return err
	}
	ctx, done, group, err := e.beginOn(ctx, role, false, SideService, SideMoving)
	if err != nil {
		return err
	}
	defer done()
	f, _, seen, err := e.read(ctx, act, group, role)
	if err != nil {
		return err
	}
	r := &reader{Engine: e, facts: f, by: by, epoch: ask.HolderEpoch, may: rolelease.MayAct}
	if act == rolelease.ActRefusal {
		r.may = rolelease.MayDecide
	}
	return end(ctx, rolemailbox.Name(role.Mailbox()), r, e.ender(role, seen.group.note().Side), rolemailbox.Ref{ID: rolemailbox.ID(ask.Copy), Sequence: ask.Seq})
}
