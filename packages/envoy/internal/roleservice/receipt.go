package roleservice

import (
	"context"
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/internal/rolemailbox"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/rolelease"
)

// Receipt ends a copy that the holder has handled. A copy that is gone, or that the caller may not see,
// is done too: a caller does not learn that a hidden copy exists.
func (e *Engine) Receipt(ctx context.Context, by rolelease.Caller, ask native.RoleReceiptRequest) native.RoleEndAnswer {
	return e.settle(ctx, by, ask, native.RoleCallVerbReceipt, endedByReceipt,
		func(ctx context.Context, role rolelease.Role, r *reader, ref rolemailbox.Ref) (bool, error) {
			return e.mail.Confirm(ctx, rolemailbox.Name(role.Mailbox()), r, ref)
		})
}

// Refuse ends a copy that the holder can never take, and tells its sender. It is answered as a receipt.
func (e *Engine) Refuse(ctx context.Context, by rolelease.Caller, ask native.RoleRefuseRequest) native.RoleEndAnswer {
	return e.settle(ctx, by, ask.RoleReceiptRequest, native.RoleCallVerbRefuse, endedByRefusal,
		func(ctx context.Context, role rolelease.Role, r *reader, ref rolemailbox.Ref) (bool, error) {
			return e.mail.Refuse(ctx, rolemailbox.Name(role.Mailbox()), r, e.ender(role), ref, loggedCase(ask.Reason))
		})
}

func loggedCase(reason native.DeadLetterReason) string {
	if native.KnownRefusalCase(reason.Case) {
		return reason.Case
	}
	return "other"
}

type endCopy = func(ctx context.Context, role rolelease.Role, r *reader, ref rolemailbox.Ref) (bool, error)

func (e *Engine) settle(ctx context.Context, by rolelease.Caller, ask native.RoleReceiptRequest, call, how string, end endCopy) native.RoleEndAnswer {
	ended, err := e.endCopy(ctx, by, ask, end)
	if refusal, ok := errors.AsType[refused](err); ok {
		return native.RoleEndAnswer{Result: string(refusal)}
	}
	if err != nil {
		return native.RoleEndAnswer{Result: native.RoleEndResultUnavailable, RetryAfterMs: e.later(ctx, call, ask.Role, err)}
	}
	if ended {
		e.signals.ended.Inc(how)
	}
	return native.RoleEndAnswer{Result: native.RoleEndResultDone}
}

func (e *Engine) endCopy(ctx context.Context, by rolelease.Caller, ask native.RoleReceiptRequest, end endCopy) (bool, error) {
	role, err := rolelease.NewRole(ask.Project, ask.Role)
	if err != nil {
		return false, err
	}
	ctx, done, group, err := e.begin(ctx, role, false)
	if err != nil {
		return false, err
	}
	defer done()
	f, err := e.read(ctx, group, role, false)
	if err != nil {
		return false, err
	}
	return end(ctx, role, &reader{Engine: e, facts: f, by: by, epoch: ask.HolderEpoch}, rolemailbox.Ref{ID: rolemailbox.ID(ask.Copy), Sequence: ask.Seq})
}
