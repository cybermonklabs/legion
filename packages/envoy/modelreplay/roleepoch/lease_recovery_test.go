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

// lrRecovery is what the driver of one recovery keeps: the basis that it captured, the pin that its next
// write carries, the sequences that it read, the guard that it left for a role with no lease, and the
// listing that showed the move's end.
type lrRecovery struct {
	reads  []rolelease.SequenceRead
	basis  rolelease.RecoveryBasis
	copy   rolelease.GenerationCopy
	pin    rolelease.RecoveryPin
	guard  *rolelease.Activating
	end    rolelease.Listing
	served bool
}

func (r *lrRecovery) ref() *rolelease.RecoveryRef {
	return &rolelease.RecoveryRef{Generation: r.basis.Generation, RecoveryID: r.basis.RecoveryID, Kept: !r.basis.Lossy}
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
	w.replaced, w.bucketID = w.k, lrBucketStream(w.k)
	w.facts = w.snapshotted.clone()
	w.switchTo(w.snapshotGen)
}

func (w *lrWorld) recreateLeases() {
	w.leases.Recreate()
	w.replaced, w.bucketID = w.k, lrBucketStream(w.k)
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

// recoveryEvidence is what the stores show of the writes that they kept: the complete key of the source,
// the present identity of the lease bucket's stream, and the identity that the mailbox's recovery record
// names. The model's own word on a loss is no part of it.
func (w *lrWorld) recoveryEvidence(from uint64) (rolelease.RecoveryEvidence, error) {
	e := rolelease.RecoveryEvidence{LeaseStreamID: w.bucketID, MailboxRecord: w.mailboxRecord}
	if from == 0 {
		return e, nil
	}
	key, err := rolelease.CompleteKey(from)
	if err == nil {
		e.Complete = w.keyRead(key)
	}
	return e, err
}

func (w *lrWorld) captureRecovery(copy rolelease.GenerationCopy) error {
	info, err := w.mailbox.Info(w.ctx)
	if err != nil {
		return err
	}
	var from uint64
	if copy.Body.From != nil {
		from = *copy.Body.From
	}
	evidence, err := w.recoveryEvidence(from)
	if err != nil {
		return err
	}
	basis, err := rolelease.CaptureRecovery(copy, info, evidence, w.now())
	if err != nil {
		return err
	}
	w.recovery = &lrRecovery{basis: basis, copy: copy}
	return nil
}

func (w *lrWorld) beginRecovery() error {
	read, err := w.object.Read(w.ctx)
	if err != nil {
		return err
	}
	if read.Body.State == rolelease.GenerationServing {
		if err := w.advance(fmt.Sprintf("recovery:%d", w.k)); err != nil {
			return err
		}
	}
	copy, err := w.beginMove()
	if err != nil {
		return err
	}
	w.recovered = true
	return w.copyGeneration(copy)
}

// decideRecovery reads the stores under the recovery's pin, which it takes before the first read of a pass,
// and asks for the role's next step. The lease is read after the listing, and the mailbox after both.
func (w *lrWorld) decideRecovery() (rolelease.RecoveryStep, error) {
	r := w.recovery
	var err error
	if r.pin == (rolelease.RecoveryPin{}) {
		if r.pin, err = rolelease.PinRecovery(r.basis, w.stampRead()); err != nil {
			return rolelease.RecoveryStep{}, err
		}
	}
	keys, err := w.leases.List(w.ctx, rolelease.RecoveryFilters(r.basis.Generation, lrRole)...)
	if err != nil {
		return rolelease.RecoveryStep{}, err
	}
	lease := w.read()
	info, err := w.mailbox.Info(w.ctx)
	if err != nil {
		return rolelease.RecoveryStep{}, err
	}
	in := rolelease.RecoveryInput{
		Basis: r.basis, Role: lrRole, Pin: r.pin, Lease: lease, Keys: keys,
		Mailbox: rolelease.StreamPosition{StreamID: info.StreamID, Sequence: info.LastSequence}, Copies: w.roleCopies(), Sequences: r.reads, Read: true,
	}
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

// applyPinned applies a batch that carries the recovery's pin, and moves the pin by the bucket's answer.
func (w *lrWorld) applyPinned(batch *rolelease.Batch) error {
	if batch == nil {
		return nil
	}
	if w.impl.disturb != nil {
		w.impl.disturb(w)
	}
	applied, err := w.leases.Apply(w.ctx, *batch)
	if err == nil {
		w.recovery.pin, err = w.recovery.pin.Advance(*batch, applied)
	}
	return err
}

func (w *lrWorld) applyRecovery(step rolelease.RecoveryStep) error {
	r := w.recovery
	switch {
	case step.Action == rolelease.RecoverSequence:
		r.reads = append(r.reads, rolelease.SequenceRead{
			StreamID: w.streamID(), Sequence: step.Sequence,
			Empty: !slices.ContainsFunc(w.mailbox.Stored(), func(c rolelease.MailboxCopy) bool { return c.Sequence == step.Sequence }),
		})
		return nil
	case step.Write != nil:
		err := w.applyPinned(step.Write)
		if !lrLanded(err) {
			return err
		}
		switch step.Action {
		case rolelease.RecoverGuard:
			r.guard = &rolelease.Activating{Phase: rolelease.PhaseGuard, GuardedAt: rolelease.RecordTime(w.now()), Recovery: r.ref()}
		case rolelease.RecoverUnleased:
			r.guard.Phase = rolelease.PhaseUnleased
		case rolelease.RecoverImportCompletion:
			w.facts.recovered = r.ref()
		}
		return err
	case step.Publish != nil:
		_, err := w.publish(w.recoveryStream(step.Action), *step.Publish)
		return err
	}
	return fmt.Errorf("the recovery step %+v names nothing to do", step)
}

// lrPassOver reports whether err ends a pass of the recovery: another writer moved the stamp, or the
// answer to a write is lost, so nothing that was read under the pin counts any more.
func lrPassOver(err error) bool {
	return errors.Is(err, rolelease.ErrConditionFailed) || errors.Is(err, rolelease.ErrAnswerLost) || errors.Is(err, rolelease.ErrPinLost)
}

// lrLanded reports whether a batch that the bucket answered with err landed. Only the replay knows it of
// a lost answer, and only what it compares may rest on it.
func lrLanded(err error) bool { return err == nil || errors.Is(err, rolelease.ErrAnswerLost) }

func (w *lrWorld) dropPin() {
	if !w.impl.keepPin {
		w.recovery.pin = rolelease.RecoveryPin{}
	}
}

// carryOut carries out step. Where the pin is lost, it asks again under a new one and goes on while the
// core still asks for the step that asked names.
func (w *lrWorld) carryOut(step rolelease.RecoveryStep, asked func(rolelease.RecoveryStep) bool) error {
	for range 10 {
		err := w.applyRecovery(step)
		if !lrPassOver(err) {
			return err
		}
		w.dropPin()
		if step, err = w.nextRecovery(); err != nil || !asked(step) {
			return err
		}
	}
	return errors.New("the recovery step made no end in 10 passes")
}

func (w *lrWorld) recoverWhile(concerns func(rolelease.RecoveryStep) bool) (rolelease.RecoveryStep, error) {
	for range 200 {
		step, err := w.decideRecovery()
		if err == nil {
			if !concerns(step) {
				return step, nil
			}
			err = w.applyRecovery(step)
		}
		if lrPassOver(err) {
			w.dropPin()
		} else if err != nil {
			return step, err
		}
	}
	return rolelease.RecoveryStep{}, errors.New("the recovery made no end in 200 steps")
}

// endRecovery asks the role until it answers ready and ends the move under that one pin: the complete key,
// then what MoveFinish still ends. The listing that shows nothing left is the one that the serving stamp
// takes.
func (w *lrWorld) endRecovery() error {
	for range 10 {
		if _, err := w.recoverWhile(func(s rolelease.RecoveryStep) bool { return s.Action != rolelease.RecoverReady }); err != nil {
			return err
		}
		err := w.completeRecovery()
		if !lrPassOver(err) {
			return err
		}
		w.dropPin()
	}
	return errors.New("the move reached no end in 10 passes")
}

func (w *lrWorld) completeRecovery() error {
	r := w.recovery
	for completed := false; ; completed = true {
		listing, err := w.leases.List(w.ctx, rolelease.MoveFilters(r.basis.Generation)...)
		if err != nil {
			return err
		}
		var batch *rolelease.Batch
		if completed {
			batch, err = rolelease.MoveFinish(r.copy, r.pin, listing, w.now())
		} else {
			batch, err = rolelease.MoveComplete(r.copy, r.pin, listing)
		}
		if err != nil {
			return err
		}
		if completed && batch == nil {
			r.end = listing
			return nil
		}
		err = w.applyPinned(batch)
		if !completed && batch != nil && lrLanded(err) {
			w.facts.complete[batch.Ops[0].Key] = w.completed(r.basis.Generation, *r.copy.Body.From)
		}
		if err != nil {
			return err
		}
	}
}

func (w *lrWorld) serveRecovery() error {
	r := w.recovery
	if _, err := w.completeMove(); err != nil {
		return err
	}
	stamp, stamped, err := w.servingStamp(lrHelper{copy: r.copy, pin: r.pin, end: r.end, nonce: fmt.Sprintf("%032x", 0x5e0000+w.k)})
	if err != nil {
		return err
	}
	if !stamped {
		return errors.New("the recovery's serving stamp lost its condition with no other helper")
	}
	served, err := rolelease.MoveServe(w.ctx, w.object, r.copy, stamp)
	w.started = served.Body
	r.served = true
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
	w.mailboxRecord = w.streamID()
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

func (w *lrWorld) restoreStep() (string, error) {
	if err := w.beginRecovery(); err != nil {
		return "", err
	}
	restores := slices.Concat(lrOldPathActions, lrRestoreActions)
	_, err := w.recoverWhile(func(s rolelease.RecoveryStep) bool { return slices.Contains(restores, s.Action) })
	return "recovering", err
}

func (w *lrWorld) restoreStreamStep(o outcome) (string, error) {
	if err := w.restoreMailbox(uint64(o.Seq)); err != nil {
		return "", err
	}
	return w.restoreStep()
}

func (w *lrWorld) restoreBothStep(o outcome) (string, error) {
	w.restoreLeases()
	if err := w.restoreMailbox(uint64(o.Seq)); err != nil {
		return "", err
	}
	return w.restoreStep()
}

func (w *lrWorld) recreateLeaseBucketStep(outcome) (string, error) {
	w.recreateLeases()
	return w.restoreStep()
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
		if err := w.carryOut(step, func(step rolelease.RecoveryStep) bool { return takes(step, actions) }); err != nil {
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
	return w.recoverWhile(func(s rolelease.RecoveryStep) bool {
		return s.Action == rolelease.RecoverIndex || s.Action == rolelease.RecoverSequence
	})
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
		if scan, err = w.scanPage(d.Scan); err != nil {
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
		d, err := rolelease.AnswerSendRetry(key, read, rolelease.SendRetry{Projects: []string{project}, Waiting: waiting, Owner: rolelease.OwnerRead{Notice: notice}}, at)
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
	if err := w.beginRecovery(); err != nil {
		return "", err
	}
	err := w.serveRecovery()
	w.recovery = nil
	return "restored", err
}
