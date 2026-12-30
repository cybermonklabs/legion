package roleepoch_test

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

type lrStep func(w *lrWorld, o outcome) (string, error)

var lrSteps = map[string]lrStep{
	"publish":          (*lrWorld).publishStep,
	"publishUnseen":    (*lrWorld).publishUnseenStep,
	"publishDuplicate": (*lrWorld).publishDuplicateStep,
	"storeCopy":        (*lrWorld).publishStep,
	"endSend":          (*lrWorld).endSendStep,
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
	"fileStoreRestart": (*lrWorld).fileStoreRestartStep,
	"legacyExpose":     (*lrWorld).legacyExposeStep,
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
	"legacyClaim":      (*lrWorld).legacyWriteStep,
	"legacyRelease":    (*lrWorld).legacyWriteStep,

	"leaseDestinationRead":   lrHappened,
	"leaseDestinationCommit": lrHappened,
}

func lrHappened(_ *lrWorld, o outcome) (string, error) { return o.Result, nil }

func (w *lrWorld) fileStoreRestartStep(outcome) (string, error) {
	for _, c := range w.mailbox.Stored() {
		kept := lrHeader(c, native.HeaderNatsTTL)
		if kept == native.RoleCopyTTL {
			continue
		}
		ttl, err := time.ParseDuration(kept)
		if err != nil {
			return "", fmt.Errorf("the time-to-live of the copy at %d: %w", c.Sequence, err)
		}
		if w.now().Before(c.StoredAt.Add(ttl)) {
			continue
		}
		if err := w.mailbox.Delete(c.Sequence); err != nil {
			return "", err
		}
	}
	return "restarted", nil
}

func lrRequester(who string) string {
	if who == "" {
		return "ses_lease_nobody"
	}
	return lrSession(who)
}

// lrGenerationCounts is the model's COUNTS.
const lrGenerationCounts = 100

// lrPair is the core's pair of the model's lease pair p: as many holder changes after the start of its
// generation's counts.
func lrPair(p pair) rolelease.Pair {
	if p == (pair{}) {
		return rolelease.Pair{}
	}
	return leasetest.Pair(uint64(p.Generation), uint64(p.Count-p.Generation*lrGenerationCounts))
}

func lrIsMarker(c rolelease.MailboxCopy) bool {
	return slices.ContainsFunc(c.Headers, func(h native.HeaderField) bool { return h.Name == native.HeaderMarker })
}

var lrAuthorities = map[rolelease.SendRoute]rolelease.RoleAuthority{
	rolelease.RouteCanonical:   rolelease.AuthorityLease,
	rolelease.RouteNoLease:     rolelease.AuthorityNoLease,
	rolelease.RouteUnavailable: rolelease.AuthorityMoving,
}

func (w *lrWorld) publishStep(o outcome) (string, error) {
	return w.publishAs(o, lrProject(o.Project))
}

func (w *lrWorld) publishUnseenStep(o outcome) (string, error) { return w.publishAs(o) }

func (w *lrWorld) publishDuplicateStep(o outcome) (string, error) {
	w.mailbox.DuplicateOnce(w.lastOn(w.mailbox, lrSubject(lrProject(o.Project))))
	return w.publishStep(o)
}

func (w *lrWorld) admitSend(project string, seen []string) (rolelease.SendAdmission, error) {
	route, err := rolelease.DecideSendRoute(w.read(), rolelease.NoLeaseCall{}, false)
	if err != nil {
		return rolelease.SendAdmission{}, err
	}
	in := rolelease.SendAdmissionInput{
		Sender: lrVerified(seen), Project: project, SourceSession: lrSender, Mode: rolelease.ModeOrdinary, Authority: lrAuthorities[route.Route],
	}
	if held, _, err := w.current(); err != nil {
		return rolelease.SendAdmission{}, err
	} else if a := held.Active; a != nil && a.Holder != nil {
		in.Holder = &rolelease.HolderSnapshot{Session: a.Holder.Session, Process: a.Holder.ClientInstanceID, State: rolelease.HolderLive, Pair: a.Pair}
	}
	return w.impl.admit(in)
}

func (w *lrWorld) publishAs(o outcome, seen ...string) (string, error) {
	project := lrProject(o.Project)
	lookup, err := w.lookUp(o.Pub, seen)
	if err != nil || lookup.Step != rolelease.LookupNew {
		return string(lookup.Step), err
	}
	admission, err := w.admitSend(project, seen)
	switch {
	case err != nil:
		return "", err
	case admission.Choice == rolelease.ChooseRefusal:
		head, err := w.headRead()
		if err != nil {
			return "", err
		}
		_, batch, err := rolelease.AdmitRefusal(lrSend(o.Pub, project, w.now()), lookup, &rolelease.LegacyRoute{Lease: w.read(), Head: head}, *admission.Answer)
		if err != nil {
			return "", fmt.Errorf("record the refusal %s: %w", admission.Answer.Reason, err)
		}
		return fmt.Sprintf("%s %s", admission.Answer.Outcome, admission.Answer.Reason), w.apply(&batch)
	case admission.Choice != rolelease.ChooseCanonical:
		return string(admission.Choice), nil
	case *admission.Answer != (rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored}):
		return fmt.Sprintf("%+v", *admission.Answer), nil
	}
	key, copy, stored, err := w.storeCopy(o.Pub, project, lookup, w.now())
	switch {
	case err != nil:
		return "", err
	case !stored:
		return w.answerSend(key, project, w.now(), rolelease.ConditionPending)
	case copy.Sequence != uint64(o.Seq):
		return "", fmt.Errorf("the copy of %s is stored at %d, the model's at %d", lrPub(o.Pub), copy.Sequence, o.Seq)
	case o.Name != "storeCopy":
		return w.completeSend(key, copy, project)
	}
	record, _, err := w.admission(key)
	return string(record.State), err
}

func (w *lrWorld) completeSend(key string, copy rolelease.StoredCopy, project string) (string, error) {
	if err := w.complete(key, copy, w.now()); err != nil {
		return "", err
	}
	return w.answerSend(key, project, w.now(), "")
}

func (w *lrWorld) endSendStep(o outcome) (string, error) {
	key := w.records[o.Pub]
	record, read, err := w.admission(key)
	if err != nil {
		return "", err
	}
	d, err := rolelease.DecidePass(record, w.copyRead(record.Project), w.now())
	if err != nil || d.Step != rolelease.PassEnd {
		return string(d.Step), err
	}
	ended, batch, err := w.impl.end(w, key, read, w.now())
	if err != nil {
		return "", err
	}
	return string(ended.Answer.Reason), w.apply(batch)
}

func (w *lrWorld) writeIndexStep(o outcome) (string, error) {
	key, project := lrAdmissionKey(w.gen, o.Pub), lrProject(o.Project)
	record, _, err := w.admission(key)
	if err != nil {
		return "", err
	}
	d, err := rolelease.DecidePass(record, w.copyRead(project), w.now())
	if err != nil || d.Step != rolelease.PassComplete {
		return string(d.Step), err
	}
	return w.completeSend(key, d.Copy, project)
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

func (w *lrWorld) settleReceipt(req rolelease.ReceiptRequest, decide lrReceiptDecide, scan rolelease.PrefixScan, pages int) (rolelease.ReceiptDecision, error) {
	for page := 0; ; page++ {
		d, err := decide(w.read(), req, w.evidence(req.Sequence), scan)
		switch {
		case err != nil:
			return d, err
		case d.Write != nil:
			if err := w.apply(d.Write); err != nil || !d.Credit {
				return d, err
			}
			return d, w.endReceived(req)
		case d.Outcome != rolelease.ReceiptRetry || d.Help != rolelease.HelpScan || page == pages:
			return d, nil
		}
		if scan, err = w.scanPage(d.Scan); err != nil {
			return d, err
		}
	}
}

func (w *lrWorld) scanPage(scan rolelease.PrefixScan) (rolelease.PrefixScan, error) {
	lease, err := w.read().Record()
	if err != nil {
		return scan, err
	}
	return rolelease.ScanPrefix(w.ctx, w.leases, lease, w.mailbox, scan, lrPage)
}

func (w *lrWorld) endReceived(req rolelease.ReceiptRequest) error {
	pub := w.modelPub(req.PublicationID)
	decided, err := w.decided(req.PublicationID)
	if err != nil {
		return err
	}
	held, _, err := w.current()
	if err != nil {
		return err
	}
	record, err := rolelease.DecodeAdmissionRecord(decided.Key, decided.Read.Value)
	if err != nil {
		return err
	}
	if d := record.Send.Decision; d != nil && d.Owed {
		return nil
	}
	stored, err := w.storedCopy(decided.Key)
	if err != nil {
		return err
	}
	_, batch, err := rolelease.SettleSendRecord(decided.Key, decided.Read, held, stored)
	if err != nil {
		return fmt.Errorf("end the record of publication %d: %w", pub, err)
	}
	return w.apply(&batch)
}

func lrReceiptResult(d rolelease.ReceiptDecision) string {
	switch d.Outcome {
	case rolelease.ReceiptCommitted, rolelease.ReceiptSettled:
		return "success"
	case rolelease.ReceiptRefusalInstalled:
		return "installed"
	}
	return string(d.Outcome)
}

const lrReceiptPages = 64

func (w *lrWorld) received(o outcome, who string, p pair, seq int64) (string, error) {
	d, err := w.settleReceipt(w.receiptRequest(who, p, seq), rolelease.DecideReceipt, rolelease.PrefixScan{}, lrReceiptPages)
	return lrReceiptAnswer(o, d, err)
}

func lrReceiptAnswer(o outcome, d rolelease.ReceiptDecision, err error) (string, error) {
	if err == nil && (d.Position != uint64(o.Position) || d.Credit != o.Credit) {
		err = fmt.Errorf("the code answers %q at position %d with credit %t, the model %q at position %d with credit %t",
			lrReceiptResult(d), d.Position, d.Credit, o.Result, o.Position, o.Credit)
	}
	return lrReceiptResult(d), err
}

func (w *lrWorld) receiptStep(o outcome) (string, error) { return w.received(o, o.Who, o.Pair, o.Seq) }

func (w *lrWorld) journaled(id string) (attempt, error) {
	x, ok := w.before().World.Attempts[id]
	if !ok {
		return attempt{}, fmt.Errorf("the host journal holds no attempt %q", id)
	}
	return x, nil
}

func (w *lrWorld) completeAttemptStep(o outcome) (string, error) {
	x, err := w.journaled(o.Attempt)
	if err != nil {
		return "", err
	}
	return w.received(o, x.Session, x.Pair, x.Seq)
}

var lrProofs = map[string]rolelease.CancellationProof{
	"all":     {Current: rolelease.AttemptsJoined, Inherited: rolelease.AttemptsJoined},
	"current": {Current: rolelease.AttemptsJoined, Inherited: rolelease.AttemptsTimedOut},
	"stop":    {Current: rolelease.AttemptsLocalStop, Inherited: rolelease.AttemptsLocalStop},
}

func (w *lrWorld) cancelReceiptStep(o outcome) (string, error) {
	proof, ok := lrProofs[o.Proof]
	if !ok {
		return "", fmt.Errorf("%q is no cancellation proof", o.Proof)
	}
	if !rolelease.CancellationPermitted(proof) {
		return "refused", nil
	}
	l := w.before().Lease
	return w.received(o, l.Holder, l.Pair, o.Seq)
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
		w.facts.held[w.gen] = lrHeld{push: lrContext(o.Who), at: w.now()}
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
	barrier := w.mailboxPosition()
	d, err := rolelease.DecideAdapterCut(w.read(), rolelease.CutRequest{Pair: a.Pair, Side: a.Side, SideSeq: a.SideSeq, To: to, Barrier: barrier})
	if err != nil {
		return "", err
	}
	if d.Outcome == rolelease.CutApplied {
		w.facts.barrier = barrier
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
	var scan rolelease.PrefixScan
	for {
		d, err := w.impl.expire(w, w.read(), *c, record, scan, w.now())
		switch {
		case err != nil || d.Outcome == rolelease.ExpiryDecided:
			return d, "", err
		case d.Outcome != rolelease.ExpiryScan:
			return d, string(d.Outcome), nil
		}
		if scan, err = w.scanPage(d.Scan); err != nil {
			return d, "", err
		}
	}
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
	return rolelease.NoticeProgress{Marker: w.findMarker(project, *slot.Notice), Notice: w.findNotice(project, slot), Start: w.start(project, slot)}, nil
}

func (w *lrWorld) refusalProgress(project string, slot rolelease.PendingSlot) (rolelease.RefusalProgress, error) {
	dl, err := w.deadLetter(project, *slot.Refusal)
	if err != nil {
		return rolelease.RefusalProgress{}, err
	}
	return rolelease.RefusalProgress{DeadLetter: dl, DeadLetterRead: true, Notice: w.findNotice(project, slot), Start: w.start(project, slot)}, nil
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
	decided, err := w.decided(slot.Refusal.PublicationID)
	if err != nil {
		return "", err
	}
	batch, err := rolelease.MoveRefusedPosition(w.read(), project, *slot.Refusal, progress, decided)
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
	}, rolelease.PrefixScan{}, lrReceiptPages)
	if errors.Is(err, rolelease.ErrInvalidRequest) {
		return "malformed", nil
	}
	return lrReceiptAnswer(o, d, err)
}

func (w *lrWorld) compactStep(o outcome) (string, error) {
	project := lrProject(o.Project)
	read := w.read()
	records, err := w.admissions()
	if err != nil {
		return "", err
	}
	d, err := rolelease.DecideRetention(read, project, w.subjectCopies(project), records, w.now())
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
	read := w.read()
	records, err := w.admissions()
	if err != nil {
		return "", err
	}
	deletes, err := rolelease.RetentionDeletes(read, project, w.subjectCopies(project), records)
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
	held, err := w.record()
	if err != nil {
		return "", err
	}
	key, read, found, err := rolelease.FindAdmission(w.ctx, w.leases, held, lrIDHash(o.Pub), time.Time{})
	if err != nil || !found {
		return "missing", err
	}
	record, err := rolelease.DecodeAdmissionRecord(key, read.Value)
	if err != nil {
		return "", err
	}
	info, err := rolelease.ParseKey(key)
	if err != nil {
		return "", err
	}
	var index *rolelease.Entry
	if record.Send.Copy != nil {
		indexKey, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindIndex, Generation: info.Generation, Role: record.Send.Role, Project: record.Send.Project, Sequence: record.Send.Copy.Sequence})
		if err != nil {
			return "", err
		}
		if entry, ok := w.leases.Peek(indexKey); ok {
			index = &entry
		}
	}
	leaseKey, err := rolelease.LeaseKey(info.Generation, lrRole)
	if err != nil {
		return "", err
	}
	lease := w.readKey(leaseKey)
	group, err := rolelease.ReadTargetGroup(w.ctx, w.leases, lease, key, read)
	if err != nil {
		return "", err
	}
	batch, err := rolelease.PurgeSendRecord(key, read, index, group, lease, w.now())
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
	return string(d.Outcome), w.apply(d.Write)
}

func (w *lrWorld) inputClaimStep(o outcome) (string, error) {
	if _, taken := w.before().World.Attempts[o.Attempt]; taken || o.Attempt == "" {
		return "", fmt.Errorf("%q is no fresh attempt id", o.Attempt)
	}
	l := w.before().Lease
	return w.claimInput(l.Holder, l.Pair, o.Attempt, o.Seq)
}

func (w *lrWorld) replayClaimStep(o outcome) (string, error) {
	if _, err := w.journaled(o.Attempt); err != nil {
		return "", err
	}
	return w.claimInput(o.Who, o.Pair, o.Attempt, o.Seq)
}

var lrAttemptEvidence = map[string]rolelease.AttemptEvidence{
	"ended":      rolelease.AttemptsJoined,
	"admitted":   rolelease.AttemptsAdmitted,
	"authorized": rolelease.AttemptsTimedOut,
	"stopped":    rolelease.AttemptsLocalStop,
}

func (w *lrWorld) clearOwnerStep(o outcome) (string, error) {
	x, err := w.journaled(o.Attempt)
	if err != nil {
		return "", err
	}
	project, pub := w.copyFacts(x.Seq)
	owner := rolelease.InputOwner{
		Session: lrSession(x.Session), ClientInstanceID: lrProcess(lrHolderProcess), Pair: lrPair(x.Pair), AttemptID: o.Attempt,
		PublicationID: lrPub(pub), Role: lrRole, Project: project, StreamID: w.streamID(), Sequence: uint64(x.Seq),
	}
	d, err := rolelease.DecideOwnerClear(w.read(), owner, lrAttemptEvidence[x.State])
	if err != nil {
		return "", err
	}
	return string(d.Outcome), w.apply(d.Write)
}

func (w *lrWorld) boundary(req rolelease.BoundaryRequest) (rolelease.BoundaryOutcome, error) {
	d, err := rolelease.DecideLegacyBoundary(w.read(), req)
	if err != nil {
		return "", err
	}
	return d.Outcome, w.apply(d.Write)
}

// boundaryID is the pending boundary's id, or a new one that the lease does not hold.
func (w *lrWorld) boundaryID() string {
	if w.facts.boundary != "" {
		return w.facts.boundary
	}
	w.boundaries++
	return fmt.Sprintf("%032x", 0xb000+w.boundaries)
}

func (w *lrWorld) legacyExposeStep(outcome) (string, error) {
	a, err := w.active()
	switch {
	case err != nil:
		return "", err
	case !a.LegacyConservative:
		return "not conservative", nil
	case a.PendingBoundary != nil:
		return string(a.PendingBoundary.Phase), nil
	}
	return "shown", nil
}

func (w *lrWorld) closeGateStep(outcome) (string, error) {
	id := w.boundaryID()
	for _, step := range []rolelease.BoundaryStep{rolelease.BoundaryCloseGate, rolelease.BoundaryDrain} {
		if outcome, err := w.boundary(rolelease.BoundaryRequest{ID: id, Step: step}); err != nil || outcome != rolelease.BoundaryApplied {
			return string(outcome), err
		}
	}
	w.facts.boundary = id
	return "closed", nil
}

func (w *lrWorld) captureBoundaryStep(outcome) (string, error) {
	outcome, err := w.boundary(rolelease.BoundaryRequest{ID: w.boundaryID(), Step: rolelease.BoundaryCapture, Captured: w.mailboxPosition()})
	if err != nil || outcome != rolelease.BoundaryApplied {
		return string(outcome), err
	}
	return "captured", nil
}

func (w *lrWorld) endConservatismStep(outcome) (string, error) {
	outcome, err := w.boundary(rolelease.BoundaryRequest{ID: w.boundaryID(), Step: rolelease.BoundaryEnd, Projects: []string{lrProject("a"), lrProject("b")}})
	if err != nil || outcome != rolelease.BoundaryApplied {
		return string(outcome), err
	}
	w.facts.boundary = ""
	return "ended", nil
}

func (w *lrWorld) scanStartStep(o outcome) (string, error) {
	return w.continueScan(o, o.Seq, rolelease.PrefixScan{}, 0)
}

func (w *lrWorld) scanPageStep(o outcome) (string, error) {
	if w.scan == nil {
		return "", errors.New("no prefix continuation is kept")
	}
	return w.continueScan(o, w.before().Replicas.Scan.Target, *w.scan, 1)
}

func (w *lrWorld) continueScan(o outcome, target int64, scan rolelease.PrefixScan, pages int) (string, error) {
	l := w.before().Lease
	d, err := w.settleReceipt(w.receiptRequest(l.Holder, l.Pair, target), rolelease.DecideReceipt, scan, pages)
	w.scan = nil
	if d.Outcome == rolelease.ReceiptRetry {
		w.scan = &d.Scan
	}
	return lrReceiptAnswer(o, d, err)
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
	w.facts.deadline = w.now().Add(rolelease.ActivationWindow)
	if err := w.apply(prepared.Batch); err != nil {
		return "", err
	}
	closed, err := w.headRead()
	w.facts.prepareAck = closed.Revision
	return "activating", err
}

// drain reads the role's CONTROL keys as the server's one answer.
func (w *lrWorld) drain() (rolelease.DrainState, error) {
	headKey, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindControlHead, Generation: w.gen, Role: lrRole})
	if err != nil {
		return rolelease.DrainState{}, err
	}
	listing, err := w.leases.List(w.ctx, headKey, headKey+".>")
	if err != nil {
		return rolelease.DrainState{}, err
	}
	answer := rolelease.DrainAnswer{End: &rolelease.DrainEnd{}}
	for _, e := range slices.SortedFunc(slices.Values(listing.Entries), func(a, b rolelease.Entry) int { return cmp.Compare(a.Revision, b.Revision) }) {
		answer.Messages = append(answer.Messages, rolelease.DrainMessage{Entry: e, Previous: answer.End.Last})
		answer.End.Last = e.Revision
	}
	ended := map[string]bool{}
	for key := range w.ended {
		ended[key] = w.attemptEnded(key)
	}
	activation, before := lrActivationID(w.before().Lease.Activation.ID), w.facts.drain
	if before.Head.Head.Closed != activation {
		before = rolelease.DrainState{}
	}
	return rolelease.DecideDrain(w.gen, lrRole, activation, w.facts.prepareAck, answer, ended, before)
}

// claimReset states the claim reset of the activation: one leader read, made before the drain's first
// delete, or at the quiesce of a drain that deletes nothing.
func (w *lrWorld) claimReset(drain rolelease.DrainState) (rolelease.DrainState, error) {
	reset := drain.Reset
	if reset == (rolelease.LegacyBase{}) {
		w.legacyRev++
		reset = rolelease.LegacyBase{Revision: w.legacyRev, Absent: w.before().Store[leaseRole].Kind != "claim"}
	}
	drain, err := drain.WithReset(reset)
	w.facts.drain = drain
	return drain, err
}

func (w *lrWorld) endAttempt(key string) {
	entry, _ := w.leases.Peek(key)
	w.ended[key] = entry.Revision
}

func (w *lrWorld) attemptEnded(key string) bool {
	entry, stored := w.leases.Peek(key)
	return stored && !entry.Deleted && w.ended[key] == entry.Revision
}

func (w *lrWorld) quiesceStep(outcome) (string, error) {
	record, err := w.record()
	if err != nil {
		return "", err
	}
	drain, err := w.drain()
	if err != nil {
		return "", err
	}
	if drain, err = w.claimReset(drain); err != nil {
		return "", err
	}
	fence := rolelease.StreamPosition{StreamID: lrNotesStream, Sequence: 1}
	evidence := rolelease.Quiesced{
		Boundary:      w.mailboxPosition(),
		LegacyBase:    drain.Reset,
		FenceAck:      fence,
		ListenerDrain: &rolelease.ListenerDrain{DrainAnswer: drain.Head.Revision},
	}
	scan := rolelease.MoveScan{Complete: true, CapturedAt: w.now(), Upper: fence}
	batch, err := rolelease.DecideQuiesce(rolelease.QuiesceRequest{Lease: record, ActivationID: w.activationID(), At: w.now(), Evidence: evidence, Scan: scan, Drain: drain})
	if err != nil {
		return "", err
	}
	w.facts.quiesced = &evidence
	return "quiesced", w.apply(batch)
}

func (w *lrWorld) commitStep(outcome) (string, error) {
	record, err := w.record()
	if err != nil {
		return "", err
	}
	legacy, at := w.before().Store[leaseRole], w.now()
	var holder *rolelease.ClaimHolder
	if legacy.Kind == "claim" {
		pair, err := rolelease.LegacyPair(w.gen, replayEpoch(legacy.Epoch))
		if err != nil {
			return "", err
		}
		holder = &rolelease.ClaimHolder{Session: lrSession(legacy.Session), ClientInstanceID: lrProcess(legacy.Process), Pair: pair}
		w.facts.held[w.gen] = lrHeld{push: rolelease.UnknownContext, at: at}
	}
	activation, scan := lrActivationID(w.before().Lease.Activation.ID), fmt.Sprintf("%032x", 0x5ca0000+w.k)
	keys, err := w.leases.List(w.ctx)
	if err != nil {
		return "", err
	}
	drain, err := w.drain()
	if err != nil {
		return "", err
	}
	committed, err := rolelease.DecideCommit(rolelease.CommitRequest{
		Lease: record, ActivationID: activation, Mover: rolelease.MoverOperator, At: at, ScanID: scan, Claim: rolelease.ClaimSnapshot{Base: w.facts.quiesced.LegacyBase, Holder: holder},
		Scan:   rolelease.MoveScan{Complete: true, CapturedAt: at, Upper: w.facts.quiesced.FenceAck},
		Stages: rolelease.ImportStageRead{Read: true, Listing: keys, Copies: w.mailbox.Stored()}, Drain: drain,
	})
	if errors.Is(err, rolelease.ErrIncompleteEvidence) {
		return "undecided", nil
	} else if err != nil {
		return "", err
	}
	w.facts.imported = &rolelease.ImportDescriptor{ActivationID: activation, Boundary: w.facts.quiesced.Boundary, LegacyBase: w.facts.quiesced.LegacyBase, ScanID: scan}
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

func (w *lrWorld) legacyWriteStep(o outcome) (string, error) {
	record, err := w.record()
	switch {
	case err != nil:
		return "", err
	case record.State != rolelease.RecordAbsent && record.State != rolelease.RecordPrepared:
		return string(record.State), nil
	}
	w.legacyRev++
	return map[string]string{"legacyClaim": "claimed", "legacyRelease": "released"}[o.Name], nil
}
