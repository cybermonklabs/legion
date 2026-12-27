package roleservice

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func controlCallbackAnswer(outcome string) (native.RoleCompletionAnswer, error) {
	return native.RoleCompletionAnswer{Outcome: outcome}, nil
}

func controlCallbackCaller(caller Caller, authority native.RoleRequestAuthority) bool {
	return caller.Outer.Kind == native.RoleCallerListener && caller.Effective.Kind == native.RoleCallerListener &&
		caller.Outer.Identity != "" && caller.Outer.Identity == caller.Effective.Identity && caller.Effective.Session == "" &&
		caller.Effective.Scope.Scope == native.RoleScopeAll && caller.Effective.Scope.MaySend() &&
		authority.Delegated == nil && authority.Ceiling != nil && authority.Ceiling.Scope == native.RoleScopeAll && authority.Ceiling.MaySend()
}

func controlCallbackExecutor(caller Caller, instance string) rolelease.ExecutorIdentity {
	return rolelease.ExecutorIdentity{Kind: rolelease.CallerListener, Identity: caller.Effective.Identity, Process: instance}
}

func controlCallbackVerified(caller Caller) rolelease.VerifiedCaller {
	return rolelease.VerifiedCaller{Kind: rolelease.CallerListener, Identity: caller.Effective.Identity}
}

func controlStateKey(kind rolelease.Kind, generation uint64, role, id string) (string, error) {
	info := rolelease.KeyInfo{Kind: kind, Generation: generation, Role: role}
	if kind == rolelease.KindAdmission {
		info.IDHash = id
	} else {
		info.OperationID = id
	}
	return rolelease.FormatKey(info)
}

func (e *Engine) controlAdmission(ctx context.Context, generation uint64, role, id string) (*rolelease.ControlClaim, rolelease.ControlRecord, error) {
	key, err := controlStateKey(rolelease.KindAdmission, generation, "", id)
	if err != nil {
		return nil, rolelease.ControlRecord{}, err
	}
	read, found, err := e.get(ctx, key)
	if err != nil || !found {
		return nil, rolelease.ControlRecord{}, ErrUnavailable
	}
	if read.Key != key || read.Revision == 0 || read.UpTo < read.Revision {
		return nil, rolelease.ControlRecord{}, ErrUnavailable
	}
	decoded, err := rolelease.DecodeAdmissionRecord(key, read.Value)
	if err != nil {
		return nil, rolelease.ControlRecord{}, unavailableError(err)
	}
	if decoded.Control == nil {
		return nil, rolelease.ControlRecord{}, rolelease.ErrAdmissionReuse
	}
	record := *decoded.Control
	if err := rolelease.CheckControlRequest(decoded, rolelease.ControlRequest{
		ID: record.ID, Command: record.Command, Digest: record.Digest, Owner: record.Owner,
		Scope: record.Scope, Role: role, AttemptID: record.AttemptID,
	}); err != nil {
		return nil, rolelease.ControlRecord{}, err
	}
	return &rolelease.ControlClaim{Key: key, Read: read, At: e.cfg.Clock.Now()}, record, nil
}

func (e *Engine) controlHead(ctx context.Context, generation uint64, role string) (rolelease.Entry, *rolelease.ControlHead, error) {
	key, err := controlStateKey(rolelease.KindControlHead, generation, role, "")
	if err != nil {
		return rolelease.Entry{}, nil, err
	}
	read, found, err := e.get(ctx, key)
	if err != nil {
		return rolelease.Entry{}, nil, err
	}
	if !found {
		if absent, err := e.cfg.Store.Absent(ctx, key); err != nil || !absent {
			return rolelease.Entry{}, nil, ErrUnavailable
		}
		return read, nil, nil
	}
	if read.Key != key || read.Revision == 0 || read.UpTo < read.Revision {
		return rolelease.Entry{}, nil, ErrUnavailable
	}
	head, err := rolelease.DecodeControlHead(key, read.Value)
	return read, &head, err
}

func (e *Engine) controlOperations(ctx context.Context, generation uint64, role string, read rolelease.Entry, head *rolelease.ControlHead, minimum uint64, clearing bool) ([]rolelease.LiveOperation, uint64, error) {
	key, err := controlStateKey(rolelease.KindControlHead, generation, role, "")
	if err != nil {
		return nil, 0, err
	}
	listing, err := e.cfg.Store.List(ctx, key, key+".>")
	if err != nil {
		return nil, 0, err
	}
	if !listingMeetsOrder(listing, max(minimum, read.UpTo, read.Revision, listing.LastSequence)) {
		return nil, 0, ErrUnavailable
	}
	operations := make([]rolelease.LiveOperation, 0, len(listing.Entries))
	var counted uint64
	headListed, clearingListed := false, false
	for _, entry := range listing.Entries {
		info, err := rolelease.ParseKey(entry.Key)
		if err != nil || info.Generation != generation || info.Role != role || entry.Revision == 0 || entry.Revision > entry.UpTo {
			return nil, 0, ErrUnavailable
		}
		if entry.Key == key {
			headListed = true
			if entry.Deleted != (head == nil) || entry.Revision != read.Revision || !bytes.Equal(entry.Value, read.Value) {
				return nil, 0, ErrUnavailable
			}
			continue
		}
		if info.Kind != rolelease.KindControlOperation {
			return nil, 0, ErrUnavailable
		}
		if entry.Deleted {
			continue
		}
		operation, err := rolelease.DecodeControlOperation(entry.Key, entry.Value)
		if err != nil || head == nil {
			return nil, 0, ErrUnavailable
		}
		if operation.Kind == rolelease.ControlOperationClearingReset {
			if head.Clearing != operation.ID || clearingListed {
				return nil, 0, ErrUnavailable
			}
			clearingListed = true
		} else {
			counted++
		}
		live := rolelease.LiveOperation{Key: entry.Key, Revision: entry.Revision, Operation: operation}
		if (clearing || operation.ID == head.Clearing) && e.cfg.ControlEnded != nil {
			ended, err := e.cfg.ControlEnded(ctx, entry, operation)
			live.Ended = err == nil && ended
		}
		operations = append(operations, live)
	}
	if head != nil && (!headListed || counted != head.Open || (head.Clearing != "") != clearingListed) {
		return nil, 0, ErrUnavailable
	}
	return operations, listing.LastSequence, nil
}

// HandleControlStart grants one legacy act only after its canonical start batch is acknowledged.
func (e *Engine) HandleControlStart(ctx context.Context, caller Caller, request native.RoleControlStartRequest) (native.RoleCompletionAnswer, error) {
	if !controlCallbackCaller(caller, request.Authority) {
		return controlCallbackAnswer(native.RoleCompletionAnswerRefused)
	}
	if _, err := native.EncodeRoleCompletionMessage(native.RoleCompletionMessage{ControlStart: &request}); err != nil {
		return controlCallbackAnswer(native.RoleCompletionAnswerRefused)
	}
	ctx, cancel := e.operation(ctx, time.Second)
	defer cancel()
	started, err := e.serving(ctx)
	if err != nil || request.Generation != started.Copy.Body.Generation || e.cfg.ControlLimit == 0 || e.cfg.ControlLimit > 1000 {
		return controlCallbackAnswer(native.RoleCompletionAnswerUnavailable)
	}
	for range 4 {
		var claim *rolelease.ControlClaim
		if request.Kind == native.RoleControlKindControl {
			var record rolelease.ControlRecord
			claim, record, err = e.controlAdmission(ctx, request.Generation, request.Role, request.OperationID)
			if err != nil {
				if errors.Is(err, ErrUnavailable) {
					return controlCallbackAnswer(native.RoleCompletionAnswerUnavailable)
				}
				return controlCallbackAnswer(native.RoleCompletionAnswerRefused)
			}
			if record.ClosedBy != "" || record.State == rolelease.ControlNeverExecuted {
				if err := e.right(ctx, started, claim.Read.UpTo); err != nil {
					return controlCallbackAnswer(native.RoleCompletionAnswerUnavailable)
				}
				return controlCallbackAnswer(native.RoleCompletionAnswerClosed)
			}
			if record.State != rolelease.ControlDispatched {
				return controlCallbackAnswer(native.RoleCompletionAnswerRefused)
			}
		}
		read, head, err := e.controlHead(ctx, request.Generation, request.Role)
		if err != nil {
			return controlCallbackAnswer(native.RoleCompletionAnswerUnavailable)
		}
		var minimum uint64
		if claim != nil {
			minimum = max(claim.Read.UpTo, claim.Read.Revision)
		}
		operations, upTo, err := e.controlOperations(ctx, request.Generation, request.Role, read, head, minimum, request.Kind == native.RoleControlKindClearingReset)
		if err != nil {
			return controlCallbackAnswer(native.RoleCompletionAnswerUnavailable)
		}
		if head != nil && head.Closed != "" && request.Kind == native.RoleControlKindControl {
			if err := e.right(ctx, started, max(read.UpTo, minimum)); err != nil {
				return controlCallbackAnswer(native.RoleCompletionAnswerUnavailable)
			}
			return controlCallbackAnswer(native.RoleCompletionAnswerClosed)
		}
		batch, err := rolelease.DecideControlStart(rolelease.ControlStart{
			Generation: request.Generation, Role: request.Role, Head: head, HeadRevision: read.Revision,
			Operations: operations, OperationsUpTo: upTo, NCtl: e.cfg.ControlLimit,
			Operation: rolelease.ControlOperation{ID: request.OperationID, Kind: rolelease.ControlOperationKind(request.Kind), Executor: request.ExecutorAttempt, Clears: request.Clears},
			Caller:    controlCallbackVerified(caller), Instance: request.Instance, Claim: claim,
		})
		if err != nil {
			if errors.Is(err, rolelease.ErrControlUnavailable) {
				return controlCallbackAnswer(native.RoleCompletionAnswerUnavailable)
			}
			if errors.Is(err, rolelease.ErrControlClosed) {
				return controlCallbackAnswer(native.RoleCompletionAnswerClosed)
			}
			return controlCallbackAnswer(native.RoleCompletionAnswerRefused)
		}
		if err := e.apply(ctx, started, batch); err != nil {
			if errors.Is(err, rolelease.ErrConditionFailed) {
				continue
			}
			return controlCallbackAnswer(native.RoleCompletionAnswerUnavailable)
		}
		return controlCallbackAnswer(native.RoleCompletionAnswerAccepted)
	}
	return controlCallbackAnswer(native.RoleCompletionAnswerUnavailable)
}

func (e *Engine) controlOperation(ctx context.Context, generation uint64, role, id string) (rolelease.Entry, rolelease.OperationRead, error) {
	key, err := controlStateKey(rolelease.KindControlOperation, generation, role, id)
	if err != nil {
		return rolelease.Entry{}, rolelease.OperationRead{}, err
	}
	read, found, err := e.get(ctx, key)
	if err != nil {
		return rolelease.Entry{}, rolelease.OperationRead{}, err
	}
	if !found {
		return read, rolelease.OperationRead{Key: key, Absent: true}, nil
	}
	if read.Key != key || read.Revision == 0 || read.UpTo < read.Revision {
		return rolelease.Entry{}, rolelease.OperationRead{}, ErrUnavailable
	}
	operation, err := rolelease.DecodeControlOperation(key, read.Value)
	if err != nil {
		return rolelease.Entry{}, rolelease.OperationRead{}, err
	}
	return read, rolelease.OperationRead{Key: key, Revision: read.Revision, Operation: operation, Found: true}, nil
}

// HandleControlResult records a real result and applies exactly the canonical result batch.
func (e *Engine) HandleControlResult(ctx context.Context, caller Caller, request native.RoleControlResultRequest) (native.RoleCompletionAnswer, error) {
	if !controlCallbackCaller(caller, request.Authority) {
		return controlCallbackAnswer(native.RoleCompletionAnswerRefused)
	}
	encoded, err := native.EncodeRoleCompletionMessage(native.RoleCompletionMessage{ControlResult: &request})
	if err != nil {
		return controlCallbackAnswer(native.RoleCompletionAnswerRefused)
	}
	ctx, cancel := e.operation(ctx, time.Second)
	defer cancel()
	started, err := e.serving(ctx)
	if err != nil || request.Generation > started.Copy.Body.Generation {
		return controlCallbackAnswer(native.RoleCompletionAnswerUnavailable)
	}
	digest := sha256.Sum256(encoded)
	work := retryWork{id: "control-result:" + caller.Effective.Identity + ":" + hex.EncodeToString(digest[:]), run: func(ctx context.Context) error {
		answer, err := e.HandleControlResult(ctx, caller, request)
		if err != nil {
			return err
		}
		if answer.Outcome == native.RoleCompletionAnswerUnavailable {
			return ErrUnavailable
		}
		return nil
	}}
	ctx = e.retrying(ctx, work, true)
	for range 4 {
		input := rolelease.ControlResultInput{
			Generation: started.Copy.Body.Generation, Role: request.Role, Executor: request.ExecutorAttempt,
			Caller: controlCallbackVerified(caller), Instance: request.Instance, Result: request.Result,
			Attempt: rolelease.ControlAttempt{ID: request.AttemptID, Executor: controlCallbackExecutor(caller, request.Instance)},
		}
		var observed uint64
		if request.Kind == native.RoleControlKindControl {
			claim, record, err := e.controlAdmission(ctx, input.Generation, request.Role, request.OperationID)
			if err != nil {
				if errors.Is(err, ErrUnavailable) {
					return controlCallbackAnswer(native.RoleCompletionAnswerUnavailable)
				}
				return controlCallbackAnswer(native.RoleCompletionAnswerRefused)
			}
			if record.StartedBy == nil || *record.StartedBy != input.Attempt.Executor || record.AttemptID != request.AttemptID {
				return controlCallbackAnswer(native.RoleCompletionAnswerRefused)
			}
			input.Claim, observed = claim, max(claim.Read.Revision, claim.Read.UpTo)
		}
		opRead, operation, err := e.controlOperation(ctx, input.Generation, request.Role, request.OperationID)
		if err != nil {
			return controlCallbackAnswer(native.RoleCompletionAnswerUnavailable)
		}
		observed = max(observed, opRead.UpTo, opRead.Revision)
		input.Operation = operation
		if operation.Found {
			if operation.Operation.Kind != rolelease.ControlOperationKind(request.Kind) {
				return controlCallbackAnswer(native.RoleCompletionAnswerRefused)
			}
			headRead, head, err := e.controlHead(ctx, input.Generation, request.Role)
			if err != nil || head == nil {
				return controlCallbackAnswer(native.RoleCompletionAnswerUnavailable)
			}
			observed = max(observed, headRead.UpTo, headRead.Revision)
			input.Head, input.HeadRevision = *head, headRead.Revision
			if operation.Operation.Kind == rolelease.ControlOperationClearingReset {
				clearedRead, cleared, err := e.controlOperation(ctx, input.Generation, request.Role, operation.Operation.Clears)
				if err != nil {
					return controlCallbackAnswer(native.RoleCompletionAnswerUnavailable)
				}
				input.Cleared = cleared
				observed = max(observed, clearedRead.UpTo, clearedRead.Revision)
			}
		}
		decision, err := rolelease.DecideControlResult(input)
		if err != nil {
			if errors.Is(err, rolelease.ErrControlHead) || errors.Is(err, rolelease.ErrAbsenceUnconfirmed) {
				return controlCallbackAnswer(native.RoleCompletionAnswerUnavailable)
			}
			return controlCallbackAnswer(native.RoleCompletionAnswerRefused)
		}
		if decision.Batch != nil {
			if err := e.apply(ctx, started, *decision.Batch); err != nil {
				if errors.Is(err, rolelease.ErrConditionFailed) {
					continue
				}
				return controlCallbackAnswer(native.RoleCompletionAnswerUnavailable)
			}
		} else {
			if decision.Stale {
				return controlCallbackAnswer(native.RoleCompletionAnswerRefused)
			}
			if err := e.right(ctx, started, observed); err != nil {
				return controlCallbackAnswer(native.RoleCompletionAnswerUnavailable)
			}
		}
		return controlCallbackAnswer(native.RoleCompletionAnswerAccepted)
	}
	return controlCallbackAnswer(native.RoleCompletionAnswerUnavailable)
}
