package roleepoch_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

type lrStep func(w *lrWorld, o outcome) (string, error)

var lrSteps = map[string]lrStep{
	"publish":          (*lrWorld).publishStep,
	"writeIndex":       (*lrWorld).writeIndexStep,
	"receipt":          (*lrWorld).receiptStep,
	"staleReceipt":     (*lrWorld).receiptStep,
	"completeAttempt":  (*lrWorld).completeAttemptStep,
	"cancelReceipt":    (*lrWorld).cancelReceiptStep,
	"claim":            (*lrWorld).claimStep,
	"release":          (*lrWorld).releaseStep,
	"handBack":         (*lrWorld).handBackStep,
	"reap":             (*lrWorld).reapStep,
	"adapterCut":       (*lrWorld).adapterCutStep,
	"ageCopy":          lrHappened,
	"fileStoreRestart": lrHappened,
	"legacyExpose":     lrHappened,
	"nativeAdmit":      lrHappened,
	"nativeEnd":        lrHappened,
	"localStop":        lrHappened,
	"deadlinePasses":   lrHappened,
	"deliverRange":     lrHappened,
	"crash":            (*lrWorld).crashStep,
	"expire":           (*lrWorld).expireStep,
	"expiryPause":      (*lrWorld).expiryPauseStep,
	"expiryResume":     (*lrWorld).expiryResumeStep,
	"storeMarker":      (*lrWorld).storeMarkerStep,
	"storeNotice":      (*lrWorld).storeNoticeStep,
	"clearSlot":        (*lrWorld).clearSlotStep,
	"refuse":           (*lrWorld).refuseStep,
	"refusalMove":      (*lrWorld).refusalMoveStep,
	"compact":          (*lrWorld).compactStep,
	"compactDelete":    (*lrWorld).compactDeleteStep,
	"sweep":            (*lrWorld).sweepStep,
	"purgeAdmission":   (*lrWorld).purgeAdmissionStep,
	"deliver":          (*lrWorld).deliverStep,
	"inputClaim":       (*lrWorld).inputClaimStep,
	"replayClaim":      (*lrWorld).replayClaimStep,
	"clearOwner":       (*lrWorld).clearOwnerStep,
	"closeGate":        (*lrWorld).closeGateStep,
	"captureBoundary":  (*lrWorld).captureBoundaryStep,
	"endConservatism":  (*lrWorld).endConservatismStep,
	"scanStart":        (*lrWorld).scanStartStep,
	"scanPage":         (*lrWorld).scanPageStep,
	"prepare":          (*lrWorld).prepareStep,
	"quiesce":          (*lrWorld).quiesceStep,
	"commitActivation": (*lrWorld).commitStep,
	"abort":            (*lrWorld).abortStep,
}

func lrHappened(_ *lrWorld, o outcome) (string, error) { return o.Result, nil }

func (w *lrWorld) pick(name string) (any, error) {
	v, ok := w.state().picks[name].(modelreplay.Variant)
	if !ok || v.Tag != "Some" {
		return nil, fmt.Errorf("no nondeterministic pick %s", name)
	}
	return plain(v.Value)
}

func (w *lrWorld) pickString(name string) (string, error) {
	v, err := w.pick(name)
	if err != nil {
		return "", err
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("the pick %s is %v, not a string", name, v)
	}
	return s, nil
}

func (w *lrWorld) pickInto(name string, into any) error {
	v, err := w.pick(name)
	if err != nil {
		return err
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, into)
}

func lrRequester(who string) string {
	if who == "" {
		return "ses_lease_nobody"
	}
	return lrSession(who)
}

func lrPair(p pair) rolelease.Pair {
	return rolelease.Pair{Generation: uint64(p.Generation), Count: uint64(p.Count)}
}

func lrIsMarker(c rolelease.MailboxCopy) bool {
	return slices.ContainsFunc(c.Headers, func(h native.HeaderField) bool { return h.Name == native.HeaderMarker })
}

func (w *lrWorld) publishStep(o outcome) (string, error) {
	route, err := rolelease.DecideSendRoute(w.read(), rolelease.NoLeaseCall{}, false)
	if err != nil {
		return "", err
	}
	if route.Route != rolelease.RouteCanonical {
		return string(route.Route), nil
	}
	project := lrProject(o.Project)
	record, key, err := w.send(o.Pub, project, w.now())
	if err != nil {
		return "", err
	}
	p, err := rolelease.SendCopy(record, w.streamID(), w.lastOn(w.mailbox, lrSubject(project)))
	if err != nil {
		return "", err
	}
	if o.Result != "stored" {
		w.mailbox.DuplicateOnce(w.lastOn(w.mailbox, lrSubject(project)))
	}
	w.mailbox.NextStoredAt(w.now())
	published, err := w.mailbox.Publish(w.ctx, p)
	w.cut()
	if err != nil {
		return "", err
	}
	stored, err := w.mailbox.Get(w.ctx, published.Sequence)
	if err != nil {
		return "retry", nil
	}
	copy, err := rolelease.VerifyRoleCopy(record, published, stored)
	if errors.Is(err, rolelease.ErrCopyUnverified) {
		return "retry", nil
	}
	if err != nil {
		return "", err
	}
	if copy.Sequence != uint64(o.Seq) {
		return "", fmt.Errorf("the copy of %s is stored at %d, the model's at %d", lrPub(o.Pub), copy.Sequence, o.Seq)
	}
	if err := w.complete(key, copy, w.now()); err != nil {
		return "", err
	}
	return w.answerSend(key, project)
}

func (w *lrWorld) writeIndexStep(o outcome) (string, error) {
	record := w.recordOf(o.Pub)
	if record != nil && record.State == rolelease.SendSettled {
		return "stored", nil
	}
	if record != nil && record.Copy != nil {
		index, err := rolelease.IndexWrite(w.records[o.Pub], *record, *record.Copy)
		if err != nil {
			return "", err
		}
		if entry, ok := w.leases.Peek(index.Ops[0].Key); ok && !entry.Deleted {
			return "stored", nil
		}
	}
	index, ok := w.indexWrites[o.Pub]
	if !ok {
		return "unindexed", nil
	}
	switch err := w.apply(&index); {
	case errors.Is(err, rolelease.ErrConditionFailed):
		return "unindexed", nil
	case err != nil:
		return "", err
	}
	return "stored", nil
}

func (w *lrWorld) receiptRequest(who string, p pair, seq int64) rolelease.ReceiptRequest {
	project, pub := w.copyFacts(seq)
	return rolelease.ReceiptRequest{
		Session: lrRequester(who), ClientInstanceID: lrProcess(lrHolderProcess), Pair: lrPair(p), Scope: lrScope(who),
		Project: project, PublicationID: lrPub(pub), Sequence: uint64(seq),
	}
}

const lrHolderProcess = "p1"

type lrReceiptDecide func(read rolelease.LeaseRead, req rolelease.ReceiptRequest, e rolelease.CopyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error)

func (w *lrWorld) settleReceipt(req rolelease.ReceiptRequest, decide lrReceiptDecide, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
	for range 64 {
		d, err := decide(w.read(), req, w.evidence(req.Sequence), scan)
		if err != nil {
			return d, err
		}
		scan = d.Scan
		switch {
		case d.Outcome == rolelease.ReceiptRetry && d.Help == rolelease.HelpScan:
			if scan, err = rolelease.ScanPrefix(w.ctx, w.mailbox, scan, lrPage); err != nil {
				return d, err
			}
			continue
		case d.Write != nil:
			return d, w.apply(d.Write)
		}
		return d, nil
	}
	return rolelease.ReceiptDecision{}, errors.New("the receipt reached no answer in 64 attempts")
}

func lrReceiptResult(d rolelease.ReceiptDecision) string {
	switch d.Outcome {
	case rolelease.ReceiptCommitted, rolelease.ReceiptSettled:
		return "success"
	case rolelease.ReceiptRetry:
		return "retry"
	case rolelease.ReceiptOtherHolder, rolelease.ReceiptOtherPair, rolelease.ReceiptNotOwed:
		return "refused"
	}
	return string(d.Outcome)
}

func (w *lrWorld) receiptStep(o outcome) (string, error) {
	d, err := w.settleReceipt(w.receiptRequest(o.Who, o.Pair, o.Seq), rolelease.DecideReceipt, rolelease.PrefixScan{})
	return lrReceiptResult(d), err
}

func (w *lrWorld) attemptPick() (string, attempt, error) {
	id, err := w.pickString("attempt")
	if err != nil {
		return "", attempt{}, err
	}
	x, ok := w.before().World.Attempts[id]
	if !ok {
		return "", attempt{}, fmt.Errorf("the host journal holds no attempt %s", id)
	}
	return id, x, nil
}

func (w *lrWorld) completeAttemptStep(o outcome) (string, error) {
	_, x, err := w.attemptPick()
	if err != nil {
		return "", err
	}
	d, err := w.settleReceipt(w.receiptRequest(x.Session, x.Pair, x.Seq), rolelease.DecideReceipt, rolelease.PrefixScan{})
	return lrReceiptResult(d), err
}

var lrProofs = map[string]rolelease.CancellationProof{
	"all":     {Current: rolelease.AttemptsJoined, Inherited: rolelease.AttemptsJoined},
	"current": {Current: rolelease.AttemptsJoined, Inherited: rolelease.AttemptsTimedOut},
	"stop":    {Current: rolelease.AttemptsLocalStop, Inherited: rolelease.AttemptsLocalStop},
}

func (w *lrWorld) cancelReceiptStep(o outcome) (string, error) {
	proof, err := w.pickString("proof")
	if err != nil {
		return "", err
	}
	project, _ := w.copyFacts(o.Seq)
	if !rolelease.CancellationPermitted(w.projectState(project), uint64(o.Seq), lrProofs[proof]) {
		return "refused", nil
	}
	l := w.before().Lease
	d, err := w.settleReceipt(w.receiptRequest(l.Holder, l.Pair, o.Seq), rolelease.DecideReceipt, rolelease.PrefixScan{})
	return lrReceiptResult(d), err
}

func (w *lrWorld) claimRequest(who string) rolelease.ClaimRequest {
	var projects []string
	for _, p := range sees[who] {
		projects = append(projects, lrProject(p))
	}
	return rolelease.ClaimRequest{
		Session: lrSession(who), ClientInstanceID: lrProcess(lrHolderProcess), Context: lrContext(who), Projects: projects,
		Mode: rolelease.ClaimHard, NativeSession: true, Coordinator: true,
	}
}

func (w *lrWorld) claimStep(o outcome) (string, error) {
	d, err := rolelease.DecideClaim(w.ctx, w.read(), w.claimRequest(o.Who), w.presence, leasetest.NoMarkOf(w.read()), w.now(), false)
	if err != nil {
		return "", err
	}
	switch {
	case d.Outcome == rolelease.ClaimGranted:
		return "granted", w.apply(d.Write)
	case d.Outcome == rolelease.ClaimUnavailable, d.Outcome == rolelease.ClaimNoLease && d.NoLease.Directive == rolelease.NoLeaseUnavailable:
		return "unavailable", nil
	}
	return string(d.Outcome), nil
}

func (w *lrWorld) holderRelease(instance string) (rolelease.ReleaseDecision, error) {
	l := w.before().Lease
	return rolelease.DecideRelease(w.ctx, w.read(), rolelease.ReleaseRequest{
		Session: lrSession(l.Holder), ClientInstanceID: instance, NamesLaneTopic: true,
	}, w.presence)
}

func (w *lrWorld) releaseStep(outcome) (string, error) {
	d, err := w.holderRelease(lrProcess(w.before().Lease.Process))
	if err != nil {
		return "", err
	}
	if d.Outcome == rolelease.ReleaseReleased {
		return "released", w.apply(d.Write)
	}
	return string(d.Outcome), nil
}

func (w *lrWorld) handBackStep(outcome) (string, error) {
	d, err := w.holderRelease("")
	if err != nil {
		return "", err
	}
	if d.Outcome == rolelease.ReleaseHandedBack {
		return "marked", w.apply(d.Write)
	}
	return string(d.Outcome), nil
}

func (w *lrWorld) reapStep(outcome) (string, error) {
	d, err := rolelease.DecideReap(w.ctx, w.read(), w.presence, leasetest.NoMarkOf(w.read()), w.now())
	if err != nil {
		return "", err
	}
	if d.Outcome == rolelease.ReapReaped {
		return "released", w.apply(d.Write)
	}
	return string(d.Outcome), nil
}

func (w *lrWorld) mailboxPosition() rolelease.StreamPosition {
	info, _ := w.mailbox.Info(w.ctx)
	return rolelease.StreamPosition{StreamID: info.StreamID, Sequence: info.LastSequence}
}

func (w *lrWorld) adapterCutStep(outcome) (string, error) {
	a, err := w.active()
	if err != nil {
		return "", err
	}
	to := rolelease.SideListener
	if a.Side == rolelease.SideListener {
		to = rolelease.SideRoleService
	}
	d, err := rolelease.DecideAdapterCut(w.read(), rolelease.CutRequest{Pair: a.Pair, Side: a.Side, SideSeq: a.SideSeq, To: to, Barrier: w.mailboxPosition()})
	if err != nil {
		return "", err
	}
	if d.Outcome == rolelease.CutApplied {
		return "cut", w.apply(d.Write)
	}
	return string(d.Outcome), nil
}

func (w *lrWorld) crashStep(o outcome) (string, error) {
	w.paused, w.scan = nil, nil
	return o.Result, nil
}

func (w *lrWorld) expiryTarget(project string) (*rolelease.MailboxCopy, error) {
	a, err := w.active()
	if err != nil {
		return nil, err
	}
	state := a.Projects[project]
	for _, c := range w.subjectCopies(project) {
		if !lrIsMarker(c) && c.Sequence > state.SettledThrough() && !state.Retention.Covers(c.Sequence) {
			return &c, nil
		}
	}
	return nil, nil
}

func (w *lrWorld) decideExpiry(o outcome) (rolelease.ExpiryDecision, string, error) {
	project := lrProject(o.Project)
	c, err := w.expiryTarget(project)
	if err != nil || c == nil {
		return rolelease.ExpiryDecision{}, "no_target", err
	}
	if c.Sequence != uint64(o.Seq) {
		return rolelease.ExpiryDecision{}, "", fmt.Errorf("the expiry of %s takes the copy at %d, the model's %d", project, c.Sequence, o.Seq)
	}
	record, err := w.findRecord(w.modelPub(c.PublicationID))
	if err != nil {
		return rolelease.ExpiryDecision{}, "", err
	}
	d, err := w.impl.expire(w, w.read(), *c, record, w.now())
	if err != nil || d.Outcome != rolelease.ExpiryDecided {
		return d, string(d.Outcome), err
	}
	return d, "", nil
}

func (w *lrWorld) expireStep(o outcome) (string, error) {
	d, refused, err := w.decideExpiry(o)
	if err != nil || refused != "" {
		return refused, err
	}
	return "expired", w.apply(d.Write)
}

func (w *lrWorld) expiryPauseStep(o outcome) (string, error) {
	d, refused, err := w.decideExpiry(o)
	if err != nil || refused != "" {
		return refused, err
	}
	w.paused = &lrPaused{write: d.Write, project: lrProject(o.Project), seq: uint64(o.Seq)}
	return "paused", nil
}

func (w *lrWorld) expiryResumeStep(outcome) (string, error) {
	p := w.paused
	if p == nil {
		return "", errors.New("no expiry decision is paused")
	}
	w.paused = nil
	switch err := w.apply(p.write); {
	case errors.Is(err, rolelease.ErrConditionFailed):
		return "retry", nil
	case err != nil:
		return "", err
	}
	return "expired", nil
}

func (w *lrWorld) slotProgress(project string, slot rolelease.PendingSlot) (rolelease.NoticeProgress, error) {
	if slot.Notice == nil {
		return rolelease.NoticeProgress{}, nil
	}
	return rolelease.NoticeProgress{Marker: w.findMarker(project, *slot.Notice), Notice: w.findNotice(slot), Start: w.start(slot)}, nil
}

func (w *lrWorld) refusalProgress(project string, slot rolelease.PendingSlot) (rolelease.RefusalProgress, error) {
	dl, err := w.deadLetter(project, *slot.Refusal)
	if err != nil {
		return rolelease.RefusalProgress{}, err
	}
	return rolelease.RefusalProgress{DeadLetter: dl, Notice: w.findNotice(slot), Start: w.start(slot)}, nil
}

func (w *lrWorld) storeMarkerStep(o outcome) (string, error) {
	project := lrProject(o.Project)
	state := w.projectState(project)
	switch slot := state.Pending; {
	case slot == nil:
		return "empty", nil
	case slot.Notice != nil:
		progress, _ := w.slotProgress(project, *slot)
		switch step := rolelease.NextNoticeStep(slot, progress); step {
		case rolelease.NoticePublish:
			return string(slot.Notice.Reason), nil
		case rolelease.NoticeStoreMarker:
		default:
			return string(step), nil
		}
		p, err := rolelease.GapMarker(lrRole, project, *slot.Notice)
		if err != nil {
			return "", err
		}
		_, err = w.publish(w.mailbox, p)
		return string(slot.Notice.Reason), err
	default:
		progress, err := w.refusalProgress(project, *slot)
		if err != nil {
			return "", err
		}
		if progress.DeadLetter != nil {
			return "refused", nil
		}
		if step := rolelease.NextRefusalStep(state, progress); step != rolelease.RefusalStoreDeadLetter {
			return string(step), nil
		}
		p, err := rolelease.RefusalDeadLetter(w.deadLetterInput(project, *slot.Refusal), w.lastOn(w.notes, lrDeadLetterSubject(project)))
		if err != nil {
			return "", err
		}
		_, err = w.publish(w.notes, p)
		return "refused", err
	}
}

func (w *lrWorld) storeNoticeStep(o outcome) (string, error) {
	project := lrProject(o.Project)
	state := w.projectState(project)
	switch slot := state.Pending; {
	case slot == nil:
		return "empty", nil
	case slot.Notice != nil:
		progress, _ := w.slotProgress(project, *slot)
		switch step := rolelease.NextNoticeStep(slot, progress); {
		case step == rolelease.NoticeClear && progress.Notice != nil:
			return string(slot.Notice.Reason), nil
		case step != rolelease.NoticePublish:
			return string(step), nil
		}
		return string(slot.Notice.Reason), w.publishNotice(*slot)
	default:
		progress, err := w.refusalProgress(project, *slot)
		if err != nil {
			return "", err
		}
		switch step := rolelease.NextRefusalStep(state, progress); {
		case step == rolelease.RefusalClear && progress.Notice != nil:
			return "refused", nil
		case step != rolelease.RefusalPublishNotice:
			return string(step), nil
		}
		return "refused", w.publishNotice(*slot)
	}
}

func (w *lrWorld) clearSlotStep(o outcome) (string, error) {
	project := lrProject(o.Project)
	state := w.projectState(project)
	switch slot := state.Pending; {
	case slot == nil:
		return "empty", nil
	case slot.Notice != nil:
		progress, _ := w.slotProgress(project, *slot)
		if step := rolelease.NextNoticeStep(slot, progress); step != rolelease.NoticeClear {
			return string(step), nil
		}
		decided, err := w.decided(slot.Notice.PublicationID)
		if err != nil {
			return "", err
		}
		batch, err := rolelease.ClearPendingNotice(w.read(), project, *slot.Notice, progress, decided)
		if err != nil {
			return "", err
		}
		return string(slot.Notice.Reason), w.clear(batch, slot.Notice.PublicationID)
	default:
		progress, err := w.refusalProgress(project, *slot)
		if err != nil {
			return "", err
		}
		if step := rolelease.NextRefusalStep(state, progress); step != rolelease.RefusalClear {
			return string(step), nil
		}
		decided, err := w.decided(slot.Refusal.PublicationID)
		if err != nil {
			return "", err
		}
		batch, err := rolelease.ClearRefusal(w.read(), project, *slot.Refusal, progress, decided)
		if err != nil {
			return "", err
		}
		return "refused", w.clear(batch, slot.Refusal.PublicationID)
	}
}

func (w *lrWorld) refusalMoveStep(o outcome) (string, error) {
	project := lrProject(o.Project)
	state := w.projectState(project)
	slot := state.Pending
	if slot == nil || slot.Refusal == nil {
		return "empty", nil
	}
	progress, err := w.refusalProgress(project, *slot)
	if err != nil {
		return "", err
	}
	if step := rolelease.NextRefusalStep(state, progress); step != rolelease.RefusalMovePosition {
		return string(step), nil
	}
	batch, err := rolelease.MoveRefusedPosition(w.read(), project, *slot.Refusal, progress)
	if err != nil {
		return "", err
	}
	return "moved", w.apply(batch)
}

func (w *lrWorld) refuseStep(o outcome) (string, error) {
	l := w.before().Lease
	req := rolelease.RefusalRequest{Receipt: w.receiptRequest(l.Holder, l.Pair, o.Seq), Reason: lrRefusalReason(o.Pub)}
	d, err := w.settleReceipt(req.Receipt, func(read rolelease.LeaseRead, r rolelease.ReceiptRequest, e rolelease.CopyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
		return rolelease.DecideRefusal(read, rolelease.RefusalRequest{Receipt: r, Reason: req.Reason}, e, scan)
	}, rolelease.PrefixScan{})
	switch d.Outcome {
	case rolelease.ReceiptRefusalInstalled, rolelease.ReceiptSettled:
		return "success", err
	case rolelease.ReceiptInputClaimed:
		return "refused", err
	}
	return lrReceiptResult(d), err
}

func (w *lrWorld) compactStep(o outcome) (string, error) {
	project := lrProject(o.Project)
	d, err := rolelease.DecideRetention(w.read(), project, w.subjectCopies(project), w.now())
	if err != nil {
		return "", err
	}
	if d.Descriptor == nil {
		return "uncovered", nil
	}
	return "covered", w.apply(d.Write)
}

func (w *lrWorld) compactDeleteStep(o outcome) (string, error) {
	project, _ := w.copyFacts(o.Seq)
	l, _, err := w.current()
	if err != nil {
		return "", err
	}
	deletes, err := rolelease.RetentionDeletes(l, project, w.subjectCopies(project))
	if err != nil {
		return "", err
	}
	if !slices.Contains(deletes, uint64(o.Seq)) {
		return "kept", nil
	}
	return "deleted", w.mailbox.Delete(uint64(o.Seq))
}

func (w *lrWorld) sweepStep(o outcome) (string, error) {
	return "deleted", w.mailbox.Delete(uint64(o.Seq))
}

func (w *lrWorld) purgeAdmissionStep(o outcome) (string, error) {
	key, read, found, err := rolelease.FindAdmission(w.ctx, w.leases, w.gen, lrIDHash(o.Pub))
	if err != nil || !found {
		return "missing", err
	}
	record, err := rolelease.DecodeAdmissionRecord(key, read.Value)
	if err != nil {
		return "", err
	}
	lease := w.read()
	if record.Send.State == rolelease.SendStored {
		held, _, err := w.current()
		if err != nil {
			return "", err
		}
		_, settled, err := rolelease.SettleSendRecord(key, read, held, nil)
		if err != nil {
			return "unsettled", err
		}
		if err := w.apply(&settled); err != nil {
			return "", err
		}
		if read, err = w.leases.Get(w.ctx, key); err != nil {
			return "", err
		}
	}
	var index *rolelease.Entry
	if record.Send.Copy != nil {
		info, err := rolelease.ParseKey(key)
		if err != nil {
			return "", err
		}
		indexKey, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindIndex, Generation: info.Generation, Role: record.Send.Role, Project: record.Send.Project, Sequence: record.Send.Copy.Sequence})
		if err != nil {
			return "", err
		}
		if entry, ok := w.leases.Peek(indexKey); ok {
			index = &entry
		}
	}
	batch, err := rolelease.PurgeSendRecord(key, read, index, lease, w.now())
	if err != nil {
		return "kept", err
	}
	return "purged", w.apply(&batch)
}

func (w *lrWorld) deliverStep(o outcome) (string, error) {
	project := lrProject(o.Project)
	l, _, err := w.current()
	if err != nil {
		return "", err
	}
	position := max(uint64(w.host[o.Project]), w.projectState(project).Handled)
	for _, c := range w.subjectCopies(project) {
		if c.Sequence <= position {
			continue
		}
		if c.Sequence != uint64(o.Seq) {
			return "", fmt.Errorf("the host's next message of %s is at %d, the model's at %d", project, c.Sequence, o.Seq)
		}
		w.host[o.Project] = int64(c.Sequence)
		d, err := rolelease.DeliverCopy(l, c, w.recordOf(w.modelPub(c.PublicationID)))
		if err != nil || !d.Data {
			return "gap", err
		}
		return "data", nil
	}
	return "none", nil
}

func lrInputResult(d rolelease.InputClaimDecision) string {
	switch d.Outcome {
	case rolelease.InputNotHolder, rolelease.InputForbidden, rolelease.InputNoLease, rolelease.InputUnavailable:
		return "refused"
	}
	return string(d.Outcome)
}

func (w *lrWorld) claimInput(who string, p pair, attempt string, seq int64) (string, error) {
	project, pub := w.copyFacts(seq)
	var stored *rolelease.MailboxCopy
	if c, err := w.mailbox.Get(w.ctx, uint64(seq)); err == nil {
		stored = &c
	}
	d, err := rolelease.DecideInputClaim(w.read(), rolelease.InputClaimRequest{
		Session: lrRequester(who), ClientInstanceID: lrProcess(lrHolderProcess), Pair: lrPair(p), Scope: lrScope(who),
		Binding: rolelease.InputBinding{AttemptID: attempt, PublicationID: lrPub(pub), Role: lrRole, Project: project, StreamID: w.streamID(), Sequence: uint64(seq)},
	}, stored, w.recordOf(pub))
	if err != nil {
		return "", err
	}
	return lrInputResult(d), w.apply(d.Write)
}

func (w *lrWorld) inputClaimStep(o outcome) (string, error) {
	attempts := w.before().World.Attempts
	for _, id := range []string{"x1", "x2", "x3"} {
		if _, taken := attempts[id]; !taken {
			l := w.before().Lease
			return w.claimInput(l.Holder, l.Pair, id, o.Seq)
		}
	}
	return "", errors.New("the host has no attempt id left")
}

func (w *lrWorld) replayClaimStep(outcome) (string, error) {
	id, x, err := w.attemptPick()
	if err != nil {
		return "", err
	}
	return w.claimInput(x.Session, x.Pair, id, x.Seq)
}

var lrAttemptEvidence = map[string]rolelease.AttemptEvidence{
	"ended":      rolelease.AttemptsJoined,
	"admitted":   rolelease.AttemptsAdmitted,
	"authorized": rolelease.AttemptsTimedOut,
	"stopped":    rolelease.AttemptsLocalStop,
}

func (w *lrWorld) clearOwnerStep(outcome) (string, error) {
	id, x, err := w.attemptPick()
	if err != nil {
		return "", err
	}
	project, pub := w.copyFacts(x.Seq)
	owner := rolelease.InputOwner{
		Session: lrSession(x.Session), ClientInstanceID: lrProcess(lrHolderProcess), Pair: lrPair(x.Pair), AttemptID: id,
		PublicationID: lrPub(pub), Role: lrRole, Project: project, StreamID: w.streamID(), Sequence: uint64(x.Seq),
	}
	d, err := rolelease.DecideOwnerClear(w.read(), owner, lrAttemptEvidence[x.State])
	if err != nil {
		return "", err
	}
	if d.Outcome == rolelease.ClearCleared {
		return "cleared", w.apply(d.Write)
	}
	return "refused", nil
}

func (w *lrWorld) boundary(req rolelease.BoundaryRequest) (rolelease.BoundaryOutcome, error) {
	d, err := rolelease.DecideLegacyBoundary(w.read(), req)
	if err != nil {
		return "", err
	}
	return d.Outcome, w.apply(d.Write)
}

func (w *lrWorld) gateAndDrain(drainOnly string) (rolelease.BoundaryOutcome, error) {
	id := drainOnly
	if id == "" {
		w.boundaries++
		id = fmt.Sprintf("%032x", 0xb000+w.boundaries)
		if outcome, err := w.boundary(rolelease.BoundaryRequest{ID: id, Step: rolelease.BoundaryCloseGate}); err != nil || outcome != rolelease.BoundaryApplied {
			return outcome, err
		}
	}
	return w.boundary(rolelease.BoundaryRequest{ID: id, Step: rolelease.BoundaryDrain})
}

func (w *lrWorld) closeGateStep(outcome) (string, error) {
	outcome, err := w.gateAndDrain("")
	if err != nil || outcome != rolelease.BoundaryApplied {
		return string(outcome), err
	}
	return "closed", nil
}

func (w *lrWorld) captureBoundaryStep(outcome) (string, error) {
	a, err := w.active()
	if err != nil {
		return "", err
	}
	b := a.PendingBoundary
	switch {
	case b == nil:
		if outcome, err := w.gateAndDrain(""); err != nil || outcome != rolelease.BoundaryApplied {
			return string(outcome), err
		}
	case b.Phase == rolelease.BoundaryGateClosed:
		if outcome, err := w.gateAndDrain(b.ID); err != nil || outcome != rolelease.BoundaryApplied {
			return string(outcome), err
		}
	}
	if a, err = w.active(); err != nil {
		return "", err
	}
	outcome, err := w.boundary(rolelease.BoundaryRequest{ID: a.PendingBoundary.ID, Step: rolelease.BoundaryCapture, Captured: w.mailboxPosition()})
	if err != nil || outcome != rolelease.BoundaryApplied {
		return string(outcome), err
	}
	return "captured", nil
}

func (w *lrWorld) endConservatismStep(outcome) (string, error) {
	a, err := w.active()
	if err != nil {
		return "", err
	}
	if a.PendingBoundary == nil {
		return "no_boundary", nil
	}
	outcome, err := w.boundary(rolelease.BoundaryRequest{ID: a.PendingBoundary.ID, Step: rolelease.BoundaryEnd, Projects: []string{lrProject("a"), lrProject("b")}})
	if err != nil || outcome != rolelease.BoundaryApplied {
		return string(outcome), err
	}
	return "ended", nil
}

func (w *lrWorld) scanStartStep(o outcome) (string, error) {
	l := w.before().Lease
	d, err := rolelease.DecideReceipt(w.read(), w.receiptRequest(l.Holder, l.Pair, o.Seq), w.evidence(uint64(o.Seq)), rolelease.PrefixScan{})
	if err != nil {
		return "", err
	}
	if d.Outcome == rolelease.ReceiptRetry && d.Help == rolelease.HelpScan {
		w.scan = &d.Scan
	}
	return lrReceiptResult(d), nil
}

func (w *lrWorld) scanPageStep(o outcome) (string, error) {
	if w.scan == nil {
		return "", errors.New("no prefix continuation is kept")
	}
	target := w.before().Replicas.Scan.Target
	if o.Seq < target {
		if !w.scan.Complete() && w.scan.Blocker == nil {
			next, err := rolelease.ScanPrefix(w.ctx, w.mailbox, *w.scan, lrPage)
			if err != nil {
				return "", err
			}
			w.scan = &next
		}
		if w.scan.Blocker != nil {
			return "blocked", nil
		}
		return "retry", nil
	}
	l := w.before().Lease
	scan := *w.scan
	w.scan = nil
	d, err := w.settleReceipt(w.receiptRequest(l.Holder, l.Pair, target), rolelease.DecideReceipt, scan)
	return lrReceiptResult(d), err
}

func (w *lrWorld) keyRead(key string) rolelease.KeyRead {
	entry, ok := w.leases.Peek(key)
	return rolelease.KeyRead{Entry: entry, Found: ok}
}

func (w *lrWorld) headRead() (rolelease.HeadRead, error) {
	key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindControlHead, Generation: w.gen, Role: lrRole})
	if err != nil {
		return rolelease.HeadRead{}, err
	}
	entry, ok := w.leases.Peek(key)
	if !ok || entry.Deleted {
		return rolelease.HeadRead{}, nil
	}
	head, err := rolelease.DecodeControlHead(key, entry.Value)
	return rolelease.HeadRead{Head: head, Revision: entry.Revision, Found: true}, err
}

func (w *lrWorld) activationID() string { return lrActivationID(w.state().Lease.Activation.ID) }

func (w *lrWorld) prepareStep(outcome) (string, error) {
	record, err := w.record()
	if err != nil {
		return "", err
	}
	head, err := w.headRead()
	if err != nil {
		return "", err
	}
	rebuilt, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindRebuilt, Generation: w.gen})
	if err != nil {
		return "", err
	}
	prepared, err := rolelease.DecidePrepare(rolelease.PrepareRequest{
		Generation: w.gen, RecoveryID: lrRecoveryID, Role: lrRole, ActivationID: w.activationID(), Mover: rolelease.MoverOperator, At: w.now(),
		AccountsMoved: w.keyRead(rolelease.AccountsMovedKey), Rebuilt: w.keyRead(rebuilt), Lease: record, Head: head,
	})
	if err != nil {
		return "", err
	}
	return "activating", w.apply(prepared.Batch)
}

func (w *lrWorld) quiesceStep(outcome) (string, error) {
	record, err := w.record()
	if err != nil {
		return "", err
	}
	w.legacyRev++
	batch, err := rolelease.DecideQuiesce(rolelease.QuiesceRequest{
		Lease: record, ActivationID: w.activationID(), At: w.now(),
		Evidence: rolelease.Quiesced{
			Boundary:      w.mailboxPosition(),
			LegacyBase:    rolelease.LegacyBase{Revision: w.legacyRev, Absent: w.before().Store[leaseRole].Kind != "claim"},
			FenceAck:      rolelease.StreamPosition{StreamID: lrNotesStream, Sequence: 1},
			ListenerDrain: &rolelease.ListenerDrain{DrainAnswer: 1},
		},
	})
	if err != nil {
		return "", err
	}
	return "quiesced", w.apply(batch)
}

func (w *lrWorld) commitStep(outcome) (string, error) {
	record, err := w.record()
	if err != nil {
		return "", err
	}
	var holder *rolelease.Holder
	if legacy := w.before().Store[leaseRole]; legacy.Kind == "claim" {
		holder = &rolelease.Holder{Session: lrSession(legacy.Session), ClientInstanceID: lrProcess(legacy.Process), LivePushContext: lrContext(legacy.Session)}
	}
	committed, err := rolelease.DecideCommit(rolelease.CommitRequest{
		Lease: record, ActivationID: lrActivationID(w.before().Lease.Activation.ID), Mover: rolelease.MoverOperator, At: w.now(),
		ScanID: fmt.Sprintf("%032x", 0x5ca0000+w.k), Holder: holder,
	})
	if err != nil {
		return "", err
	}
	return "active", w.apply(&committed.Batch)
}

func (w *lrWorld) abortStep(outcome) (string, error) {
	record, err := w.record()
	if err != nil {
		return "", err
	}
	head, err := w.headRead()
	if err != nil {
		return "", err
	}
	batch, err := rolelease.DecideAbort(rolelease.AbortRequest{Lease: record, ActivationID: lrActivationID(w.before().Lease.Activation.ID), Head: head, At: w.now()})
	if err != nil {
		return "", err
	}
	return "aborted", w.apply(batch)
}

func (w *lrWorld) quietStep(action string) error {
	switch action {
	case "legacyClaim", "legacyRelease":
		w.legacyRev++
	case "leaseDestinationRead", "leaseDestinationCommit":
	default:
		return fmt.Errorf("unrecognized action %q with no lease outcome", action)
	}
	return nil
}
