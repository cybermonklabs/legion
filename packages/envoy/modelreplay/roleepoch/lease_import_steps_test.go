package roleepoch_test

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

// step carries out the model's step o through the core and returns the core's answer in the model's words.
func (w *imWorld) step(o outcome) (string, error) {
	took := func(answer string, pub int64, actions ...rolelease.RecoveryAction) (string, error) {
		_, err := w.take(pub, !o.Refused, actions...)
		return answer, err
	}
	switch o.Name {
	case "importPrepare":
		return "prepared", w.prepare()
	case "importFence":
		return w.storeFence()
	case "importReadLog":
		w.pass.cut = o.Result == "incomplete"
		return o.Result, nil
	case "importReadLanes":
		return w.readLanes(o)
	case "importReplan":
		return "planned", w.plan()
	case "importStoreCopy":
		return w.storeCopy(o.Pub)
	case "importStage":
		return w.stage(o)
	case "importClaimDisposal", "importDisposeCopy", "importDisposeKeys":
		return w.dispose(o)
	case "importDeleteClaimed":
		return "deleted", w.mailbox.Delete(w.mail[w.before().Copies[o.Pub].Seq])
	case "importCommit":
		return "committed", w.commit(!o.Refused)
	case "importSeekMark":
		return "missing", w.attemptMark()
	case "importMark":
		return w.storeMark()
	case "importRetire":
		return "retired", w.completeUntil(func() (bool, error) { return w.retired(o.Pub) })
	case "importComplete":
		return w.complete(o.Pub)
	case "importFinish":
		return "finished", w.completeUntil(w.importEnded)
	case "importGuard":
		return "guarded", w.guard()
	case "importOwe":
		return took("owed", o.Pub, rolelease.RecoverStageDebt)
	case "importDecideNoLease":
		return took("decided", 0, rolelease.RecoverUnleased)
	case "importAdopt":
		return w.adopt(o.Pub)
	case "importIdentify":
		return "identified", w.identify(o.Pub)
	case "importRoleReady":
		_, err := w.take(0, true, rolelease.RecoverReady)
		w.pass.ready[lrRole] = err == nil
		return "ready", err
	case "importPeerReady":
		return w.peerReady()
	case "importCompleteGeneration":
		return "complete", w.completeGeneration()
	case "importUnguard":
		_, err := w.finishGeneration()
		return "released", err
	case "importServe":
		return "serving", w.serveGeneration()
	case "importReadMailbox":
		w.pass.behind = o.Result == "stale"
		return o.Result, nil
	case "importDecideLoss":
		_, err := w.take(o.Pub, true, rolelease.RecoverLossMarker, rolelease.RecoverLoss)
		if errors.Is(err, rolelease.ErrReadBehind) {
			return "read_behind", nil
		}
		return "lost", err
	case "importSendCanonical":
		return "stored", w.storeCanonical(o.Pub, o.Pub, w.now(), true)
	case "importDeliver":
		return w.deliver(o.Pub)
	case "importDecide":
		return w.decide(o.Pub, o.Result)
	case "importTell":
		return w.tell(o.Pub)
	case "importLose":
		return w.loseStage(o.Pub)
	case "importSweep":
		return "swept", w.sweep(o.Pub)
	case "importOldRead", "importOldTurn", "importOldRelease", "importOldKeep", "importOldForward", "importOldEnd", "importOldDeliver":
		return w.oldStep(o)
	}
	return w.happens(o)
}

// happens carries out what the model's surroundings do: helpers start and stop, stores are lost, and time
// passes. The core decides nothing in it but the start of a recovery.
func (w *imWorld) happens(o outcome) (string, error) {
	s, before := w.cur(), w.before()
	var err error
	switch o.Name {
	case "importLapse", "importAge", "importAgeCopy":
	case "importAbort":
		err = w.abort()
	case "importSpawnHelper":
		w.other, err = w.newPass()
	case "importSwitchHelper":
		w.pass, w.other = w.other, w.pass
	case "importRepin":
		w.pass, err = w.newPass()
	case "importStopLateHelper":
		if _, over := w.newPass(); !errors.Is(over, rolelease.ErrRecoveryOver) {
			err = fmt.Errorf("a late helper's pin answers %v", over)
		}
	case "importMoveResume":
		var value []byte
		value, err = rolelease.EncodeStamp(rolelease.MovingStamp(w.gen, w.copy.Token, w.streams()))
		w.leases.Put(rolelease.StampKey, value)
	case "importCrash":
		w.pass = imPass{pin: w.pass.pin, ready: map[string]bool{}}
		if o.Result == "lost" {
			w.mark = nil
		}
	case "importSnapshot":
		w.snapshot = w.leases.Cut()
	case "importLoseBucket":
		w.leases.Recreate()
		err = errors.Join(w.putAccountsMoved(), w.recover(false))
	case "importRestoreBucket":
		w.leases.Restore(w.snapshot)
		err = w.recover(true)
	case "importLoseStream":
		cut, ok := w.cuts[o.Pub]
		if !ok {
			return "", fmt.Errorf("no cut of the notification stream at %d", o.Pub)
		}
		w.notes.Restore(cut, imStream(s.History))
		w.lossless, w.mark = w.now(), nil
		err = w.recover(true)
	case "importStartOrdinaryRecovery":
		if s.MailStream != before.MailStream {
			w.mailbox.Restore(w.mailbox.Cut(), fmt.Sprintf("%032x", 0x5eed1000+s.MailStream))
		}
		err = w.recover(true)
	case "importDrop":
		err = w.notes.Delete(w.note[o.Pub])
	case "importDropMark":
		for _, c := range w.notes.Stored() {
			if c.Subject == lrFenceSubject {
				err = errors.Join(err, w.notes.Delete(c.Sequence))
			}
		}
	case "importFill":
		w.notes.SetMaxBytes(0)
		if s.Full {
			w.notes.SetMaxBytes(w.notes.StoredBytes())
		}
	case "importMailboxRestart":
		w.mailbox.Restart()
	default:
		err = fmt.Errorf("the replay has no step %s", o.Name)
	}
	return o.Result, err
}

// edited carries out a schedule's own edit of the state, which names no step: it lets the outcome of the
// step before it stand. It answers false for a step of the model.
func (w *imWorld) edited(o outcome) (bool, error) {
	s, before := w.cur(), w.before()
	stored := o.Name == "importStoreCopy" && o.Result == "stored" && s.Mail == before.Mail
	lost := o.Name == "importLoseBucket" && s.Losses == before.Losses
	switch {
	case !stored && !lost:
		return false, nil
	case lost:
		seq := s.Tail - 1
		return true, errors.Join(w.keep(seq, s.Frames[seq], false),
			w.fence(rolelease.RoleTurn{Kind: rolelease.TurnCommit, ActivationID: w.activation(s.Log[len(s.Log)-1].ID)}, w.lastOn(w.notes, lrFenceSubject)))
	case len(s.Copies) < len(before.Copies):
		return true, w.mailbox.Delete(w.mail[before.Mail])
	case len(s.Deletes) == len(before.Deletes):
		p, err := w.planned(o.Pub)
		if err == nil {
			p.Target = nil
		}
		return true, err
	}
	return true, nil
}

func (w *imWorld) prepare() error {
	lease, err := w.lease()
	if err != nil {
		return err
	}
	head, err := w.headRead()
	if err != nil {
		return err
	}
	w.pass, w.drain = imPass{}, rolelease.DrainState{}
	p, err := rolelease.DecidePrepare(rolelease.PrepareRequest{
		Generation: w.gen, RecoveryID: rolelease.BootstrapRecoveryID, Role: lrRole, ActivationID: w.activation(w.cur().Job.ID), Mover: rolelease.MoverOperator,
		At: w.now(), AccountsMoved: w.keyRead(rolelease.AccountsMovedKey), Lease: lease, Head: head,
	})
	if err != nil {
		return err
	}
	if err := w.apply(p.Batch); err != nil {
		return err
	}
	head, err = w.headRead()
	w.prepared = head.Revision
	return err
}

func (w *imWorld) headRead() (rolelease.HeadRead, error) {
	key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindControlHead, Generation: w.gen, Role: lrRole})
	entry, ok := w.leases.Peek(key)
	if err != nil || !ok || entry.Deleted {
		return rolelease.HeadRead{}, err
	}
	head, err := rolelease.DecodeControlHead(key, entry.Value)
	return rolelease.HeadRead{Head: head, Revision: entry.Revision, Found: true}, err
}

func (w *imWorld) readDrain() error {
	key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindControlHead, Generation: w.gen, Role: lrRole})
	if err != nil {
		return err
	}
	listing, err := w.leases.List(w.ctx, key, key+".>")
	if err != nil {
		return err
	}
	answer := rolelease.DrainAnswer{End: &rolelease.DrainEnd{}}
	for _, entry := range listing.Entries {
		answer.Messages = append(answer.Messages, rolelease.DrainMessage{Entry: entry, Previous: answer.End.Last})
		answer.End.Last = entry.Revision
	}
	drain, err := rolelease.DecideDrain(w.gen, lrRole, w.activation(w.cur().Job.ID), w.prepared, answer, nil, w.drain)
	if err != nil {
		return err
	}
	w.drain, err = drain.WithReset(rolelease.LegacyBase{Revision: 1, Absent: true})
	return err
}

func (w *imWorld) abort() error {
	lease, err := w.lease()
	if err != nil {
		return err
	}
	head, err := w.headRead()
	if err != nil {
		return err
	}
	batch, err := rolelease.DecideAbort(rolelease.AbortRequest{Lease: lease, ActivationID: w.activation(w.before().Job.ID), Head: head, At: w.now()})
	if err != nil {
		return err
	}
	return w.apply(batch)
}

func (w *imWorld) storeFence() (string, error) {
	log, err := w.fenceLog(w.notes, lrRole)
	if err != nil {
		return "", err
	}
	id := w.activation(w.cur().Job.ID)
	if log.Find(rolelease.TurnFence, id) != nil {
		return "found", nil
	}
	if w.recovering() {
		_, err := w.take(0, false, rolelease.RecoverFence)
		return "stored", err
	}
	lease, err := w.lease()
	if err != nil {
		return "", err
	}
	d := rolelease.DecideFence(log.Last(), &lease.Lease, id, rolelease.FenceMove)
	if !d.Admit {
		return "refused", nil
	}
	return "stored", w.fence(rolelease.RoleTurn{Kind: rolelease.TurnFence, ActivationID: id}, d.ExpectLastSequence)
}

// readLanes makes the scan that the core asks for. A scan that is cut off counts for nothing: a move does
// not quiesce on it, and a recovery asks for it again.
func (w *imWorld) readLanes(o outcome) (string, error) {
	if w.recovering() {
		step, err := w.next(false)
		if err != nil || step.Action != rolelease.RecoverLanes {
			if o.Refused && err == nil && step.Action == rolelease.RecoverFenceRead {
				return "refused", nil
			}
			return string(step.Action), err
		}
	}
	lanes, err := w.scan()
	if err != nil {
		return "", err
	}
	lanes.Scan.Complete = o.Result != "incomplete"
	w.pass.lanes = lanes
	if w.recovering() {
		if step, err := w.next(false); err != nil || step.Action == rolelease.RecoverLanes {
			return "incomplete", err
		}
		return "read", w.plan()
	}
	switch err := w.quiesce(); {
	case errors.Is(err, rolelease.ErrIncompleteEvidence):
		return "incomplete", nil
	case err != nil:
		return "", err
	}
	return "read", w.plan()
}

func (w *imWorld) quiesce() error {
	lease, err := w.lease()
	if err != nil || lease.State == rolelease.RecordQuiesced {
		return err
	}
	log, err := w.fenceLog(w.notes, lrRole)
	if err != nil {
		return err
	}
	id := w.activation(w.cur().Job.ID)
	if err := w.readDrain(); err != nil {
		return err
	}
	batch, err := rolelease.DecideQuiesce(rolelease.QuiesceRequest{
		Lease: lease, ActivationID: id, At: w.now(), Scan: w.pass.lanes.Scan, Drain: w.drain,
		Evidence: rolelease.Quiesced{
			Boundary: w.pass.lanes.Boundary, LegacyBase: w.pass.lanes.LegacyBase, ListenerDrain: &rolelease.ListenerDrain{DrainAnswer: w.drain.Head.Revision},
			FenceAck: rolelease.StreamPosition{StreamID: log.StreamID, Sequence: log.Find(rolelease.TurnFence, id).Sequence},
		},
	})
	if err != nil {
		return err
	}
	return w.apply(batch)
}

func (w *imWorld) storeCopy(pub int64) (string, error) {
	p, err := w.planned(pub)
	if err != nil {
		return "", err
	}
	copy, err := p.Copy(w.streams().Mailbox)
	if err != nil {
		return "", err
	}
	if w.impl.copy != nil {
		w.impl.copy(&copy)
	}
	stored, answer, err := w.publish(w.mailbox, copy, w.now())
	switch {
	case errors.Is(err, rolelease.ErrConditionFailed):
		return "predecessor_refused", nil
	case err != nil:
		return "", err
	}
	for i, plan := range w.pass.plans {
		next, err := plan.After(copy, answer)
		if errors.Is(err, rolelease.ErrReadBehind) && answer.Duplicate {
			return "duplicate", nil
		} else if err != nil {
			return "", err
		}
		w.pass.plans[i] = next
	}
	p.Target = &rolelease.StoredCopy{StreamID: stored.StreamID, Sequence: stored.Sequence, StoredAt: stored.StoredAt}
	w.mail[w.cur().Mail] = stored.Sequence
	return "stored", nil
}

func (w *imWorld) stage(o outcome) (string, error) {
	if w.recovering() {
		if _, err := w.take(o.Pub, !o.Refused, rolelease.RecoverImport); err != nil {
			return "", err
		}
	} else if err := w.stageMove(o.Pub); err != nil {
		return "", err
	}
	record, _, err := w.record(o.Pub)
	if err == nil && record.StagedBy == "" {
		return "joined", nil
	}
	return "staged", err
}

func (w *imWorld) stageMove(pub int64) error {
	p, err := w.planned(pub)
	if err != nil {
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
	record, rebuild := p.Candidate.Send, p.Existing != nil && !p.Join
	if p.Existing != nil {
		record = *p.Existing
	}
	if rebuild {
		record.Copy = p.Target
	}
	decision, err := rolelease.DecideImport(w.gen, p.Candidate.Evidence, *p.Target)
	if err != nil {
		return err
	}
	batch, err := decision.Batch(rolelease.ImportBatchInput{Lease: lease, ActivationID: p.ActivationID, Key: p.Key, Record: record, Join: p.Join, Rebuild: rebuild, Reads: read})
	if err != nil {
		return err
	}
	return w.apply(&batch)
}

// disposal answers the next step of a disposal: a move asks for it itself, and a recovery gets it in its
// own order.
func (w *imWorld) disposal() (*rolelease.Batch, *rolelease.StoredCopy, error) {
	if w.recovering() {
		step, err := w.next(false)
		if err != nil || step.Action != rolelease.RecoverDisposal {
			return nil, nil, err
		}
		return step.Write, step.Delete, nil
	}
	lease, err := w.lease()
	if err != nil {
		return nil, nil, err
	}
	read, err := w.stageRead()
	if err != nil {
		return nil, nil, err
	}
	d, err := rolelease.DecideDisposal(lease, w.activation(w.cur().Job.ID), read)
	if err != nil || len(d.Copies) == 0 {
		return d.Write, nil, err
	}
	return nil, &d.Copies[0], nil
}

func (w *imWorld) dispose(o outcome) (string, error) {
	for range 20 {
		write, copy, err := w.disposal()
		switch {
		case err != nil:
			return "", err
		case copy != nil && o.Name == "importDisposeCopy" && copy.Sequence == w.mail[w.before().Copies[o.Pub].Seq]:
			return "deleted", w.mailbox.Delete(copy.Sequence)
		case copy != nil:
			return "", fmt.Errorf("the core disposes of the copy at %d", copy.Sequence)
		case write == nil && o.Name == "importDisposeKeys":
			return "deleted", nil
		case write == nil:
			return "", fmt.Errorf("the core disposes of nothing, and the model of copy %d", o.Pub)
		}
		if err := w.apply(write); err != nil || o.Name == "importClaimDisposal" {
			return "claimed", err
		}
	}
	return "", errors.New("the disposal took 20 writes")
}

func (w *imWorld) commit(clean bool) error {
	if w.recovering() {
		if _, err := w.take(0, clean, rolelease.RecoverLease, rolelease.RecoverCommit); err != nil {
			return err
		}
		return w.attemptMark()
	}
	for clean {
		write, copy, err := w.disposal()
		if err != nil {
			return err
		}
		if clean = write != nil && copy == nil; clean {
			if err := w.apply(write); err != nil {
				return err
			}
		}
	}
	lease, err := w.lease()
	if err != nil {
		return err
	}
	read, err := w.stageRead()
	if err != nil {
		return err
	}
	if err := w.readDrain(); err != nil {
		return err
	}
	lanes := w.pass.lanes
	committed, err := rolelease.DecideCommit(rolelease.CommitRequest{
		Lease: lease, ActivationID: w.activation(w.cur().Job.ID), Mover: rolelease.MoverOperator, At: w.now(), ScanID: lanes.ScanID, Scan: lanes.Scan,
		Claim: rolelease.ClaimSnapshot{Base: lanes.LegacyBase}, Stages: read, Drain: w.drain,
	})
	if err != nil {
		return err
	}
	if err := w.apply(&committed.Batch); err != nil {
		return err
	}
	return w.attemptMark()
}

// attemptMark decides the commit mark's write, which can wait at a full store and outlive its process.
func (w *imWorld) attemptMark() error {
	w.mark = nil
	if w.recovering() {
		step, err := w.next(false)
		if err == nil && step.Action != rolelease.RecoverMark {
			err = fmt.Errorf("after the commit the core's next recovery step is %s", step.Action)
		}
		w.mark = step.Publish
		return err
	}
	log, err := w.fenceLog(w.notes, lrRole)
	if err != nil {
		return err
	}
	lease, err := w.lease()
	if err != nil {
		return err
	}
	mark, err := rolelease.DecideCommitMark(log, lease, w.activation(w.cur().Mark.ID))
	if err == nil && mark.Write == nil {
		err = errors.New("the commit mark is stored already")
	}
	w.mark = mark.Write
	return err
}

func (w *imWorld) storeMark() (string, error) {
	if w.mark == nil {
		return "", errors.New("no attempt at a commit mark waits")
	}
	switch stored, _, err := w.publish(w.notes, *w.mark, w.now()); {
	case errors.Is(err, rolelease.ErrStoreFull):
		return "", err
	case errors.Is(err, rolelease.ErrConditionFailed):
		w.mark = nil
		return "refused", nil
	case err != nil:
		return "", err
	default:
		w.recordNote(w.cur().Tail, stored.Sequence)
	}
	w.mark = nil
	return "stored", nil
}

func (w *imWorld) complete(pub int64) (string, error) {
	if err := w.completeUntil(func() (bool, error) { return w.stageEnded(pub) }); err != nil {
		return "", err
	}
	record, _, err := w.record(pub)
	if err == nil && record.Decision != nil && record.Decision.Reason == rolelease.NoticeExpired {
		return "expired", nil
	}
	return "completed", err
}

func (w *imWorld) adopt(pub int64) (string, error) {
	_, err := w.take(pub, true, rolelease.RecoverRebuild)
	r := w.cur().Bucket.Records[pub]
	switch {
	case err != nil || r.Decision == "":
	case !r.Owed:
		err = w.identify(pub)
	case w.cur().Bucket.PendingCopy != r.Seq:
		_, err = w.take(pub, true, rolelease.RecoverDecision)
	}
	return "rebuilt", err
}

// identify writes the decision that a stored notice names into its record, behind the marker that a
// recovery stores for a copy that is gone.
func (w *imWorld) identify(pub int64) error {
	for range 4 {
		step, err := w.next(true)
		if err != nil {
			return err
		}
		if step.Action == rolelease.RecoverRepairMarker || step.Action == rolelease.RecoverLossMarker {
			if _, err := w.publishGap(*step.Publish); err != nil {
				return err
			}
			continue
		}
		_, err = w.take(pub, true, rolelease.RecoverDecision, rolelease.RecoverLoss)
		return err
	}
	return errors.New("the recovery stored four markers and wrote no decision")
}

// oldStep is a step of today's old path. Its turns are the core's, and each write under a turn needs the
// turn to be the last message of the fence subject.
func (w *imWorld) oldStep(o outcome) (string, error) {
	log, err := w.fenceLog(w.notes, lrRole)
	if err != nil {
		return "", err
	}
	landed := func(err error) (string, error) {
		if errors.Is(err, rolelease.ErrConditionFailed) {
			return "refused", nil
		}
		return "stored", err
	}
	s, before := w.cur(), w.before()
	switch o.Name {
	case "importOldRead":
		if w.turn = rolelease.DecideTurn(log.Last(), w.leaseRead(lrRole), w.now()); w.turn.Admit {
			return "admitted", nil
		}
		return "refused", nil
	case "importOldTurn":
		answer, err := landed(w.fence(rolelease.RoleTurn{Kind: rolelease.TurnTake, Writer: "listener-a", Duration: imTurn}, w.turn.ExpectLastSequence))
		if answer == "stored" {
			w.ownTurn = w.lastOn(w.notes, lrFenceSubject)
		}
		return answer, err
	case "importOldRelease":
		return landed(w.fence(rolelease.RoleTurn{Kind: rolelease.TurnRelease, Writer: "listener-a", Releases: w.ownTurn}, w.ownTurn))
	case "importOldDeliver":
		if _, err := w.notes.Get(w.ctx, w.note[o.Pub]); err != nil {
			return "", err
		}
		w.events = append(w.events, importEvent{Kind: "data", Path: "old", Message: before.Frames[o.Pub].Message})
		return "data", nil
	}
	if log.Last().Sequence != w.ownTurn {
		return "refused", nil
	}
	if o.Name == "importOldEnd" {
		stored, _, err := w.publish(w.notes, rolelease.Publish{Subject: "notifications.envoy.expired", MsgID: imOldEndID(w.note[o.Pub]), Body: []byte("{}")}, w.now())
		if err == nil {
			w.recordNote(s.Tail, stored.Sequence)
		}
		w.events = append(w.events, importEvent{Kind: "notice", Path: "old", Message: before.Frames[o.Pub].Message})
		return "stored", err
	}
	return "stored", w.keep(s.Tail, s.Frames[s.Tail], s.Stamp.State == "serving")
}

const imTurn = time.Minute

func (w *imWorld) sweep(pub int64) error {
	record, _, err := w.record(pub)
	if err != nil {
		return err
	}
	lease, err := w.lease()
	if err != nil {
		return err
	}
	c := record.OriginalCopy()
	if !slices.Contains([]rolelease.SendState{rolelease.SendSettled, rolelease.SendEnded, rolelease.SendRefused}, record.State) || !rolelease.CopyDecided(lease.Authority().Projects[imProject], c.Sequence) {
		return fmt.Errorf("the core keeps the copy at %d of a %s record undecided", c.Sequence, record.State)
	}
	if err := w.mailbox.Delete(c.Sequence); err != nil {
		return err
	}
	batch, err := rolelease.RaiseSweepWatermark(w.leaseRead(lrRole), rolelease.StreamPosition{StreamID: w.streams().Mailbox, Sequence: c.Sequence})
	if err != nil {
		return err
	}
	return w.apply(batch)
}
