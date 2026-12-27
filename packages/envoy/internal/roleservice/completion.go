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
		expected, err := completedActionRequest(read.Key, record, request)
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
		settlement, err := executedSettlement(*a)
		if err != nil {
			return answer("unavailable")
		}
		settlement.Forward, settlement.DuplicateAt = forward, duplicateAt
		var batch *rolelease.Batch
		switch request.Outcome {
		case "own_copy":
			if request.Copy == nil {
				return answer("refused")
			}
			copy := rolelease.StoredCopy{StreamID: request.Copy.StreamID, Sequence: request.Copy.Sequence, StoredAt: request.Copy.StoredAt, KeepUntil: request.Copy.KeepUntil}
			verified, verifyErr := e.verifyOwnCopy(ctx, request.Action, copy)
			if verifyErr != nil {
				return answer("unavailable")
			}
			batch, err = rolelease.SettleOwnCopy(read.Key, read, verified, settlement)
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
				if _, err := verifyBoundCopy(ctx, e.cfg.Notifications, request.Action, *binding.Copy); err != nil {
					return answer("unavailable")
				}
				if a.Kind == rolelease.ActionForward && settlement.DuplicateAt == nil {
					observed := e.cfg.Clock.Now()
					settlement.DuplicateAt = &observed
				}
			}
			if binding.Kind == rolelease.BindingRefused {
				settlement.Selected, settlement.WakeID = nil, ""
			}
			batch, err = rolelease.SettleBinding(read.Key, read, binding, settlement)
		case "preempt":
			_, batch, err = rolelease.RecordPreemption(read.Key, read, request.Action.MsgID, request.Nonce)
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
			if err := e.right(ctx, started, read.Revision); err != nil {
				return answer("unavailable")
			}
			return answer("accepted")
		}
		if err := e.apply(ctx, started, *batch); err != nil {
			if errors.Is(err, rolelease.ErrConditionFailed) {
				continue
			}
			return answer("unavailable")
		}
		if a.Kind == rolelease.ActionKeep {
			_ = e.wake(ctx, started, read.Key)
		}
		return answer("accepted")
	}
	return answer("unavailable")
}

// completedActionRequest is the recorded action that a completion must echo. A pre-emption echoes the
// id that its execution ran under, which another helper can have replaced since; RecordPreemption
// compares that id itself.
func completedActionRequest(key string, record rolelease.SendRecord, request native.RoleCompletionRequest) (native.RoleExecuteRequest, error) {
	if request.Outcome == native.RoleCompletionPreempt {
		action := *record.Action
		action.NonceSuffix = request.Action.NonceSuffix
		record.Action = &action
	}
	return recordedActionRequest(key, record)
}

// executedSettlement holds what an execution that just ran selected: the action's recorded holder is
// the one that it forwarded to, so a forward is delivered to it.
func executedSettlement(action rolelease.LegacyAction) (rolelease.ActionSettlement, error) {
	if action.Kind == rolelease.ActionForward {
		return rolelease.ActionSettlement{Selected: &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeDelivered, Holder: action.Holder}}, nil
	}
	wakeID, err := randomID()
	return rolelease.ActionSettlement{Selected: &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored}, WakeID: wakeID}, err
}

func (e *Engine) verifyOwnCopy(ctx context.Context, action native.RoleExecuteRequest, copy rolelease.StoredCopy) (rolelease.EvidenceCopy, error) {
	stored, err := e.cfg.Notifications.Get(ctx, copy.Sequence)
	if err != nil {
		return rolelease.EvidenceCopy{}, err
	}
	subjectOK := stored.Subject == action.Target
	stamp := header(stored.Headers, native.HeaderPublicationDigest)
	same := sameActionEnvelope(action, stored.Body)
	if stored.StreamID != copy.StreamID || stored.Sequence != copy.Sequence || !stored.StoredAt.Equal(copy.StoredAt) || !subjectOK {
		return rolelease.EvidenceCopy{}, rolelease.ErrCopyUnverified
	}
	if stamp != action.PublicationDigest {
		return rolelease.EvidenceCopy{}, rolelease.ErrCopyUnverified
	}
	if action.Kind == "forward" && stored.MsgID != action.MsgID {
		return rolelease.EvidenceCopy{}, rolelease.ErrCopyUnverified
	}
	if !same {
		return rolelease.EvidenceCopy{}, rolelease.ErrCopyUnverified
	}
	return rolelease.EvidenceCopy{
		Copy:        copy,
		Stamp:       stamp,
		SubjectOK:   subjectOK,
		DigestOK:    same,
		SameMessage: same,
	}, nil
}

func verifyBoundCopy(ctx context.Context, notifications Mailbox, action native.RoleExecuteRequest, copy rolelease.StoredCopy) (rolelease.EvidenceCopy, error) {
	stored, err := notifications.Get(ctx, copy.Sequence)
	if err != nil {
		return rolelease.EvidenceCopy{}, err
	}
	same := sameActionEnvelope(action, stored.Body)
	evidence := rolelease.EvidenceCopy{
		Copy: copy, Stamp: header(stored.Headers, native.HeaderPublicationDigest),
		SubjectOK: stored.Subject == action.Target, DigestOK: same, SameMessage: same,
	}
	if stored.StreamID != copy.StreamID || stored.Sequence != copy.Sequence || !stored.StoredAt.Equal(copy.StoredAt) || !evidence.SubjectOK || !evidence.DigestOK {
		return rolelease.EvidenceCopy{}, rolelease.ErrCopyUnverified
	}
	if action.Kind == "forward" && stored.MsgID != action.MsgID {
		return rolelease.EvidenceCopy{}, rolelease.ErrCopyUnverified
	}
	return evidence, nil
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
