package roleservice

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleservice/generation"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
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
	in.Mark = mark
	in.ReadsMarked = e.cfg.Mark != nil && caller.Effective.Kind == native.RoleCallerDaemon
	if !in.ReadsMarked || state == rolelease.HolderLive {
		return nil
	}
	if mark.State == rolelease.MarkUnknown {
		in.Mark = e.markEvidence(ctx, active.Holder.Session, false)
	}
	if in.Mark.State == rolelease.MarkStanding {
		in.MarkApplies = e.markApplicability(ctx, active.Holder.Session, in.Project)
	}
	return nil
}

func (e *Engine) decideAdmission(ctx context.Context, in *rolelease.SendAdmissionInput) (rolelease.SendAdmission, *publicAnswer, error) {
	decision, err := rolelease.DecideSendAdmission(*in)
	lapsed := decision.Answer != nil && decision.Answer.Reason == rolelease.ReasonHolderLapsed
	if err != nil || !in.ReadsMarked || in.Mark.State != rolelease.MarkStanding || decision.Withheld != rolelease.WithheldApplicability && !lapsed {
		return decision, nil, err
	}
	if e.cfg.IsPublicProject == nil || in.Project == contracts.NoProject {
		return decision, nil, nil
	}
	public, err := e.cfg.IsPublicProject(ctx, in.Project)
	if err != nil {
		return rolelease.SendAdmission{}, nil, err
	}
	if public {
		in.MarkApplies = rolelease.MarkApplicability{Session: in.Holder.Session, Project: in.Project, State: rolelease.ApplicabilityIncluded}
		decision, err = rolelease.DecideSendAdmission(*in)
	}
	return decision, &publicAnswer{project: in.Project, public: public}, err
}

func (e *Engine) markStands(ctx context.Context, in rolelease.SendAdmissionInput) bool {
	mark := in.Mark
	if mark.State == rolelease.MarkUnknown {
		mark = e.markEvidence(ctx, in.Holder.Session, false)
	}
	if mark.State != rolelease.MarkUnknown {
		return mark.State == rolelease.MarkStanding && mark.Session == in.Holder.Session
	}
	if e.cfg.OwnerMarks == nil || e.cfg.OwnerMarks.ReadMark == nil {
		return false
	}
	evidence, err := e.cfg.OwnerMarks.ReadMark(ctx, in.Holder.Session, jsstore.MarkReadOptions{Mode: jsstore.MarkReadWithhold})
	return err == nil && evidence.Record != nil && evidence.Record.Ended == nil
}

func (e *Engine) publicForStore(ctx context.Context, in rolelease.SendAdmissionInput) (*publicAnswer, error) {
	if e.cfg.IsPublicProject == nil || in.Holder == nil || in.Project == contracts.NoProject || !e.markStands(ctx, in) ||
		e.recordedApplicability(ctx, in.Holder.Session, in.Project) == rolelease.ApplicabilityIncluded {
		return nil, nil
	}
	public, err := e.cfg.IsPublicProject(ctx, in.Project)
	if err != nil {
		return nil, err
	}
	return &publicAnswer{project: in.Project, public: public}, nil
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
	role, err := roleKey(request.Project, request.Role)
	if err != nil {
		return native.RoleSendAnswer{}, &RequestError{Status: 400, Message: err.Error()}
	}
	identity := rolelease.SendIdentity{Sender: sender(caller, allowed), PublicationID: request.PublicationID, StatedSender: stated}
	for range 4 {
		lease, err := e.leaseRead(ctx, started.Copy.Body.Generation, role)
		if err != nil {
			return pending(), nil
		}
		record, err := lease.Record()
		if err != nil {
			return pending(), nil
		}
		lookup, err := rolelease.LookUpSend(ctx, e.cfg.Store, record, identity)
		if admissionRaced(err) {
			continue
		}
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
		lookup, err = e.joinKeepAgain(ctx, lookup, identity.Sender, role, item)
		if admissionRaced(err) {
			continue
		}
		if err != nil || !lookup.Join.Ordinary() {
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
		decision, asked, err := e.decideAdmission(ctx, &in)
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
		var route *rolelease.LegacyRoute
		if in.Authority == rolelease.AuthorityNoLease {
			read, err := e.legacyRoute(ctx, started.Copy.Body.Generation, role, lease)
			if err != nil {
				return pending(), nil
			}
			route = &read
		}
		var batch rolelease.Batch
		var admitted rolelease.SendRecord
		switch decision.Choice {
		case rolelease.ChooseRefusal:
			_, batch, err = rolelease.AdmitRefusal(send, lookup, route, *decision.Answer)
		case rolelease.ChooseCanonical:
			if admitted, batch, err = rolelease.AdmitSend(send, lookup, *decision.Answer); err != nil {
				break
			}
			if in.TooLarge, err = e.copyTooLarge(ctx, admitted); err != nil {
				return pending(), nil
			}
			if in.TooLarge {
				if decision, err = rolelease.DecideSendAdmission(in); err != nil {
					return pending(), nil
				}
				_, batch, err = rolelease.AdmitRefusal(send, lookup, route, *decision.Answer)
			} else if asked == nil {
				if asked, err = e.publicForStore(ctx, in); err != nil {
					return pending(), nil
				}
			}
		case rolelease.ChooseAction:
			admitted, batch, err = e.admitAction(ctx, started, lookup, *route, send, rolelease.SendMode(request.DeliveryMode), item)
		default:
			return pending(), nil
		}
		if errors.Is(err, errNoSourceSession) {
			return refused(request.PublicationID, rolelease.ReasonNoSourceSession), nil
		}
		if admissionRaced(err) {
			continue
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
		if asked != nil {
			ctx = context.WithValue(ctx, publicAnswerKey{}, *asked)
		}
		if openAction(admitted) {
			_ = e.execute(ctx, started, lookup.Key, rolelease.CauseCreation)
		}
		return e.answer(ctx, started, caller, lookup.Key, request.PublicationID)
	}
	return pending(), nil
}

// admissionRaced reports whether an admission recorded nothing because its reads of the role or of
// the send's keys were behind or overtaken. It is no refusal: the caller reads both again.
func admissionRaced(err error) bool {
	return errors.Is(err, rolelease.ErrReadBehind) || errors.Is(err, rolelease.ErrLookupUnbound) ||
		errors.Is(err, rolelease.ErrRoleLeased) || errors.Is(err, rolelease.ErrConflictingPreparation)
}

// joinKeepAgain takes the keep-again join of a send that lookup shows new. Only an ordinary join
// admits the send: the core has no write that gives a record the copy, deadline and outcome of the
// group that a bound join names, and a copy of its own would deliver the imported message twice.
func (e *Engine) joinKeepAgain(ctx context.Context, lookup rolelease.SendLookup, verified rolelease.VerifiedSender, role string, item contracts.Envelope) (rolelease.SendLookup, error) {
	caller, _, _ := rolelease.SendingCallerOf(verified)
	return rolelease.JoinKeepAgain(ctx, e.cfg.Store, lookup, rolelease.KeepAgainSend{
		Caller: rolelease.SendingCaller{Kind: caller.Kind, Identity: caller.Identity, Session: caller.Session}, Role: role,
		Source: item.Source, EventID: item.EventID, SourceEventID: item.SourceEventID, IssuedAt: item.IssuedAt,
		Payload: item.Payload, Summary: item.PayloadSummary, DedupeKey: item.DedupeKey,
	})
}

// lossNotice returns the stored sender notice of a loss that a recovery decided and record still
// owes: the one under the decision's nonce, or else one that states the send's own copy, which an
// earlier recovery can have sent under another nonce. A failed read is nil as a missing notice is,
// so the retry stays unavailable.
func (e *Engine) lossNotice(ctx context.Context, record rolelease.SendRecord) *rolelease.SentNotice {
	d := record.Decision
	if d == nil || !d.Owed || d.Origin != rolelease.LossRecovery || record.Unaddressed() {
		return nil
	}
	subject, err := pendingNoticeSubject(record)
	if err != nil {
		return nil
	}
	digest, err := rolelease.RecordDigest(record)
	if err != nil {
		return nil
	}
	exact, original := rolelease.NoticeMsgID(record.PublicationID, d.Nonce), record.OriginalCopy()
	var told *rolelease.SentNotice
	_, _, err = pendingFind(ctx, e.cfg.Notifications, subject, func(c rolelease.MailboxCopy) (bool, error) {
		sent, ok := generation.SentNotice(c)
		if !ok || sent.Reason != rolelease.NoticeLost || !strings.HasPrefix(c.MsgID, rolelease.NoticeMsgID(record.PublicationID, "")) ||
			pendingHeader(c.Headers, native.HeaderPublicationDigest) != digest.String() {
			return false, nil
		}
		at := sent.Original
		if c.MsgID == exact || told == nil && at != nil && original != nil && at.StreamID == original.StreamID && at.Sequence == original.Sequence {
			told = &sent
		}
		return c.MsgID == exact, nil
	})
	if err != nil {
		return nil
	}
	return told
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
		retry := rolelease.SendRetry{Projects: allowed, Waiting: waiting, LegacyRoleRoute: e.cfg.LegacyRoleRoute, Notice: e.lossNotice(ctx, record)}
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
