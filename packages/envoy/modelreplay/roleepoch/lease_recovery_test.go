package roleepoch_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

type lrRecovery struct {
	reads  []rolelease.SequenceRead
	basis  rolelease.RecoveryBasis
	copy   rolelease.GenerationCopy
	served bool
}

var lrRestoreActions = []rolelease.RecoveryAction{rolelease.RecoverLease, rolelease.RecoverProjects, rolelease.RecoverRange, rolelease.RecoverRebase, rolelease.RecoverForward}

type lrReconcile struct {
	markers, writes []rolelease.RecoveryAction
	byProject       bool
}

var lrReconciles = map[string]lrReconcile{
	"pendingEvidence": {[]rolelease.RecoveryAction{rolelease.RecoverEvidence}, []rolelease.RecoveryAction{rolelease.RecoverEvidenceSlot}, true},
	"reconcileRecord": {[]rolelease.RecoveryAction{rolelease.RecoverRepairMarker, rolelease.RecoverLossMarker}, []rolelease.RecoveryAction{rolelease.RecoverDecision, rolelease.RecoverLoss}, false},
	"reconcileOrphan": {nil, []rolelease.RecoveryAction{rolelease.RecoverRebuild}, false},
}

func init() {
	steps := map[string]lrStep{
		"restoreStream":       (*lrWorld).restoreStreamStep,
		"restoreBoth":         (*lrWorld).restoreBothStep,
		"recreateLeaseBucket": (*lrWorld).recreateLeaseBucketStep,
		"recoveryDone":        (*lrWorld).recoveryDoneStep,
		"retrySend":           (*lrWorld).retrySendStep,
		"installOwed":         (*lrWorld).installOwedStep,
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

func (w *lrWorld) restoreLeases() {
	w.leases.Restore(w.snapshot)
	w.replaced = w.k
	w.facts = w.snapshotted.clone()
	w.switchTo(w.snapshotGen)
}

func (w *lrWorld) recreateLeases() {
	w.leases.Recreate()
	w.replaced = w.k
	w.facts = newLRFacts()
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
	plan, err := rolelease.MoveCopy(copy, w.stampRevision(), listing, basis)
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
	w.facts.carry(*copy.Body.From, copy.Body.Generation)
	w.switchTo(copy.Body.Generation)
	w.recovery, w.recovered = &lrRecovery{basis: basis, copy: copy}, true
	return nil
}

func (w *lrWorld) decideRecovery() (rolelease.RecoveryStep, error) {
	r := w.recovery
	keys, err := w.leases.List(w.ctx)
	if err != nil {
		return rolelease.RecoveryStep{}, err
	}
	in := rolelease.RecoveryInput{Basis: r.basis, Role: lrRole, Lease: w.read(), Keys: keys, Copies: w.roleCopies(), Sequences: r.reads, Read: true}
	for _, c := range w.notes.Stored() {
		switch {
		case strings.HasPrefix(c.Subject, native.RoleDeadLetterPrefix):
			in.DeadLetters = append(in.DeadLetters, c)
		case strings.HasPrefix(c.MsgID, "role-expired:"):
			sent, err := lrSentNotice(c)
			if err != nil {
				return rolelease.RecoveryStep{}, err
			}
			in.Notices = append(in.Notices, sent)
		}
	}
	if in, err = w.withEmptyOldPath(in); err != nil {
		return rolelease.RecoveryStep{}, err
	}
	return rolelease.DecideRecovery(in)
}

func lrSentNotice(c rolelease.MailboxCopy) (rolelease.SentNotice, error) {
	var body lrNoticeBody
	err := json.Unmarshal(c.Body, &body)
	return rolelease.SentNotice{MailboxCopy: c, Reason: rolelease.NoticeReason(body.Reason), Original: body.Original}, err
}

// ownNotice reads back the notice of the decision that the record at read holds, nil for none.
func (w *lrWorld) ownNotice(key string, read rolelease.Entry) (*rolelease.SentNotice, error) {
	record, err := rolelease.DecodeAdmissionRecord(key, read.Value)
	if err != nil || record.Send == nil || record.Send.Decision == nil {
		return nil, err
	}
	id := rolelease.NoticeMsgID(record.Send.PublicationID, record.Send.Decision.Nonce)
	for _, c := range w.notes.Stored() {
		if c.MsgID == id {
			sent, err := lrSentNotice(c)
			return &sent, err
		}
	}
	return nil, nil
}

func (w *lrWorld) applyRecovery(step rolelease.RecoveryStep) error {
	switch {
	case step.Action == rolelease.RecoverSequence:
		w.recovery.reads = append(w.recovery.reads, rolelease.SequenceRead{
			StreamID: w.streamID(), Sequence: step.Sequence,
			Empty: !slices.ContainsFunc(w.mailbox.Stored(), func(c rolelease.MailboxCopy) bool { return c.Sequence == step.Sequence }),
		})
		return nil
	case step.Write != nil:
		return w.apply(step.Write)
	case step.Publish != nil:
		_, err := w.publish(w.recoveryStream(step.Action), *step.Publish)
		return err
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
	err := w.serveRecovery()
	w.recovery = nil
	return err
}

func (w *lrWorld) stepPub(step rolelease.RecoveryStep) int64 {
	switch {
	case step.Publish != nil:
		return w.modelPub(step.Publish.PublicationID)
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
	restores := slices.Concat(lrOldPathActions, lrRestoreActions)
	_, _, err := w.recoverWhile(func(s rolelease.RecoveryStep) bool { return slices.Contains(restores, s.Action) })
	return "recovering", err
}

func (w *lrWorld) restoreStreamStep(o outcome) (string, error) {
	if err := w.restoreMailbox(uint64(o.Seq)); err != nil {
		return "", err
	}
	return w.restoreStep(false)
}

func (w *lrWorld) restoreBothStep(o outcome) (string, error) {
	w.restoreLeases()
	if err := w.restoreMailbox(uint64(o.Seq)); err != nil {
		return "", err
	}
	return w.restoreStep(true)
}

func (w *lrWorld) recreateLeaseBucketStep(outcome) (string, error) {
	w.recreateLeases()
	return w.restoreStep(true)
}

func (w *lrWorld) reconcileStep(o outcome) (string, error) {
	if w.recovery == nil {
		return "", errors.New("no recovery runs")
	}
	r, before, after := lrReconciles[o.Name], w.before(), w.state()
	takes := func(step rolelease.RecoveryStep, actions []rolelease.RecoveryAction) bool {
		if r.byProject && step.Project != lrProject(o.Project) || !r.byProject && w.stepPub(step) != o.Pub {
			return false
		}
		return slices.Contains(actions, step.Action)
	}
	if o.Refused {
		step, err := w.nextRecovery()
		if err != nil || takes(step, slices.Concat(r.markers, r.writes)) {
			return o.Result, err
		}
		return "the code's next recovery step is " + w.stepAnswer(step), nil
	}
	var expected [][]rolelease.RecoveryAction
	if after.Mailbox.Tail > before.Mailbox.Tail {
		expected = append(expected, r.markers)
	}
	if !maps.Equal(before.Bucket.Records, after.Bucket.Records) || before.Lease.Projects[o.Project].Slot.Seq != after.Lease.Projects[o.Project].Slot.Seq {
		expected = append(expected, r.writes)
	}
	for _, actions := range expected {
		step, err := w.nextRecovery()
		if err != nil {
			return "", err
		}
		if !takes(step, actions) {
			return "the code's next recovery step is " + w.stepAnswer(step), nil
		}
		if err := w.applyRecovery(step); err != nil {
			return "", err
		}
	}
	switch o.Name {
	case "pendingEvidence":
		return "stored", nil
	case "reconcileOrphan":
		return "rebuilt", nil
	}
	record, err := w.findRecord(o.Pub)
	if err != nil || record.Decision == nil {
		return "no decision", err
	}
	return lrDecisionKind(record.Decision.Reason), nil
}

func lrDecisionKind(reason rolelease.NoticeReason) string {
	if reason == rolelease.NoticeRefused {
		return "refused"
	}
	return string(reason)
}

// nextRecovery writes each index key that a carried record lacks, which the model keeps with the
// copy, reads each sequence that the code asks for, and returns the step after them.
func (w *lrWorld) nextRecovery() (rolelease.RecoveryStep, error) {
	_, next, err := w.recoverWhile(func(s rolelease.RecoveryStep) bool {
		return s.Action == rolelease.RecoverIndex || s.Action == rolelease.RecoverSequence
	})
	return next, err
}

func (w *lrWorld) installOwedStep(o outcome) (string, error) {
	key := w.records[o.Pub]
	entry, err := w.leases.Get(w.ctx, key)
	if err != nil {
		return "", err
	}
	var scan rolelease.PrefixScan
	for range 64 {
		d, err := rolelease.DecideOwed(w.read(), key, entry, scan, w.streamID())
		switch {
		case err != nil:
			return "", err
		case d.Step == rolelease.OwedInstall:
			return "installed", w.apply(d.Write)
		case d.Step != rolelease.OwedScan:
			return string(d.Step), nil
		}
		if scan, err = rolelease.ScanPrefix(w.ctx, w.mailbox, d.Scan, lrPage); err != nil {
			return "", err
		}
	}
	return "", errors.New("the owed decision reached no answer in 64 pages")
}

func (w *lrWorld) recoveryDoneStep(outcome) (string, error) {
	if w.recovery == nil {
		return "", errors.New("no recovery runs")
	}
	step, err := w.nextRecovery()
	if err != nil || step.Action != rolelease.RecoverReady {
		return "the code's next recovery step is " + w.stepAnswer(step), err
	}
	return "serving", w.serveRecovery()
}

func (w *lrWorld) retrySendStep(o outcome) (string, error) {
	project := lrProject(o.Project)
	lookup, err := w.lookUp(o.Pub, []string{project})
	switch {
	case err != nil:
		return "", err
	case lookup.Step == rolelease.LookupNew:
		return w.publishStep(o)
	case lookup.Step != rolelease.LookupOwn:
		return string(lookup.Step), nil
	}
	return w.answerSend(lookup.Key, project, w.now(), "")
}

func (w *lrWorld) answerSend(key, project string, at time.Time, waiting rolelease.SendCondition) (string, error) {
	for range 10 {
		read, err := w.leases.Get(w.ctx, key)
		if err != nil {
			return "", err
		}
		notice, err := w.ownNotice(key, read)
		if err != nil {
			return "", err
		}
		d, err := rolelease.AnswerSendRetry(key, read, rolelease.SendRetry{Projects: []string{project}, Waiting: waiting, Notice: notice}, at)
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
			return strings.TrimSpace(fmt.Sprintf("%s %s", d.Answer.Outcome, d.Answer.Reason)), nil
		}
	}
	return "", fmt.Errorf("the retry of %s reached no answer", key)
}

func (w *lrWorld) restorePreClaimStep(outcome) (string, error) {
	w.restoreLeases()
	if err := w.beginRecovery(true); err != nil {
		return "", err
	}
	return "restored", w.finishRecovery()
}
