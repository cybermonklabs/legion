package roleepoch_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

type lrRecovery struct {
	basis  rolelease.RecoveryBasis
	copy   rolelease.GenerationCopy
	served bool
}

var lrRestoreActions = []rolelease.RecoveryAction{rolelease.RecoverLease, rolelease.RecoverProjects, rolelease.RecoverRange, rolelease.RecoverRebase, rolelease.RecoverForward}

type lrReconcile struct {
	actions   []rolelease.RecoveryAction
	ends      []rolelease.RecoveryAction
	byProject bool
	result    string
}

var lrReconciles = map[string]lrReconcile{
	"pendingEvidence": {[]rolelease.RecoveryAction{rolelease.RecoverEvidence, rolelease.RecoverEvidenceSlot}, []rolelease.RecoveryAction{rolelease.RecoverEvidenceSlot}, true, "stored"},
	"reconcileRecord": {[]rolelease.RecoveryAction{rolelease.RecoverLossMarker, rolelease.RecoverLoss}, []rolelease.RecoveryAction{rolelease.RecoverLoss}, false, "lost"},
	"reconcileOrphan": {[]rolelease.RecoveryAction{rolelease.RecoverRebuild}, []rolelease.RecoveryAction{rolelease.RecoverRebuild}, false, "rebuilt"},
	"repairMarker":    {[]rolelease.RecoveryAction{rolelease.RecoverRepairMarker, rolelease.RecoverLossMarker}, []rolelease.RecoveryAction{rolelease.RecoverRepairMarker, rolelease.RecoverLossMarker}, false, "stored"},
	"lossSlotMarker":  {[]rolelease.RecoveryAction{rolelease.RecoverLossMarker}, []rolelease.RecoveryAction{rolelease.RecoverLossMarker}, true, "stored"},
	"lossNotice":      {[]rolelease.RecoveryAction{rolelease.RecoverLossNotice}, []rolelease.RecoveryAction{rolelease.RecoverLossNotice}, true, "installed"},
}

func init() {
	steps := map[string]lrStep{
		"restoreStream":       (*lrWorld).restoreStreamStep,
		"restoreBoth":         (*lrWorld).restoreBothStep,
		"recreateLeaseBucket": (*lrWorld).recreateLeaseBucketStep,
		"recoveryDone":        (*lrWorld).recoveryDoneStep,
		"retrySend":           (*lrWorld).retrySendStep,
	}
	for name := range lrReconciles {
		steps[name] = (*lrWorld).reconcileStep
	}
	maps.Copy(lrSteps, steps)
}

func (w *lrWorld) switchTo(generation uint64) {
	w.gen = generation
	for pub := range w.records {
		w.records[pub] = lrAdmissionKey(generation, pub)
	}
}

func (w *lrWorld) roleCopies() []rolelease.MailboxCopy {
	var copies []rolelease.MailboxCopy
	for _, c := range w.mailbox.Stored() {
		if c.Subject == lrSubject(lrProject("a")) || c.Subject == lrSubject(lrProject("b")) {
			copies = append(copies, c)
		}
	}
	return copies
}

func (w *lrWorld) captureRecovery(generation uint64, lossy bool) (rolelease.RecoveryBasis, error) {
	info, err := w.mailbox.Info(w.ctx)
	if err != nil {
		return rolelease.RecoveryBasis{}, err
	}
	return rolelease.CaptureRecovery(generation, info, lossy, w.now())
}

func (w *lrWorld) beginRecovery(lossy bool) error {
	read, err := w.object.Read(w.ctx)
	if err != nil {
		return err
	}
	if read.Body.State == rolelease.GenerationServing {
		if err := w.advance(fmt.Sprintf("recovery:%d", w.k)); err != nil {
			return err
		}
	}
	if read, err = w.moving(); err != nil {
		return err
	}
	put, err := rolelease.MoveStampPut(read, w.stampRead())
	if err != nil {
		return err
	}
	if err := w.apply(&put); err != nil {
		return err
	}
	listing, err := w.leases.List(w.ctx)
	if err != nil {
		return err
	}
	copy, err := rolelease.MoveRaise(w.ctx, w.object, read, w.leases.LastSequence(), listing)
	if err != nil {
		return err
	}
	stamp, err := rolelease.MoveStampMoving(copy, w.stampRevision())
	if err != nil {
		return err
	}
	if err := w.apply(&stamp); err != nil {
		return err
	}
	basis, err := w.captureRecovery(copy.Body.Generation, lossy)
	if err != nil {
		return err
	}
	if listing, err = w.leases.List(w.ctx); err != nil {
		return err
	}
	plan, err := rolelease.MoveCopy(copy, w.stampRevision(), listing, w.now())
	if err != nil {
		return err
	}
	if plan, err = rolelease.ReconcileCopy(plan, basis, w.roleCopies()); err != nil {
		return err
	}
	for _, batch := range plan.Batches {
		if err := w.apply(&batch); err != nil {
			return err
		}
	}
	w.switchTo(copy.Body.Generation)
	w.recovery = &lrRecovery{basis: basis, copy: copy}
	return nil
}

func (w *lrWorld) decideRecovery() (rolelease.RecoveryStep, error) {
	r := w.recovery
	keys, err := w.leases.List(w.ctx)
	if err != nil {
		return rolelease.RecoveryStep{}, err
	}
	in := rolelease.RecoveryInput{
		Basis: r.basis, Role: lrRole, Lease: w.read(), Keys: keys, Copies: w.roleCopies(), Notices: w.notes.Stored(),
	}
	if r.served {
		return rolelease.DecideRecoveryNotices(in)
	}
	return rolelease.DecideRecovery(in)
}

func (w *lrWorld) applyRecovery(step rolelease.RecoveryStep) error {
	switch {
	case step.Write != nil:
		return w.apply(step.Write)
	case step.Publish != nil:
		_, err := w.publish(w.mailbox, *step.Publish)
		return err
	case step.Slot != nil:
		return w.publishNotice(*step.Slot)
	case step.Action == rolelease.RecoverDrain:
		return w.drain(step.Project)
	}
	return fmt.Errorf("the recovery step %+v names nothing to do", step)
}

func (w *lrWorld) recoverWhile(concerns func(rolelease.RecoveryStep) bool) ([]rolelease.RecoveryStep, rolelease.RecoveryStep, error) {
	var applied []rolelease.RecoveryStep
	for range 200 {
		step, err := w.decideRecovery()
		if err != nil || !concerns(step) {
			return applied, step, err
		}
		if err := w.applyRecovery(step); err != nil {
			return applied, step, err
		}
		applied = append(applied, step)
	}
	return applied, rolelease.RecoveryStep{}, errors.New("the recovery made no end in 200 steps")
}

func (w *lrWorld) recoverToReady() error {
	_, _, err := w.recoverWhile(func(s rolelease.RecoveryStep) bool { return s.Action != rolelease.RecoverReady })
	return err
}

func (w *lrWorld) serveRecovery() error {
	copy := w.recovery.copy
	if _, err := w.completeMove(copy); err != nil {
		return err
	}
	stamp, _, err := w.servingStamp(lrHelper{copy: copy, rev: w.stampRevision(), nonce: fmt.Sprintf("%032x", 0x5e0000+w.k)})
	if err != nil {
		return err
	}
	served, err := rolelease.MoveServe(w.ctx, w.object, copy, stamp)
	w.started = served.Body
	w.recovery.served = true
	return err
}

func (w *lrWorld) finishRecovery() error {
	if err := w.recoverToReady(); err != nil {
		return err
	}
	if err := w.serveRecovery(); err != nil {
		return err
	}
	_, _, err := w.recoverWhile(func(s rolelease.RecoveryStep) bool { return s.Action != rolelease.RecoverDone })
	w.recovery = nil
	return err
}

func (w *lrWorld) stepPub(step rolelease.RecoveryStep) int64 {
	switch {
	case step.Publish != nil:
		return w.modelPub(step.Publish.PublicationID)
	case step.Slot != nil && step.Slot.Notice != nil:
		return w.modelPub(step.Slot.Notice.PublicationID)
	case step.Write != nil:
		for _, op := range step.Write.Ops {
			if info, err := rolelease.ParseKey(op.Key); err != nil || info.Kind != rolelease.KindAdmission {
				continue
			}
			value := op.Value
			if len(value) == 0 {
				entry, ok := w.leases.Peek(op.Key)
				if !ok || entry.Deleted {
					continue
				}
				value = entry.Value
			}
			if record, err := rolelease.DecodeAdmissionRecord(op.Key, value); err == nil && record.Send != nil {
				return w.modelPub(record.Send.PublicationID)
			}
		}
	}
	return 0
}

func (w *lrWorld) stepAnswer(step rolelease.RecoveryStep) string {
	return fmt.Sprintf("%s of project %s publication %d", step.Action, step.Project, w.stepPub(step))
}

func (w *lrWorld) restoreMailbox(t uint64) error {
	cut, ok := w.cuts[t]
	if !ok {
		return fmt.Errorf("no cut of the mailbox at tail %d", t)
	}
	present := map[uint64]bool{}
	for _, c := range w.mailbox.Stored() {
		present[c.Sequence] = true
	}
	w.mailbox.Restore(cut, w.streamID())
	for _, c := range w.mailbox.Stored() {
		if present[c.Sequence] {
			continue
		}
		if err := w.mailbox.Delete(c.Sequence); err != nil {
			return err
		}
	}
	maps.DeleteFunc(w.cuts, func(seq uint64, _ leasetest.MailboxCut) bool { return seq > t })
	for p, position := range w.host {
		w.host[p] = min(position, int64(t))
	}
	return nil
}

func (w *lrWorld) restoreStep(lossy bool) (string, error) {
	if err := w.beginRecovery(lossy); err != nil {
		return "", err
	}
	_, _, err := w.recoverWhile(func(s rolelease.RecoveryStep) bool { return slices.Contains(lrRestoreActions, s.Action) })
	return "recovering", err
}

func (w *lrWorld) restoreStreamStep(o outcome) (string, error) {
	if err := w.restoreMailbox(uint64(o.Seq)); err != nil {
		return "", err
	}
	return w.restoreStep(false)
}

func (w *lrWorld) restoreBothStep(o outcome) (string, error) {
	w.leases.Restore(w.snapshot)
	w.switchTo(w.snapshotGen)
	if err := w.restoreMailbox(uint64(o.Seq)); err != nil {
		return "", err
	}
	return w.restoreStep(true)
}

func (w *lrWorld) recreateLeaseBucketStep(outcome) (string, error) {
	w.leases.Recreate()
	return w.restoreStep(true)
}

func (w *lrWorld) reconcileStep(o outcome) (string, error) {
	if w.recovery == nil {
		return "", errors.New("no recovery runs")
	}
	r := lrReconciles[o.Name]
	project := lrProject(o.Project)
	applied, next, err := w.recoverWhile(func(s rolelease.RecoveryStep) bool {
		if !slices.Contains(r.actions, s.Action) {
			return false
		}
		if r.byProject {
			return s.Project == project
		}
		return w.stepPub(s) == o.Pub
	})
	if err != nil || len(applied) == 0 || !slices.Contains(r.ends, applied[len(applied)-1].Action) {
		return "the code's next recovery step is " + w.stepAnswer(next), err
	}
	return r.result, nil
}

func (w *lrWorld) recoveryDoneStep(outcome) (string, error) {
	if w.recovery == nil {
		return "", errors.New("no recovery runs")
	}
	step, err := w.decideRecovery()
	if err != nil || step.Action != rolelease.RecoverReady {
		return "the code's next recovery step is " + w.stepAnswer(step), err
	}
	return "serving", w.serveRecovery()
}

func (w *lrWorld) retrySendStep(o outcome) (string, error) {
	key, _, found, err := rolelease.FindAdmission(w.ctx, w.leases, w.gen, lrIDHash(o.Pub))
	if err != nil {
		return "", err
	}
	if !found {
		return w.publishStep(o)
	}
	return w.answerSend(key, lrProject(o.Project))
}

func (w *lrWorld) answerSend(key, project string) (string, error) {
	for range 10 {
		read, err := w.leases.Get(w.ctx, key)
		if err != nil {
			return "", err
		}
		d, err := rolelease.AnswerSendRetry(key, read, rolelease.SendRetry{Projects: []string{project}}, w.now())
		switch {
		case err != nil:
			return "", err
		case d.Step == rolelease.RetryPersistAnswer:
			if err := w.apply(d.Write); err != nil {
				return "", err
			}
		case d.Step != rolelease.RetryAnswer:
			return string(d.Step), nil
		case d.Answer.Outcome == rolelease.OutcomeStored:
			return "stored", nil
		case d.Answer.Outcome == rolelease.OutcomeRefused && d.Answer.Reason == string(rolelease.ReasonLost):
			return "lost", nil
		default:
			return fmt.Sprintf("%s %s", d.Answer.Outcome, d.Answer.Reason), nil
		}
	}
	return "", fmt.Errorf("the retry of %s reached no answer", key)
}

func (w *lrWorld) drain(project string) error {
	for range 8 {
		slot := w.projectState(project).Pending
		if slot == nil || slot.Notice == nil {
			return nil
		}
		progress, _ := w.slotProgress(project, *slot)
		switch rolelease.NextNoticeStep(slot, progress) {
		case rolelease.NoticeStoreMarker:
			digest, err := w.digestOf(*slot.Notice)
			if err != nil {
				return err
			}
			p, err := rolelease.GapMarker(lrRole, project, *slot.Notice, digest)
			if err != nil {
				return err
			}
			if _, err := w.publish(w.mailbox, p); err != nil {
				return err
			}
		case rolelease.NoticePublish:
			if err := w.publishNotice(*slot); err != nil {
				return err
			}
		case rolelease.NoticeClear:
			decided, err := w.decided(slot.Notice.PublicationID)
			if err != nil {
				return err
			}
			batch, err := rolelease.ClearPendingNotice(w.read(), project, *slot.Notice, progress, decided)
			if err != nil {
				return err
			}
			return w.clear(batch, slot.Notice.PublicationID)
		default:
			return fmt.Errorf("the drain of %s holds at its notice", project)
		}
	}
	return fmt.Errorf("the drain of %s did not end in 8 steps", project)
}

func (w *lrWorld) restorePreClaimStep(outcome) (string, error) {
	w.leases.Restore(w.snapshot)
	w.switchTo(w.snapshotGen)
	if err := w.beginRecovery(true); err != nil {
		return "", err
	}
	return "restored", w.finishRecovery()
}
