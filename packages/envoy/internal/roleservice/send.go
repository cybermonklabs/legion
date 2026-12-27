package roleservice

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleservice/generation"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func (e *Engine) admissionHolder(ctx context.Context, caller Caller, active rolelease.Active, now time.Time, in *rolelease.SendAdmissionInput) error {
	if active.Holder == nil {
		return nil
	}
	state, mark, err := e.holderState(ctx, *active.Holder, now)
	if err != nil {
		return err
	}
	in.Holder = rolelease.SnapshotHolder(active, state)
	in.ReadsMarked = e.cfg.Mark != nil && caller.Effective.Kind == native.RoleCallerDaemon
	if !in.ReadsMarked || state == rolelease.HolderLive {
		return nil
	}
	if mark.State == rolelease.MarkUnknown {
		// A full marks bucket refuses only a new fence, and a send takes no role, so the standing
		// fence is enough for it.
		mark = e.markEvidence(ctx, active.Holder.Session, false)
	}
	in.Mark = mark
	if mark.State == rolelease.MarkStanding {
		in.MarkApplies = e.markApplicability(ctx, active.Holder.Session, in.Project)
	}
	return nil
}

// copyTooLarge measures the copy with the longest predecessor, so no later tail of its subject
// makes an admitted copy pass the limit.
func (e *Engine) copyTooLarge(ctx context.Context, record rolelease.SendRecord) (bool, error) {
	mailbox, limited := e.cfg.Mailbox.(interface {
		MaxMessageBytes(context.Context) (int64, error)
	})
	if !limited {
		return false, nil
	}
	limit, err := mailbox.MaxMessageBytes(ctx)
	if err != nil {
		return false, err
	}
	info, err := e.cfg.Mailbox.Info(ctx)
	if err != nil {
		return false, err
	}
	publish, err := rolelease.SendCopy(record, info.StreamID, rolelease.MaxCounter)
	if err != nil {
		return false, err
	}
	return int64(bus.MessageBytes(&nats.Msg{Header: nats.Header(publish.Headers.Map()), Data: publish.Body})) > limit, nil
}

// HandleSend debits the shared budget before lookup and exposes an outcome only after its retention anchor commits.
func (e *Engine) HandleSend(ctx context.Context, caller Caller, request native.RoleSendRequest) (native.RoleSendAnswer, error) {
	ctx, cancel := e.operation(ctx, time.Second)
	defer cancel()
	pending := func() native.RoleSendAnswer {
		return unavailable(request.PublicationID, rolelease.ConditionPending, e.cfg.LegacyRoleRoute)
	}
	if _, err := native.EncodeRoleSendRequest(request); err != nil {
		return native.RoleSendAnswer{}, &RequestError{Status: 400, Message: err.Error()}
	}
	if err := contracts.ValidateWire(request.Envelope); err != nil {
		return native.RoleSendAnswer{}, &RequestError{Status: 400, Message: err.Error()}
	}
	var item contracts.Envelope
	if err := json.Unmarshal(request.Envelope, &item); err != nil {
		return native.RoleSendAnswer{}, &RequestError{Status: 400, Message: err.Error()}
	}
	if status := native.RolePublisherSourceStatus(caller.Effective.Kind, item.Source); status != 0 {
		return native.RoleSendAnswer{}, &RequestError{Status: status, Message: "envelope source is reserved for its verified publisher"}
	}
	if !caller.Effective.Scope.MaySend() {
		return refused(request.PublicationID, rolelease.ReasonForbiddenCaller), nil
	}
	started, err := e.serving(ctx)
	if err != nil {
		return pending(), nil
	}
	stated := native.StatedSender(request.Envelope)
	mismatch := caller.Effective.Kind == "session" && stated != "" && stated != caller.Effective.Session
	if item.Source == "agent" && item.SourceSession != "" && caller.Effective.Kind != "daemon" && caller.Effective.Kind != "dispatch" {
		budgetSession := item.SourceSession
		if caller.Effective.Kind == "session" {
			budgetSession = caller.Effective.Session
		}
		allowed, wait, err := e.cfg.Budget(ctx, budgetSession)
		if err != nil {
			return pending(), nil
		}
		if !allowed {
			ms := wait / time.Millisecond
			if wait%time.Millisecond != 0 {
				ms++
			}
			if ms < 1 {
				ms = 1
			}
			answer, _ := rolelease.DecideRoleSendAnswer(rolelease.SendSituation{Condition: rolelease.ConditionRateLimited, WaitMS: uint64(ms)})
			return native.RoleSendAnswer{PublicationID: request.PublicationID, Outcome: string(answer.Outcome), Reason: answer.Reason, RetryAfterMS: answer.RetryAfterMS}, nil
		}
	}
	allowed, err := e.projects(ctx, caller, request.Project)
	if err != nil {
		return pending(), nil
	}
	identity := rolelease.SendIdentity{Sender: sender(caller, allowed), PublicationID: request.PublicationID, StatedSender: stated}
	for range 4 {
		lookup, err := rolelease.LookUpSend(ctx, e.cfg.Store, started.Copy.Body.Generation, identity)
		if err != nil {
			return pending(), nil
		}
		switch lookup.Step {
		case rolelease.LookupRefused:
			if lookup.Record.Send == nil {
				return pending(), nil
			}
			allowed, err := e.projects(ctx, caller, lookup.Record.Send.Project)
			if err != nil {
				return pending(), nil
			}
			identity.Sender = sender(caller, allowed)
			step, err := rolelease.DecideImportedLookup(*lookup.Record.Send, identity)
			if err != nil {
				return pending(), nil
			}
			if step != rolelease.LookupImported {
				return refused(request.PublicationID, rolelease.ReasonForbiddenCaller), nil
			}
			return e.answer(ctx, started, caller, lookup.Key, request.PublicationID)
		case rolelease.LookupOwn, rolelease.LookupImported:
			return e.answer(ctx, started, caller, lookup.Key, request.PublicationID)
		case rolelease.LookupNew:
		default:
			return pending(), nil
		}
		role, err := roleKey(request.Project, request.Role)
		if err != nil {
			return native.RoleSendAnswer{}, &RequestError{Status: 400, Message: err.Error()}
		}
		record, err := rolelease.ReadRoleRecord(ctx, e.cfg.Store, started.Copy.Body.Generation, role)
		if err != nil {
			return pending(), nil
		}
		now := e.cfg.Clock.Now()
		in := rolelease.SendAdmissionInput{Sender: identity.Sender, Project: request.Project, SourceSession: item.SourceSession, Mode: rolelease.SendMode(request.DeliveryMode), Authority: rolelease.AuthorityMoving}
		switch record.Mutation() {
		case rolelease.MutationNoLease:
			in.Authority = rolelease.AuthorityNoLease
		case rolelease.MutationLeased:
			in.Authority = rolelease.AuthorityLease
			if err := e.admissionHolder(ctx, caller, *record.Authority(), now, &in); err != nil {
				return pending(), nil
			}
		}
		decision, err := rolelease.DecideSendAdmission(in)
		if err != nil {
			return pending(), nil
		}
		if decision.Choice == rolelease.ChooseRejected {
			return refused(request.PublicationID, rolelease.ReasonForbiddenCaller), nil
		}
		if decision.Choice == rolelease.ChooseUnavailable {
			return pending(), nil
		}
		origin, err := native.RoleSendSubject(caller.Outer.Kind, caller.Outer.Identity, caller.Outer.ContextID)
		if err != nil {
			return native.RoleSendAnswer{}, &RequestError{Status: 400, Message: err.Error()}
		}
		send := rolelease.CanonicalSend{PublicationID: request.PublicationID, OriginSubject: origin, StatedSender: stated, SenderKind: decision.Caller.Kind, Route: decision.Route, Caller: &decision.Caller, Role: role, Project: request.Project, Envelope: request.Envelope, CreatedAt: now}
		if send.SenderKind == rolelease.CallerDaemon {
			send.Notice = &rolelease.DaemonNotice{Topic: item.Topic, Summary: item.PayloadSummary, Payload: item.Payload, DedupeKey: item.DedupeKey}
		}
		if mismatch && (decision.Choice != rolelease.ChooseRefusal || decision.Answer == nil || decision.Answer.Reason != rolelease.ReasonForbiddenCaller) {
			decision.Choice = rolelease.ChooseRefusal
			decision.Answer = &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonSenderMismatch}
		}
		var batch rolelease.Batch
		switch decision.Choice {
		case rolelease.ChooseRefusal:
			_, batch, err = rolelease.AdmitRefusal(lookup.Key, send, *decision.Answer)
		case rolelease.ChooseCanonical:
			var admitted rolelease.SendRecord
			if admitted, batch, err = rolelease.AdmitSend(lookup.Key, send, *decision.Answer); err != nil {
				return pending(), nil
			}
			if in.TooLarge, err = e.copyTooLarge(ctx, admitted); err != nil {
				return pending(), nil
			}
			if in.TooLarge {
				if decision, err = rolelease.DecideSendAdmission(in); err != nil {
					return pending(), nil
				}
				_, batch, err = rolelease.AdmitRefusal(lookup.Key, send, *decision.Answer)
			}
		case rolelease.ChooseAction:
			_, batch, err = e.admitAction(ctx, started, lookup.Key, send, rolelease.SendMode(request.DeliveryMode), item)
		default:
			return pending(), nil
		}
		if errors.Is(err, errNoSourceSession) {
			return refused(request.PublicationID, rolelease.ReasonNoSourceSession), nil
		}
		if err != nil {
			return pending(), nil
		}
		err = e.apply(ctx, started, batch)
		if errors.Is(err, rolelease.ErrConditionFailed) {
			continue
		}
		if err != nil {
			return pending(), nil
		}
		ctx = e.retryAdmission(ctx, started, lookup.Key, true)
		if decision.Choice == rolelease.ChooseAction {
			_ = e.execute(ctx, started, lookup.Key, rolelease.CauseCreation)
		}
		return e.answer(ctx, started, caller, lookup.Key, request.PublicationID)
	}
	return pending(), nil
}

func (e *Engine) answer(ctx context.Context, started generation.Result, caller Caller, key, id string) (native.RoleSendAnswer, error) {
	waiting := rolelease.SendCondition("")
	for range 8 {
		read, found, err := e.get(ctx, key)
		if err != nil || !found {
			return unavailable(id, rolelease.ConditionPending, e.cfg.LegacyRoleRoute), nil
		}
		record, err := admission(read)
		if err != nil {
			return unavailable(id, rolelease.ConditionPending, e.cfg.LegacyRoleRoute), nil
		}
		allowed, err := e.projects(ctx, caller, record.Project)
		if err != nil {
			return unavailable(id, rolelease.ConditionPending, e.cfg.LegacyRoleRoute), nil
		}
		retry := rolelease.SendRetry{Projects: allowed, Waiting: waiting, LegacyRoleRoute: e.cfg.LegacyRoleRoute}
		if record.StagedBy != "" {
			leaseRecord, leaseErr := rolelease.ReadRoleRecord(ctx, e.cfg.Store, started.Copy.Body.Generation, record.Role)
			if leaseErr != nil {
				return unavailable(id, rolelease.ConditionPending, e.cfg.LegacyRoleRoute), nil
			}
			retry.Lease = leaseRecord
		}
		decision, err := rolelease.AnswerSendRetry(key, read, retry, e.cfg.Clock.Now())
		if err != nil {
			return unavailable(id, rolelease.ConditionPending, e.cfg.LegacyRoleRoute), nil
		}
		switch decision.Step {
		case rolelease.RetryPersistAnswer:
			writeCtx := e.retrying(ctx, retryWork{id: "answer:" + key, run: func(ctx context.Context) error {
				answer, err := e.answer(ctx, started, caller, key, id)
				if err != nil {
					return err
				}
				if answer.Outcome == "unavailable" {
					return ErrUnavailable
				}
				return nil
			}}, true)
			if err := e.apply(writeCtx, started, *decision.Write); err != nil {
				if errors.Is(err, rolelease.ErrConditionFailed) {
					continue
				}
				condition := rolelease.ConditionPending
				if errors.Is(err, rolelease.ErrStoreFull) {
					condition = rolelease.ConditionLeaseStoreFull
				}
				return unavailable(id, condition, e.cfg.LegacyRoleRoute), nil
			}
		case rolelease.RetryComplete:
			waiting = e.completeCanonical(ctx, started, key, read, record)
		case rolelease.RetryAnswer:
			answer := native.RoleSendAnswer{PublicationID: id, Outcome: string(decision.Answer.Outcome), Reason: decision.Answer.Reason, RetryAfterMS: decision.Answer.RetryAfterMS}
			if answer.Outcome == "stored" || answer.Outcome == "delivered" {
				if record.Copy == nil {
					return unavailable(id, rolelease.ConditionPending, e.cfg.LegacyRoleRoute), nil
				}
				answer.Sequence = record.Copy.Sequence
			}
			if h := decision.Answer.Holder; h != nil {
				state := string(h.State)
				if h.State == rolelease.HolderStopped {
					state = string(native.HolderGone)
				}
				answer.Holder = &native.RoleSendHolder{
					Session:          h.Session,
					Process:          h.Process,
					HolderGeneration: h.Pair.Generation,
					HolderEpoch:      h.Pair.Count,
					HolderState:      state,
				}
			}
			if err := e.right(ctx, started, read.Revision); err != nil {
				return unavailable(id, rolelease.ConditionPending, e.cfg.LegacyRoleRoute), nil
			}
			return answer, nil
		}
	}
	return unavailable(id, rolelease.ConditionPending, e.cfg.LegacyRoleRoute), nil
}
