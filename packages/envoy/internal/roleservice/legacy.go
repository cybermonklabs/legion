package roleservice

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleservice/generation"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

var errNoSourceSession = errors.New("roleservice: kept send names no source session for its expiry notice")

func (e *Engine) admitAction(ctx context.Context, started generation.Result, key string, send rolelease.CanonicalSend, mode rolelease.SendMode, item contracts.Envelope) (rolelease.SendRecord, rolelease.Batch, error) {
	holder, err := e.cfg.Legacy(ctx, send.Role)
	if err != nil {
		return rolelease.SendRecord{}, rolelease.Batch{}, err
	}
	if mode == rolelease.ModeOrdinary && (send.SenderKind == rolelease.CallerSession || send.SenderKind == rolelease.CallerOperator) && (holder == nil || holder.State != rolelease.HolderLive) && bus.ClassifyKeptCopy(item) == bus.KeptCopyUnanswered {
		return rolelease.SendRecord{}, rolelease.Batch{}, errNoSourceSession
	}
	action := rolelease.LegacySend{Send: send, Mode: mode, Kind: rolelease.ActionKeep, Target: bus.KeptRoleSubject(send.Role), Holder: holder, MessageID: bus.KeptMsgID(bus.MsgIDKey(item).String(), send.Role)}
	var forward *rolelease.ForwardRead
	if holder != nil && holder.State == rolelease.HolderLive {
		action.Kind, action.Target = rolelease.ActionForward, contracts.LegacyAgentSubject(holder.Session)
		key := contracts.RoleForwardDedupeKey(item, holder.Session)
		action.MessageID = bus.ForwardMsgID(key, action.Target)
		forward, err = e.forward(ctx, started.Copy.Body.Generation)
		if err != nil {
			return rolelease.SendRecord{}, rolelease.Batch{}, err
		}
		if forward.Record.Switched() {
			return rolelease.SendRecord{}, rolelease.Batch{}, errors.New("roleservice: switched forward requires the shared forward-digest builder")
		}
	}
	return rolelease.AdmitLegacyAction(key, action, forward)
}

func executeRequest(key string, record rolelease.SendRecord, action rolelease.ExecutorAction) (native.RoleExecuteRequest, error) {
	info, err := rolelease.ParseKey(key)
	if err != nil {
		return native.RoleExecuteRequest{}, err
	}
	digest, err := rolelease.RecordDigest(record)
	if err != nil {
		return native.RoleExecuteRequest{}, err
	}
	a := record.Action
	request := native.RoleExecuteRequest{AdmissionKey: key, Generation: info.Generation, PublicationID: record.PublicationID, Role: record.Role, Project: record.Project, OriginSubject: record.OriginSubject, PublicationDigest: digest.String(), StatedSender: record.StatedSender, SenderKind: string(record.SenderKind), CreatedAt: record.CreatedAt, Deadline: action.Deadline, Kind: string(a.Kind), Target: action.Target, Envelope: action.Envelope, MessageID: a.MessageID, MsgID: action.MsgID, DeliveryMode: string(a.Mode), IDForm: string(a.IDForm), NonceSuffix: a.NonceSuffix}
	if h := a.Holder; h != nil {
		request.Holder = &native.RoleActionHolder{Session: h.Session, Process: h.Process, HolderState: string(h.State)}
	}
	if _, err := native.EncodeRoleExecuteRequest(request); err != nil {
		return native.RoleExecuteRequest{}, err
	}
	return request, nil
}

func (e *Engine) execute(ctx context.Context, started generation.Result, key string, cause rolelease.ExecutionCause) error {
	var previous string
	for range 2 {
		read, found, err := e.get(ctx, key)
		if err != nil {
			return err
		}
		if !found {
			return rolelease.ErrNotFound
		}
		record, err := admission(read)
		if err != nil {
			return err
		}
		action, err := rolelease.DecideExecution(record, rolelease.ExecutionContext{Cause: cause, Now: e.cfg.Clock.Now(), LegacyRoleRoute: e.cfg.LegacyRoleRoute, StoreTimeout: e.cfg.StoreTimeout})
		if err != nil || action == nil {
			return err
		}
		if action.MsgID == previous {
			return nil
		}
		request, err := executeRequest(key, record, *action)
		if err != nil {
			return err
		}
		if request.Generation != started.Copy.Body.Generation {
			return ErrUnavailable
		}
		if err := e.right(ctx, started, read.Revision); err != nil {
			return err
		}
		previous = action.MsgID
		err = e.cfg.Execute(ctx, request)
		if err != nil {
			if errors.Is(err, ErrNoExecutor) {
				return nil
			}
			current, found, getErr := e.get(ctx, key)
			if getErr != nil {
				return getErr
			}
			if !found {
				return rolelease.ErrNotFound
			}
			next, getErr := admission(current)
			if getErr != nil {
				return getErr
			}
			if next.State == rolelease.SendAccepting && openAction(next) {
				_, batch, writeErr := rolelease.RecordUncertain(key, current)
				if writeErr != nil {
					return writeErr
				}
				return e.apply(e.retryUncertain(ctx, started, key), started, batch)
			}
			return err
		}
	}
	return nil
}
