package roleepoch_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// capture takes the basis of the recovery of w.copy from the streams' own evidence, and a pin on it.
func (w *imWorld) capture() error {
	info, err := w.mailbox.Info(w.ctx)
	if err != nil {
		return err
	}
	evidence := rolelease.RecoveryEvidence{LeaseStreamID: w.streams().Lease}
	if from := *w.copy.Body.From; from > 0 {
		key, err := rolelease.CompleteKey(from)
		if err != nil {
			return err
		}
		evidence.Complete = w.keyRead(key)
	}
	if w.cur().MailStream != w.before().MailStream {
		evidence.MailboxRecord = info.StreamID
	}
	if w.basis, err = rolelease.CaptureRecovery(w.copy, info, evidence, w.now()); err != nil {
		return err
	}
	if w.impl.afterCapture != nil {
		w.impl.afterCapture(&w.basis)
	}
	w.pass, err = w.newPass()
	return err
}

func (w *imWorld) newPass() (imPass, error) {
	pin, err := rolelease.PinRecovery(w.basis, w.stampRead())
	return imPass{pin: pin, ready: map[string]bool{}}, err
}

// recover starts the recovery that a loss or an operator's advance asks for, and copies what the source
// generation still holds. Without advance a generation that moves already goes on.
func (w *imWorld) recover(advance bool) error {
	w.pass, w.other, w.drain = imPass{}, imPass{}, rolelease.DrainState{}
	read, err := w.object.Read(w.ctx)
	if err != nil {
		return err
	}
	if advance || read.Body.State == rolelease.GenerationServing {
		next := read.Body
		next.Generation, next.State, next.From, next.Stamp = next.Generation+1, rolelease.GenerationMoving, nil, nil
		next.RecoveryID = imRecoveryID(next.Generation)
		if read, err = w.object.Replace(w.ctx, read, next); err != nil {
			return err
		}
	}
	put, err := rolelease.MoveStampPut(read, w.streams(), w.stampRead())
	if err == nil {
		err = w.apply(&put)
	}
	if err != nil {
		return err
	}
	listing, err := w.leases.List(w.ctx)
	if err != nil {
		return err
	}
	if w.copy, err = rolelease.MoveRaise(w.ctx, w.object, read, w.leases.LastSequence(), listing); err != nil {
		return err
	}
	stamp, err := rolelease.MoveStampMoving(w.copy, w.streams(), put, w.stampRead())
	if err == nil {
		err = w.apply(&stamp)
	}
	if err != nil {
		return err
	}
	if err := w.capture(); err != nil {
		return err
	}
	if listing, err = w.leases.List(w.ctx); err != nil {
		return err
	}
	plan, err := rolelease.MoveCopy(w.copy, w.stampRead().Entry.Revision, listing, w.basis)
	if err != nil {
		return err
	}
	if plan, err = rolelease.ReconcileCopy(plan, w.basis, w.mailbox.Stored()); err != nil {
		return err
	}
	for _, batch := range plan.Batches {
		if err := w.apply(&batch); err != nil {
			return err
		}
	}
	w.gen = w.copy.Body.Generation
	w.pass, err = w.newPass()
	return err
}

func (w *imWorld) recoveryInput() (rolelease.RecoveryInput, error) {
	keys, err := w.leases.List(w.ctx, rolelease.RecoveryFilters(w.gen, lrRole)...)
	if err != nil {
		return rolelease.RecoveryInput{}, err
	}
	info, err := w.mailbox.Info(w.ctx)
	if err != nil {
		return rolelease.RecoveryInput{}, err
	}
	log, err := w.fenceLog(w.notes, lrRole)
	in := rolelease.RecoveryInput{
		Basis: w.basis, Role: lrRole, Pin: w.pass.pin, Lease: w.leaseRead(lrRole), Keys: keys, Copies: w.mailbox.Stored(), Sequences: w.pass.reads,
		Mailbox: rolelease.StreamPosition{StreamID: info.StreamID, Sequence: info.LastSequence}, Read: true, Activation: w.activation(w.cur().Job.ID),
		Fence: log, Lanes: w.pass.lanes, Now: w.now(),
	}
	if w.pass.cut {
		in.Fence.Read = false
	}
	if w.pass.behind {
		in.Mailbox.Sequence--
		in.Copies = slices.DeleteFunc(in.Copies, func(c rolelease.MailboxCopy) bool { return c.Sequence > in.Mailbox.Sequence })
	}
	for _, c := range w.side.Stored() {
		if strings.HasPrefix(c.Subject, native.RoleDeadLetterPrefix) {
			in.DeadLetters = append(in.DeadLetters, c)
		}
	}
	notices, noticesErr := w.sentNotices()
	in.Notices = notices
	if w.impl.decide != nil {
		w.impl.decide(&in)
	}
	return in, errors.Join(err, noticesErr)
}

func (w *imWorld) sentNotices() ([]rolelease.SentNotice, error) {
	var sent []rolelease.SentNotice
	for _, c := range w.notes.Stored() {
		if !strings.HasPrefix(c.MsgID, "role-expired:") {
			continue
		}
		notice, err := lrSentNotice(c)
		if err != nil {
			return nil, err
		}
		sent = append(sent, notice)
	}
	return sent, nil
}

// The steps that the model leaves out: they keep an index key, the project's state, the forward barrier, the
// scan's coverage or the read of one mailbox sequence.
var imUnmodelled = []rolelease.RecoveryAction{
	rolelease.RecoverIndex, rolelease.RecoverForward, rolelease.RecoverProjects, rolelease.RecoverCoverage, rolelease.RecoverSequence,
}

// next answers the core's next step of the recovery that the model has too. With clean it also carries out
// a disposal's writes, which only remove keys once the model's disposals are done.
func (w *imWorld) next(clean bool) (rolelease.RecoveryStep, error) {
	for range 30 {
		in, err := w.recoveryInput()
		if err != nil {
			return rolelease.RecoveryStep{}, err
		}
		step, err := rolelease.DecideRecovery(in)
		if err != nil {
			return step, err
		}
		if !slices.Contains(imUnmodelled, step.Action) && !(clean && step.Action == rolelease.RecoverDisposal && step.Write != nil) {
			return step, nil
		}
		if step.Action == rolelease.RecoverSequence {
			_, gone := w.mailbox.Get(w.ctx, step.Sequence)
			w.pass.reads = append(w.pass.reads, rolelease.SequenceRead{StreamID: in.Mailbox.StreamID, Sequence: step.Sequence, Empty: errors.Is(gone, rolelease.ErrNotFound)})
			continue
		}
		if err := w.apply(step.Write); err != nil {
			return step, err
		}
	}
	return rolelease.RecoveryStep{}, errors.New("the recovery took 30 steps that the model leaves out")
}

// take carries out the core's next step, which must be one of actions, and concern pub where it is not 0.
func (w *imWorld) take(pub int64, clean bool, actions ...rolelease.RecoveryAction) (rolelease.RecoveryStep, error) {
	step, err := w.next(clean)
	if err != nil {
		return step, err
	}
	if !slices.Contains(actions, step.Action) {
		return step, fmt.Errorf("the core's next recovery step is %s, not one of %v", step.Action, actions)
	}
	if own := imAdmissionKey(w.gen, w.hash(pub)); pub != 0 && step.Key != "" && step.Key != own {
		return step, fmt.Errorf("the core's step %s concerns %s, not %s", step.Action, step.Key, own)
	}
	switch {
	case step.Write != nil:
		if step.Action == rolelease.RecoverUnleased && w.impl.guard != nil {
			w.impl.guard(step.Write)
		}
		return step, w.apply(step.Write)
	case step.Publish != nil:
		var stored rolelease.MailboxCopy
		stored, _, err = w.publish(w.notes, *step.Publish, w.now())
		if err == nil {
			w.recordNote(w.cur().Tail, stored.Sequence)
		}
	case step.Delete != nil:
		err = w.mailbox.Delete(step.Delete.Sequence)
	}
	return step, err
}

func (w *imWorld) recovering() bool { return w.before().Job.Kind == "recovery" }

func (w *imWorld) guard() error {
	if _, err := w.take(0, false, rolelease.RecoverGuard); err != nil {
		return err
	}
	lease, err := w.lease()
	if err == nil {
		w.drawn[w.cur().Job.ID] = lease.Lease.Activating.ActivationID
	}
	return err
}

// peerReady drives the recovery of a second role of the generation, which nothing but the census names: a
// recovery that can have lost records guards it, fences it and decides that it keeps no lease.
func (w *imWorld) peerReady() (string, error) {
	answer := "ready"
	for w.before().PeerWork && !w.pass.ready[imPeer] {
		keys, err := w.leases.List(w.ctx, rolelease.RecoveryFilters(w.gen, imPeer)...)
		if err != nil {
			return "", err
		}
		log, err := w.fenceLog(w.side, imPeer)
		if err != nil {
			return "", err
		}
		mail, _ := w.mailbox.Info(w.ctx)
		side, _ := w.side.Info(w.ctx)
		end := rolelease.StreamPosition{StreamID: side.StreamID, Sequence: side.LastSequence}
		step, err := rolelease.DecideRecovery(rolelease.RecoveryInput{
			Basis: w.basis, Role: imPeer, Pin: w.pass.pin, Lease: w.leaseRead(imPeer), Keys: keys, Copies: w.mailbox.Stored(), Read: true,
			Mailbox: rolelease.StreamPosition{StreamID: mail.StreamID, Sequence: mail.LastSequence}, Activation: imActivation(9000), Fence: log, Now: w.now(),
			Lanes: rolelease.RecoveryLanes{
				Scan: rolelease.MoveScan{Complete: true, CapturedAt: w.now(), Upper: end}, ScanID: imActivation(9001), Pin: w.pass.pin,
				First: end.Sequence + 1, Boundary: end, LegacyBase: rolelease.LegacyBase{Revision: 1, Absent: true},
			},
		})
		switch {
		case err != nil:
			return "", err
		case step.Action == rolelease.RecoverReady:
			w.pass.ready[imPeer] = true
		case step.Write != nil:
			answer, err = "recovered", w.apply(step.Write)
		case step.Publish != nil:
			_, _, err = w.publish(w.side, *step.Publish, w.now())
		default:
			err = fmt.Errorf("the second role's recovery asks for %s", step.Action)
		}
		if err != nil {
			return "", err
		}
	}
	w.pass.ready[imPeer] = true
	return answer, nil
}

// completeGeneration writes the complete key once the driver found every role of its census ready under
// this pass, asking the core for each role that it did not ask yet.
func (w *imWorld) completeGeneration() error {
	if !w.pass.ready[lrRole] {
		if _, err := w.take(0, true, rolelease.RecoverReady); err != nil {
			return err
		}
	}
	if w.before().PeerWork && !w.pass.ready[imPeer] {
		return errors.New("the driver did not find the second role ready under this pin")
	}
	listing, err := w.leases.List(w.ctx, rolelease.MoveFilters(w.gen)...)
	if err != nil {
		return err
	}
	batch, err := rolelease.MoveComplete(w.copy, w.pass.pin, listing)
	if err != nil {
		return err
	}
	if w.impl.complete != nil {
		w.impl.complete(batch)
	}
	return w.apply(batch)
}

// finishGeneration carries out what the complete key ended and returns the listing that shows nothing left.
func (w *imWorld) finishGeneration() (rolelease.Listing, error) {
	for range 20 {
		listing, err := w.leases.List(w.ctx, rolelease.MoveFilters(w.gen)...)
		if err != nil {
			return listing, err
		}
		batch, err := rolelease.MoveFinish(w.copy, w.pass.pin, listing, w.now())
		if err != nil || batch == nil {
			return listing, err
		}
		if err := w.apply(batch); err != nil {
			return listing, err
		}
	}
	return rolelease.Listing{}, errors.New("the move's end took 20 writes")
}

func (w *imWorld) serveGeneration() error {
	listing, err := w.finishGeneration()
	if err != nil {
		return err
	}
	batch, stamp, err := rolelease.MoveServingStamp(w.copy, w.pass.pin, listing, imActivation(10000+int64(w.k)))
	if err != nil {
		return err
	}
	if err := w.apply(&batch); err != nil {
		return err
	}
	w.pass = imPass{}
	_, err = rolelease.MoveServe(w.ctx, w.object, w.copy, stamp)
	return err
}

// completionStep carries out one step of the pending import's end. Without act it only asks the core for
// it, which refuses while the import has no commit mark.
func (w *imWorld) completionStep(act bool) error {
	steps := []rolelease.RecoveryAction{rolelease.RecoverRetire, rolelease.RecoverImportCompletion}
	if w.recovering() {
		if act {
			_, err := w.take(0, false, steps...)
			return err
		}
		step, err := w.next(false)
		if err == nil && !slices.Contains(steps, step.Action) {
			err = fmt.Errorf("the core's next recovery step is %s, not the import's end", step.Action)
		}
		return err
	}
	lease, err := w.lease()
	if err != nil {
		return err
	}
	read, err := w.stageRead()
	if err != nil {
		return err
	}
	id := w.activation(w.before().Bucket.Pending)
	done, err := rolelease.DecideImportCompletion(lease, id, read, w.now())
	switch {
	case err != nil || !act:
		return err
	case done.Retire == nil:
		return w.apply(done.Write)
	}
	r := done.Retire
	batch, err := rolelease.DecideRetirement(rolelease.RetirementRequest{
		Key: r.Entry.Key, Record: rolelease.AdmissionRecord{Send: &r.Record}, Revision: r.Entry.Revision, Lease: lease, Group: r.Group, Target: r.Group.Target, ActivationID: id, Reads: read,
	})
	if err != nil {
		return err
	}
	return w.apply(batch)
}

// completeUntil takes steps of the import's end until done. The core ends the retirements first and then
// the stages in an order of its own, so it can be ahead of the model within one pending import.
func (w *imWorld) completeUntil(done func() (bool, error)) error {
	if err := w.completionStep(false); err != nil {
		return err
	}
	for range 60 {
		if ended, err := done(); err != nil || ended {
			return err
		}
		if err := w.completionStep(true); err != nil {
			return err
		}
	}
	return errors.New("the import's end took 60 steps")
}

// retired reports whether the old transport of frame is retired. After a loss of the bucket no record
// names that transport, and the core has nothing to retire.
func (w *imWorld) retired(frame int64) (bool, error) {
	if w.legacy[frame] == "" {
		return true, nil
	}
	key := imAdmissionKey(w.gen, w.legacy[frame])
	entry, ok := w.leases.Peek(key)
	if !ok || entry.Deleted {
		return true, nil
	}
	record, err := rolelease.DecodeAdmissionRecord(key, entry.Value)
	return err == nil && record.Send.Retired != nil, err
}

func (w *imWorld) stageEnded(pub int64) (bool, error) {
	record, _, err := w.record(pub)
	if err != nil || record.StagedBy != "" {
		return false, err
	}
	group, err := w.group(record)
	return group == nil || group.StagedBy == "", err
}

func (w *imWorld) importEnded() (bool, error) {
	lease, err := w.lease()
	return err == nil && lease.Authority() != nil && lease.Authority().PendingImport == nil, err
}
