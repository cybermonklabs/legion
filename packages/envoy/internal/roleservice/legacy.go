package roleservice

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleservice/generation"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/roleturn"
)

var errNoSourceSession = errors.New("roleservice: kept send names no source session for its expiry notice")

// legacyRoute adds the read of the role's CONTROL head to lease, the read that its caller's lookup
// followed.
func (e *Engine) legacyRoute(ctx context.Context, generation uint64, role string, lease rolelease.LeaseRead) (rolelease.LegacyRoute, error) {
	read, head, err := e.controlHead(ctx, generation, role)
	if err != nil {
		return rolelease.LegacyRoute{}, err
	}
	route := rolelease.LegacyRoute{Lease: lease}
	if head != nil {
		route.Head = rolelease.HeadRead{Head: *head, Revision: read.Revision, Found: true}
	}
	return route, nil
}

// admitAction admits a no-lease send. A session's no-source refusal is not recorded, yet it also needs
// the open route that AdmitRefusal checks: once a move holds the role, the lease decides the send.
func (e *Engine) admitAction(ctx context.Context, started generation.Result, lookup rolelease.SendLookup, route rolelease.LegacyRoute, send rolelease.CanonicalSend, mode rolelease.SendMode, item contracts.Envelope) (rolelease.SendRecord, rolelease.Batch, error) {
	holder, err := e.cfg.Legacy(ctx, send.Role)
	if err != nil {
		return rolelease.SendRecord{}, rolelease.Batch{}, err
	}
	if mode == rolelease.ModeOrdinary && (send.SenderKind == rolelease.CallerSession || send.SenderKind == rolelease.CallerOperator) && (holder == nil || holder.State != rolelease.HolderLive) && bus.ClassifyKeptCopy(item) == bus.KeptCopyUnanswered {
		record, batch, err := rolelease.AdmitRefusal(send, lookup, &route, rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonNoSourceSession})
		if err != nil || send.SenderKind == rolelease.CallerOperator {
			return record, batch, err
		}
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
	return rolelease.AdmitLegacyAction(lookup.Key, action, route, forward)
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

func recordedActionRequest(key string, record rolelease.SendRecord) (native.RoleExecuteRequest, error) {
	a := record.Action
	msgID := a.MessageID
	if a.NonceSuffix != "" {
		msgID += ":" + a.NonceSuffix
	}
	return executeRequest(key, record, rolelease.ExecutorAction{
		Target: a.Target, Envelope: []byte(a.Envelope), MsgID: msgID, Holder: a.Holder,
		Mode: a.Mode, Deadline: rolelease.LegacyActionDeadline(record.CreatedAt),
	})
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

func (e *Engine) resumeAction(ctx context.Context, started generation.Result, key string, record rolelease.SendRecord) error {
	if e.cfg.Clock.Now().Sub(record.CreatedAt) >= rolelease.OldRecordAge {
		return e.endOldAction(ctx, started, key)
	}
	step, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return e.execute(step, started, key, rolelease.CausePass)
}

// ActionEvidence reads everywhere that the open legacy action of record, the SEND record at key, can
// have landed: its binding on the notification stream, and every copy on its target that carries its
// digest or its message id. now is the time at which the caller begins the read. The position is the
// last one that the whole read reached: the stream's end as its leader gave it before the first of
// these reads. A read that ends early, or meets a message that it cannot attribute, is an error.
func ActionEvidence(ctx context.Context, notifications Mailbox, key string, record rolelease.SendRecord, now time.Time) (rolelease.ActionRead, rolelease.StreamPosition, error) {
	found := rolelease.ActionRead{CapturedAt: now}
	fail := func(err error) (rolelease.ActionRead, rolelease.StreamPosition, error) {
		return rolelease.ActionRead{}, rolelease.StreamPosition{}, err
	}
	action, err := recordedActionRequest(key, record)
	if err != nil {
		return fail(err)
	}
	info, err := notifications.Info(ctx)
	if err != nil {
		return fail(err)
	}
	bindingSubject := roleturn.BindingSubject(action.PublicationDigest)
	stored, err := notifications.Last(ctx, bindingSubject)
	if err == nil {
		if stored.Subject != bindingSubject || stored.Sequence == 0 || stored.StoredAt.IsZero() {
			return fail(rolelease.ErrCopyUnverified)
		}
		binding, err := rolelease.DecodeFenceBinding(stored.Body)
		if err != nil {
			return fail(err)
		}
		if binding.Digest != action.PublicationDigest {
			return fail(rolelease.ErrCopyUnverified)
		}
		if binding.Copy != nil {
			if _, err := verifyBoundCopy(ctx, notifications, action, *binding.Copy); err != nil && !errors.Is(err, rolelease.ErrNotFound) {
				return fail(err)
			}
		}
		found.Binding = &binding
	} else if !errors.Is(err, rolelease.ErrNotFound) {
		return fail(err)
	}
	var after uint64
	for {
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		page, err := notifications.Copies(ctx, action.Target, after, scanPage)
		if err != nil {
			return fail(err)
		}
		if len(page) > scanPage {
			return fail(rolelease.ErrCopyUnverified)
		}
		for _, copy := range page {
			if copy.Subject != action.Target || copy.StreamID != info.StreamID || copy.Sequence <= after || copy.Sequence > native.JSONSequenceMax || copy.StoredAt.IsZero() {
				return fail(rolelease.ErrCopyUnverified)
			}
			after = copy.Sequence
			stamp := header(copy.Headers, native.HeaderPublicationDigest)
			matchingID := copy.MsgID == action.MsgID
			if action.Kind == string(rolelease.ActionKeep) {
				matchingID = matchingID || strings.HasPrefix(copy.MsgID, action.MsgID+":after:")
			}
			own := stamp == action.PublicationDigest
			if !own && !matchingID {
				continue
			}
			same := sameActionEnvelope(action, copy.Body)
			if own && (!same || !matchingID) {
				return fail(rolelease.ErrCopyUnverified)
			}
			found.Copies = append(found.Copies, rolelease.EvidenceCopy{
				Copy:  rolelease.StoredCopy{StreamID: copy.StreamID, Sequence: copy.Sequence, StoredAt: copy.StoredAt, KeepUntil: copy.StoredAt.Add(rolelease.CopyWindow)},
				Stamp: stamp, SubjectOK: true, DigestOK: same, SameMessage: same,
			})
		}
		if len(page) < scanPage {
			found.Complete = true
			return found, rolelease.StreamPosition{StreamID: info.StreamID, Sequence: info.LastSequence}, nil
		}
	}
}

func (e *Engine) endOldAction(ctx context.Context, started generation.Result, key string) error {
	for {
		read, found, err := e.get(ctx, key)
		if err != nil || !found {
			return err
		}
		record, err := admission(read)
		if err != nil || !openAction(record) {
			return err
		}
		lease, err := e.positionedLeaseRead(ctx, started.Copy.Body.Generation, record.Role)
		if err != nil {
			return err
		}
		held, err := lease.Record()
		if err != nil || held.State != rolelease.RecordAbsent {
			return err
		}
		evidence, reached, err := ActionEvidence(ctx, e.cfg.Notifications, key, record, e.cfg.Clock.Now())
		if err != nil {
			return err
		}
		var forward *rolelease.ForwardRead
		if record.Action.Kind == rolelease.ActionForward && record.Action.IDForm == rolelease.ForwardIDLegacy {
			forward, err = e.forward(ctx, started.Copy.Body.Generation)
			if err != nil {
				return err
			}
		}
		decision, err := rolelease.DecideAct(record, rolelease.ExecutionEvidence{Binding: evidence.Binding, Copies: evidence.Copies, Read: reached})
		if err != nil && !errors.Is(err, rolelease.ErrReadBehind) {
			return err
		}
		settlement := rolelease.ActionSettlement{Forward: forward}
		if record.Action.Kind == rolelease.ActionForward && decision.Binding != nil && decision.Binding.Copy != nil {
			settlement.DuplicateAt = &evidence.CapturedAt
		}
		if record.Action.Kind == rolelease.ActionKeep && (decision.Step == rolelease.ActOwnCopy || decision.Binding != nil && decision.Binding.Kind != rolelease.BindingRefused) {
			settlement.WakeID, err = randomID()
			if err != nil {
				return err
			}
		}
		var batch *rolelease.Batch
		switch {
		case decision.Binding != nil && (evidence.Binding != nil || decision.Binding.Copy != nil):
			batch, err = rolelease.SettleBinding(key, read, *decision.Binding, settlement)
		case decision.Step == rolelease.ActOwnCopy:
			own, ok := matchingEvidenceCopy(evidence.Copies, *decision.Copy)
			if !ok {
				return rolelease.ErrCopyUnverified
			}
			batch, err = rolelease.SettleOwnCopy(key, read, own, settlement)
		default:
			batch, err = rolelease.EndAction(key, read, lease, evidence, forward, e.cfg.Clock.Now())
		}
		if err != nil || batch == nil {
			return err
		}
		if err := e.apply(ctx, started, *batch); errors.Is(err, rolelease.ErrConditionFailed) || errors.Is(err, rolelease.ErrAnswerLost) {
			continue
		} else if err != nil {
			return err
		}
		if settlement.WakeID != "" {
			return e.wake(ctx, started, key)
		}
		_, err = e.finishOwed(ctx, started, key, e.pendingStart)
		return err
	}
}

func matchingEvidenceCopy(copies []rolelease.EvidenceCopy, target rolelease.StoredCopy) (rolelease.EvidenceCopy, bool) {
	for _, copy := range copies {
		if copy.Copy.StreamID == target.StreamID && copy.Copy.Sequence == target.Sequence && copy.Copy.StoredAt.Equal(target.StoredAt) && copy.Copy.KeepUntil.Equal(target.KeepUntil) {
			return copy, true
		}
	}
	return rolelease.EvidenceCopy{}, false
}

func (e *Engine) dischargeActionNotice(ctx context.Context, started generation.Result, key string, read rolelease.Entry, lease rolelease.LeaseRead, record rolelease.SendRecord) error {
	for {
		if record.Path != rolelease.PathAction && !(record.StageDebt && record.Anchor != nil && record.Decision != nil && record.Decision.Reason == rolelease.NoticeLost && record.Decision.Origin == rolelease.LossRecovery) || record.Converted || record.State != rolelease.SendEnded {
			return ErrUnavailable
		}
		info, err := e.cfg.Mailbox.Info(ctx)
		if err != nil {
			return err
		}
		slot, err := rolelease.NoticeSlot(record, info.StreamID)
		if err != nil {
			return err
		}
		start := rolelease.NoticeStartOf(record.Role, record.Project, slot, record, nil)
		publish, marker, err := e.pendingMarker(ctx, record.Role, record.Project, *slot.Notice, nil, start)
		if err != nil {
			return err
		}
		if marker == nil {
			if err := e.right(ctx, started, max(read.Revision, read.UpTo)); err != nil {
				return err
			}
			marker, err = e.pendingPublish(ctx, e.cfg.Mailbox, publish, start)
			if err != nil {
				return err
			}
		}
		var storedNotice rolelease.MailboxCopy
		if !record.Unaddressed() {
			if record.SenderKind == rolelease.CallerDispatch {
				return nil
			}
			subject, err := pendingNoticeSubject(record)
			if err != nil {
				return err
			}
			notice, err := e.pendingNoticeEvidence(ctx, subject, slot, start)
			if err != nil {
				return err
			}
			if notice == nil {
				publish, err := e.buildPendingNotice(record, slot)
				if err != nil {
					return err
				}
				if err := e.right(ctx, started, max(read.Revision, read.UpTo)); err != nil {
					return err
				}
				notice, err = e.pendingPublish(ctx, e.cfg.Notifications, publish, start)
				if errors.Is(err, rolelease.ErrCopyUnverified) {
					batch, replaceErr := rolelease.ReplaceOwedNonce(key, read, lease, slot.Notice.Nonce)
					if replaceErr != nil || batch == nil {
						return replaceErr
					}
					if err := e.apply(ctx, started, *batch); err != nil && !errors.Is(err, rolelease.ErrConditionFailed) && !errors.Is(err, rolelease.ErrAnswerLost) {
						return err
					}
					var found bool
					read, found, err = e.get(ctx, key)
					if err != nil || !found {
						return err
					}
					record, err = admission(read)
					if err != nil || record.Decision == nil || !record.Decision.Owed {
						return err
					}
					lease, err = e.positionedLeaseRead(ctx, started.Copy.Body.Generation, record.Role)
					if err != nil {
						return err
					}
					held, err := lease.Record()
					if err != nil || held.State != rolelease.RecordAbsent {
						return err
					}
					continue
				}
				if err != nil {
					return err
				}
			}
			storedNotice = *notice
		}
		batch, err := rolelease.DischargeNotice(key, read, lease, info.StreamID, *marker, storedNotice)
		if err != nil || batch == nil {
			return err
		}
		return e.apply(ctx, started, *batch)
	}
}

func (e *Engine) settleAction(ctx context.Context, started generation.Result, key string, read rolelease.Entry, record rolelease.SendRecord) error {
	if record.State != rolelease.SendStored || record.WakePending {
		return nil
	}
	var done rolelease.ActionDone
	if record.Action.Kind == rolelease.ActionForward {
		action, err := recordedActionRequest(key, record)
		if err != nil {
			return err
		}
		forwarded, err := verifyBoundCopy(ctx, e.cfg.Notifications, action, *record.Copy)
		if err != nil {
			if errors.Is(err, rolelease.ErrNotFound) || errors.Is(err, rolelease.ErrCopyUnverified) {
				return nil
			}
			return err
		}
		done.Forwarded = &forwarded
	} else if record.Retired == nil {
		if e.cfg.KeptLane != nil {
			var err error
			done.Lane, err = e.cfg.KeptLane(ctx, record.Role, record.Action.Target)
			if err != nil {
				return err
			}
		}
		until := record.Copy.KeepUntil
		if until.IsZero() {
			until = record.Copy.StoredAt.Add(rolelease.ExpiryWindow)
		}
		if !e.cfg.Clock.Now().Before(until) {
			_, err := e.cfg.Notifications.Get(ctx, record.Copy.Sequence)
			if err != nil && !errors.Is(err, rolelease.ErrNotFound) {
				return err
			}
			done.Gone = errors.Is(err, rolelease.ErrNotFound)
		}
	}
	_, batch, err := rolelease.SettleAction(key, read, done, e.cfg.Clock.Now())
	if errors.Is(err, rolelease.ErrRecordState) {
		return nil
	}
	if err != nil {
		return err
	}
	return e.apply(ctx, started, batch)
}
