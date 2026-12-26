package roleservice

import (
	"context"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// HandleRead returns only a confirmed public lease reading within the verified project scope.
func (e *Engine) HandleRead(ctx context.Context, caller Caller, request native.RoleLeaseReadRequest) (native.RoleLeaseRead, error) {
	ctx, cancel := e.operation(ctx, time.Second)
	defer cancel()
	allowed, err := e.projects(ctx, caller, request.Project)
	if err != nil {
		return native.RoleLeaseRead{}, unavailableError(err)
	}
	if !slices.Contains(allowed, request.Project) {
		return native.RoleLeaseRead{}, &RequestError{Status: 403, Message: "role read is outside the verified project scope"}
	}
	role, err := roleKey(request.Project, request.Role)
	if err != nil {
		return native.RoleLeaseRead{}, &RequestError{Status: 400, Message: err.Error()}
	}
	started, err := e.serving(ctx)
	if err != nil {
		return native.RoleLeaseRead{}, unavailableError(err)
	}
	record, err := rolelease.ReadRoleRecord(ctx, e.cfg.Store, started.Copy.Body.Generation, role)
	if err != nil {
		return native.RoleLeaseRead{}, unavailableError(err)
	}
	public, active := record.Public()
	if err := e.right(ctx, started, record.Revision); err != nil {
		return native.RoleLeaseRead{}, unavailableError(err)
	}
	if public == rolelease.PublicNoLease {
		return native.RoleLeaseRead{Result: native.LeaseResultNoLease}, nil
	}
	if public != rolelease.PublicLeased || active == nil {
		return native.RoleLeaseRead{}, ErrUnavailable
	}
	answer := native.RoleLeaseRead{Result: native.LeaseResultLease, HolderGeneration: active.Pair.Generation, HolderEpoch: active.Pair.Count, ServingSide: native.ServingSide(active.Side)}
	if h := active.Holder; h != nil {
		state, err := rolelease.HolderStateOf(ctx, *h, e.cfg.Presence, e.cfg.Clock.Now())
		if err != nil {
			return native.RoleLeaseRead{}, unavailableError(err)
		}
		answer.Holder = &native.RoleLeaseHolder{Session: h.Session, ClientInstanceID: h.ClientInstanceID, HolderState: native.HolderState(state)}
	}
	if _, err := native.EncodeRoleLeaseRead(answer); err != nil {
		return native.RoleLeaseRead{}, unavailableError(err)
	}
	if err := e.right(ctx, started, record.Revision); err != nil {
		return native.RoleLeaseRead{}, unavailableError(err)
	}
	return answer, nil
}
