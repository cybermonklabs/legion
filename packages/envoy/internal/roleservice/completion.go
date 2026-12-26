package roleservice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/roleturn"
)

// HandleCompletion accepts only an authenticated all-project listener and the exact recorded action.
func (e *Engine) HandleCompletion(ctx context.Context, caller Caller, request native.RoleCompletionRequest) (native.RoleCompletionAnswer, error) {
	ctx, cancel := e.operation(ctx, time.Second)
	defer cancel()
	answer := func(outcome string) (native.RoleCompletionAnswer, error) {
		return native.RoleCompletionAnswer{Outcome: outcome}, nil
	}
	if caller.Outer.Kind != "listener" || caller.Effective.Kind != "listener" || caller.Effective.Scope.Scope != "all" || !caller.Effective.Scope.MaySend() || request.Authority.Delegated != nil {
		return answer("refused")
	}
	if _, err := native.EncodeRoleCompletionRequest(request); err != nil {
		return answer("refused")
	}
	started, err := e.serving(ctx)
	if err != nil || request.Action.Generation != started.Copy.Body.Generation {
		return answer("unavailable")
	}
	work := retryWork{id: "completion:" + request.Action.AdmissionKey + ":" + request.Outcome + ":" + request.Nonce, run: func(ctx context.Context) error {
		answer, err := e.HandleCompletion(ctx, caller, request)
		if err != nil {
			return err
		}
		if answer.Outcome == "unavailable" {
			return ErrUnavailable
		}
		return nil
	}}
	ctx = e.retrying(ctx, work, true)
	for range 4 {
		read, found, err := e.get(ctx, request.Action.AdmissionKey)
		if err != nil || !found {
			return answer("unavailable")
		}
		record, err := admission(read)
		if err != nil || record.Action == nil {
			return answer("refused")
		}
		a := record.Action
		action := rolelease.ExecutorAction{Target: a.Target, Envelope: []byte(a.Envelope), MsgID: a.MessageID, Holder: a.Holder, Mode: a.Mode, Deadline: rolelease.LegacyActionDeadline(record.CreatedAt)}
		if a.NonceSuffix != "" {
			action.MsgID += ":" + a.NonceSuffix
		}
		expected, err := executeRequest(read.Key, record, action)
		if err != nil || !native.RoleExecuteIdentityEqual(expected, request.Action) {
			return answer("refused")
		}
		if err := rolelease.CheckCompletion(rolelease.VerifiedCaller{Kind: rolelease.CallerListener, Identity: caller.Effective.Identity, Projects: []string{record.Project}}, record); err != nil {
			return answer("refused")
		}
		if !openAction(record) {
			if err := e.right(ctx, started, read.Revision); err != nil {
				return answer("unavailable")
			}
			return answer("accepted")
		}
		var forward *rolelease.ForwardRead
		if a.Kind == rolelease.ActionForward && a.IDForm == rolelease.ForwardIDLegacy {
			forward, err = e.forward(ctx, request.Action.Generation)
			if err != nil {
				return answer("unavailable")
			}
		}
		var duplicateAt *time.Time
		if !request.DuplicateAt.IsZero() {
			observed := request.DuplicateAt
			duplicateAt = &observed
		}
		var batch *rolelease.Batch
		switch request.Outcome {
		case "own_copy":
			if request.Copy == nil {
				return answer("refused")
			}
			copy := rolelease.StoredCopy{StreamID: request.Copy.StreamID, Sequence: request.Copy.Sequence, StoredAt: request.Copy.StoredAt, KeepUntil: request.Copy.KeepUntil}
			if err := e.verifyOwnCopy(ctx, request.Action, copy); err != nil {
				return answer("unavailable")
			}
			batch, err = rolelease.SettleOwnCopy(read.Key, read, copy, forward, duplicateAt)
		case "binding":
			binding, decodeErr := rolelease.DecodeFenceBinding(request.Binding)
			if decodeErr != nil || binding.Digest != request.Action.PublicationDigest {
				return answer("refused")
			}
			stored, getErr := e.cfg.Notifications.Last(ctx, roleturn.BindingSubject(binding.Digest))
			if getErr != nil {
				return answer("unavailable")
			}
			actual, decodeErr := rolelease.DecodeFenceBinding(stored.Body)
			canonicalActual, encA := rolelease.EncodeFenceBinding(actual)
			canonicalSent, encB := rolelease.EncodeFenceBinding(binding)
			if decodeErr != nil || encA != nil || encB != nil || !bytes.Equal(canonicalActual, canonicalSent) || stored.Subject != roleturn.BindingSubject(binding.Digest) {
				return answer("refused")
			}
			if binding.Copy != nil {
				if err := e.verifyBoundCopy(ctx, request.Action, *binding.Copy); err != nil {
					return answer("unavailable")
				}
			}
			batch, err = rolelease.SettleBinding(read.Key, read, binding, forward, duplicateAt)
		case "preempt":
			_, write, writeErr := rolelease.RecordPreemption(read.Key, read, request.Nonce)
			batch, err = &write, writeErr
		case "uncertain":
			if record.State == rolelease.SendUncertain {
				if err := e.right(ctx, started, read.Revision); err != nil {
					return answer("unavailable")
				}
				return answer("accepted")
			}
			_, write, writeErr := rolelease.RecordUncertain(read.Key, read)
			batch, err = &write, writeErr
		case "not_sent", "no_responders", "uncaptured_subject", "turn_refused":
			if err := e.right(ctx, started, read.Revision); err != nil {
				return answer("unavailable")
			}
			return answer("accepted")
		default:
			return answer("refused")
		}
		if err != nil {
			return answer("refused")
		}
		if batch == nil {
			return answer("accepted")
		}
		if err := e.apply(ctx, started, *batch); err != nil {
			if errors.Is(err, rolelease.ErrConditionFailed) {
				continue
			}
			return answer("unavailable")
		}
		return answer("accepted")
	}
	return answer("unavailable")
}

func (e *Engine) verifyOwnCopy(ctx context.Context, action native.RoleExecuteRequest, copy rolelease.StoredCopy) error {
	stored, err := e.cfg.Notifications.Get(ctx, copy.Sequence)
	if err != nil {
		return err
	}
	if stored.StreamID != copy.StreamID || stored.Sequence != copy.Sequence || !stored.StoredAt.Equal(copy.StoredAt) || stored.Subject != action.Target {
		return rolelease.ErrCopyUnverified
	}
	if header(stored.Headers, native.HeaderPublicationDigest) != action.PublicationDigest {
		return rolelease.ErrCopyUnverified
	}
	if action.Kind == "forward" && stored.MsgID != action.MsgID {
		return rolelease.ErrCopyUnverified
	}
	if !sameActionEnvelope(action, stored.Body) {
		return rolelease.ErrCopyUnverified
	}
	return nil
}

func (e *Engine) verifyBoundCopy(ctx context.Context, action native.RoleExecuteRequest, copy rolelease.StoredCopy) error {
	stored, err := e.cfg.Notifications.Get(ctx, copy.Sequence)
	if err != nil {
		return err
	}
	if stored.StreamID != copy.StreamID || stored.Sequence != copy.Sequence || !stored.StoredAt.Equal(copy.StoredAt) || stored.Subject != action.Target || !sameActionEnvelope(action, stored.Body) {
		return rolelease.ErrCopyUnverified
	}
	if action.Kind == "forward" && stored.MsgID != action.MsgID {
		return rolelease.ErrCopyUnverified
	}
	return nil
}

func sameActionEnvelope(action native.RoleExecuteRequest, body []byte) bool {
	var expected, actual contracts.Envelope
	if json.Unmarshal(action.Envelope, &expected) != nil || json.Unmarshal(body, &actual) != nil {
		return false
	}
	if action.Kind == "forward" {
		if action.Holder == nil {
			return false
		}
		expected.DedupeKey = contracts.RoleForwardDedupeKey(expected, action.Holder.Session)
	}
	expected.KeptAt, actual.KeptAt = nil, nil
	expected.HolderEpoch, actual.HolderEpoch = nil, nil
	return reflect.DeepEqual(expected, actual)
}

func header(headers native.Headers, name string) string {
	for _, h := range headers {
		if bytes.EqualFold([]byte(h.Name), []byte(name)) {
			return h.Value
		}
	}
	return ""
}
