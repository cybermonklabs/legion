package rolelease

import (
	"fmt"
	"slices"
	"time"
)

// DecideStageDebt decides what a staged copy still owes its sender, before a recovery releases its guard over
// a role that keeps no lease. Nothing is owed for a copy that is younger than CopyWindow and whose stream
// lost nothing since. For any other copy the old lanes are looked at once, here and not at the copy's
// deadline, since the old path takes the message off them meanwhile. Where they answer, by an occurrence that
// still waits or by one that was handed over or ended after the copy's fence (stagedMessage), the copy gets a
// record of its own in the state told, which names the answer, and a record that owed the report goes: the
// answer then outlives the message on the lane. Otherwise the report is owed, and a copy that has no record in
// this generation gets one from its wrapper.
//
// A copy with a record of its own is passed over. A look that is incomplete, or that met a message which no
// build reads, decides nothing: ErrIncompleteEvidence.
func DecideStageDebt(lease RoleRecord, activation string, read ImportStageRead, lostNothingSince, now time.Time) (*Batch, error) {
	guard, err := importLeaseGuard(lease, activation)
	if err != nil {
		return nil, err
	}
	if now.IsZero() {
		return nil, ErrInvalidRequest
	}
	snapshot, err := readImportStages(lease, read)
	if err != nil {
		return nil, err
	}
	known := func(copy StoredCopy) bool {
		return !lostNothingSince.IsZero() && !copy.StoredAt.Before(lostNothingSince) && now.Before(copy.StoredAt.Add(CopyWindow))
	}
	look := func(send SendRecord) (*StreamPosition, error) {
		switch {
		case !read.LanesRead || !isStreamID(read.History.StreamID):
			return nil, fmt.Errorf("%w: the old lanes were not read whole for the staged copy at %d", ErrIncompleteEvidence, send.Copy.Sequence)
		case len(read.Unreadable) != 0:
			return nil, fmt.Errorf("%w: no build reads the message at %d of the old lanes, which can be that of the staged copy at %d", ErrIncompleteEvidence, read.Unreadable[0].Sequence, send.Copy.Sequence)
		}
		message := stagedMessageOf(send)
		seen, err := message.look(read.History, read.Lanes)
		if err != nil {
			return nil, err
		}
		kept, err := message.kept(read.History, seen)
		switch {
		case err != nil:
			return nil, err
		case kept != nil:
			return &StreamPosition{StreamID: kept.StreamID, Sequence: kept.Sequence}, nil
		case seen.ended != 0:
			return &StreamPosition{StreamID: read.History.StreamID, Sequence: seen.ended}, nil
		}
		return nil, nil
	}
	for _, s := range snapshot.sends {
		if s.send.Anchor == nil || s.send.Decision != nil || ImportRecordEffective(lease, s.send) || s.send.Copy == nil || snapshot.hasRecord(*s.send.Copy) ||
			!s.send.StageDebt && known(*s.send.Copy) {
			continue
		}
		answer, err := look(s.send)
		if err != nil {
			return nil, err
		}
		if answer != nil {
			batch, err := snapshot.endStage(guard, importCopyAt(read.Copies, *s.send.Copy), *answer, s)
			if err != nil || batch != nil {
				return batch, err
			}
			continue
		}
		if s.send.StageDebt {
			continue
		}
		s.send.StageDebt = true
		value, err := EncodeAdmissionRecord(s.entry.Key, AdmissionRecord{Send: &s.send})
		if err != nil {
			return nil, err
		}
		batch := NewBatch(LeaseBucket, []WriteKind{WriteRecoveryGuard}, guard, UpdateOp(s.entry.Key, value, s.entry.Revision))
		return &batch, nil
	}
	for _, copy := range read.Copies {
		project, ok := copyProjectOf(snapshot.role, copy)
		target := StoredCopy{StreamID: storedStreamID(copy), Sequence: copy.Sequence, StoredAt: copy.StoredAt}
		if !ok || snapshot.hasRecord(target) {
			continue
		}
		_, wrapper, err := DecodeStoredRoleCopy(copy.Body)
		if err != nil {
			return nil, err
		}
		if wrapper.Anchor == nil || known(target) {
			continue
		}
		key, send, err := readRoleCopy(snapshot.generation, snapshot.role, project, copy)
		if err != nil {
			return nil, err
		}
		if entry, ok := snapshot.entries[key]; ok && !entry.Deleted {
			continue
		}
		answer, err := look(send)
		if err != nil {
			return nil, err
		}
		if answer != nil {
			return snapshot.endStage(guard, &copy, *answer, importSendEntry{})
		}
		send.StagedBy, send.StageDebt = "", true
		value, err := EncodeAdmissionRecord(key, AdmissionRecord{Send: &send})
		if err != nil {
			return nil, err
		}
		batch := NewBatch(LeaseBucket, []WriteKind{WriteRecoveryGuard}, guard, importWriteAt(snapshot, key, value))
		return &batch, nil
	}
	return nil, nil
}

// endStage ends the obligation of the staged copy, nil where the mailbox no longer holds it, by the message
// at answer. It is nil where nothing is left to write.
func (s importSnapshot) endStage(guard KeyOp, copy *MailboxCopy, answer StreamPosition, held importSendEntry) (*Batch, error) {
	kinds, ops := []WriteKind{WriteRecoveryGuard}, []KeyOp{guard}
	if copy != nil {
		op, kind, err := CopyRecordWrite(s.copied, CopyRecord{
			State: CopyTold, StreamID: copy.StreamID, Sequence: copy.Sequence, StoredAt: copy.StoredAt, Nonce: newNonce(),
			EndedBy: &DebtEnd{Stream: NotificationStream, StreamID: answer.StreamID, Sequence: answer.Sequence},
		})
		if err != nil {
			return nil, err
		}
		kinds, ops = append(kinds, kind), append(ops, op)
	}
	if held.send.StageDebt {
		kinds, ops = append(kinds, WriteStageDisposal), append(ops, DeleteOp(held.entry.Key, held.entry.Revision))
	}
	if len(ops) == 1 {
		return nil, nil
	}
	batch := NewBatch(LeaseBucket, kinds, ops...)
	return &batch, nil
}

func (in StageLossInput) checkKeys(role string) error {
	if in.Keys.LastSequence < in.Read.Revision {
		return fmt.Errorf("%w: the role's keys were listed at %d, before the record's revision %d", ErrIncompleteEvidence, in.Keys.LastSequence, in.Read.Revision)
	}
	admission, err := keyOf(KindAdmission, in.Key)
	if err != nil {
		return err
	}
	return in.Keys.whole(append(RoleFilters(admission.Generation, role), "adm.>")...)
}

func stageAnswered(in StageLossInput, send SendRecord) (bool, error) {
	message, ok := messageOf(send)
	if !ok {
		return false, nil
	}
	stage, err := keyOf(KindAdmission, in.Key)
	if err != nil {
		return false, err
	}
	same := func(other SendRecord) bool {
		held, ok := messageOf(other)
		return ok && held == message && other.Role == send.Role && (other.Path != PathAction || other.Converted)
	}
	for _, c := range in.Copies {
		project, ok := copyProjectOf(send.Role, c)
		if !ok {
			continue
		}
		if _, held, err := readRoleCopy(stage.Generation, send.Role, project, c); err == nil && held.Anchor == nil && same(held) {
			return true, nil
		}
	}
	key, err := FormatKey(KeyInfo{Kind: KindLease, Generation: stage.Generation, Role: send.Role})
	if err != nil {
		return false, err
	}
	read := LeaseRead{Key: key, Absent: true}
	if entry := in.Keys.live(key); entry != nil {
		read = LeaseRead{Key: key, Found: true, Entry: *entry}
	}
	lease, err := read.Record()
	if err != nil {
		return false, err
	}
	for _, entry := range in.Keys.Entries {
		info, err := ParseKey(entry.Key)
		if err != nil {
			return false, err
		}
		if entry.Deleted || info.Kind != KindAdmission || info.Generation > stage.Generation || entry.Key == in.Key {
			continue
		}
		record, err := DecodeAdmissionRecord(entry.Key, entry.Value)
		if err != nil {
			return false, err
		}
		if record.Send != nil && same(*record.Send) && ImportRecordEffective(lease, *record.Send) {
			return true, nil
		}
	}
	return false, nil
}

// toldAfter returns the exact notice of this loss that lies after the fence of the activation that stored
// the copy. An earlier one told the sender of an earlier attempt.
func toldAfter(in StageLossInput, n PendingNotice, original *StoredCopy, fence StreamPosition, nonces []string) (*SentNotice, error) {
	for i, sent := range in.Notices {
		if !n.toldBy(sent, original, nonces...) {
			continue
		}
		if sent.StreamID != in.History.StreamID {
			return nil, fmt.Errorf("%w: the notice %s is of stream %q, and the history of %s", ErrIncompleteEvidence, sent.MsgID, sent.StreamID, in.History.StreamID)
		}
		after, err := in.History.After(fence, sent.Sequence)
		if err != nil {
			return nil, err
		}
		if after {
			return &in.Notices[i], nil
		}
	}
	return nil, nil
}

func stageCopyRecord(in StageLossInput, send SendRecord) (bool, error) {
	original := send.OriginalCopy()
	if original == nil {
		return false, nil
	}
	copy := importCopyAt(in.Copies, *original)
	if copy == nil {
		return false, nil
	}
	stage, err := keyOf(KindAdmission, in.Key)
	if err != nil {
		return false, err
	}
	copied, err := ReadCopyRecords(stage.Generation, send.Role, in.Keys)
	if err != nil {
		return false, err
	}
	own, err := copied.Of(*copy)
	return own != nil, err
}

// DecideStageLoss commits a provisional stage's recovery loss at its original deadline.
// It retains original coordinates and notice inputs and never grants authority to an aborted copy.
// The sender's notice is owed unless this loss was told already, or the old path ended the message: a notice
// counts only after the fence that the copy's anchor names (stagedMessage.look). One before it told the sender
// of an earlier attempt.
//
// Where the old path has the message (stagedMessage.kept), or a canonical copy or an effective record of the
// message answers for it, that one gives the message its one notice, and the stage's record is deleted. An
// end as lost would stand in the way of the other: a retry would be answered with it, and a later import
// would join the original to it. A copy with a record of its own is told through that record, so its stage
// decides nothing (nil).
func DecideStageLoss(in StageLossInput) (*Batch, error) {
	send, err := readSend(in.Key, in.Read)
	if err != nil {
		return nil, err
	}
	if !send.StageDebt || send.Decision != nil {
		return nil, nil
	}
	if send.Anchor == nil || in.Now.IsZero() || in.Read.Revision == 0 {
		return nil, ErrInvalidRequest
	}
	if in.Now.Before(send.Anchor.StoredAt.Add(CopyWindow)) {
		return nil, nil
	}
	if !in.CanonicalRead || !in.OldEndRead || len(in.Unreadable) != 0 || !isStreamID(in.Mailbox.StreamID) || !isStreamID(in.History.StreamID) {
		return nil, ErrIncompleteEvidence
	}
	if own, err := stageCopyRecord(in, send); err != nil || own {
		return nil, err
	}
	if err := in.checkKeys(send.Role); err != nil {
		return nil, err
	}
	digest, err := RecordDigest(send)
	if err != nil {
		return nil, err
	}
	subject, err := roleMailbox(send.Role, send.Project)
	if err != nil {
		return nil, err
	}
	original := send.OriginalCopy()
	n := PendingNotice{PublicationID: send.PublicationID, Digest: digest.String(), Reason: NoticeLost, EvidenceStreamID: in.Mailbox.StreamID}
	var nonces []string
	for _, copy := range in.Copies {
		if marker, ok := n.markedBy(copy, subject, &send); ok {
			nonces = append(nonces, marker.nonce)
		}
	}
	told, err := toldAfter(in, n, original, send.Anchor.Fence, nonces)
	if err != nil {
		return nil, err
	}
	message := stagedMessageOf(send)
	seen, err := message.look(in.History, in.Lanes, in.Ended)
	if err != nil {
		return nil, err
	}
	ended := seen.ended != 0
	if told == nil && len(nonces) == 0 {
		kept, err := message.kept(in.History, seen)
		if err != nil {
			return nil, err
		}
		answered := kept != nil
		if !answered && !ended {
			if answered, err = stageAnswered(in, send); err != nil {
				return nil, err
			}
		}
		if answered {
			batch := NewBatch(LeaseBucket, []WriteKind{WriteStageDisposal}, DeleteOp(in.Key, in.Read.Revision))
			return &batch, nil
		}
	}
	send.Copy, send.Original, send.MarkerOnly = nil, original, false
	send.endLost(LossRecovery)
	if told != nil {
		send.Decision.Nonce = noticeNonce(*told)
	} else if len(nonces) != 0 {
		send.Decision.Nonce = nonces[0]
	}
	send.Decision.Owed = !ended && told == nil && !send.Unaddressed()
	batch, err := sendUpdate(in.Key, in.Read.Revision, send, WriteAdmissionTransition)
	batch.UnknownSender = !ended && told == nil && send.Unaddressed()
	return &batch, err
}

// DecideImportCompletion has each staged decision applied (ApplyMoveSend, ApplyMoveControl), decides
// each proved import whose undecided copy is gone, retires originals, completes one stage, then
// clears PendingImport: without that import no decision of the move can be applied any more. An
// original is retired only while its imported copy is stored or its record holds the end of it, so a
// gone copy is decided first, expired past its deadline and lost before it.
// Completing an overdue copy atomically records its owed expiry before the copy can become DATA.
// Completing a record that had no first answer sets that time: the old path has answered its sender,
// so the record's answer window runs from the end of the move that imported it, asked for or not.
//
// The stage of an action whose record was purged is deleted alone, at its revision. After the commit
// no legacy action of the role is admitted, so the whole listing's word that the record is gone stays
// true, and the batch needs no condition on the action's key.
func DecideImportCompletion(lease RoleRecord, activation string, read ImportStageRead, now time.Time) (ImportCompletion, error) {
	if !lease.Commits(activation) {
		if a := lease.Authority(); a != nil && a.PendingImport == nil {
			return ImportCompletion{Done: true}, nil
		}
		return ImportCompletion{}, ErrNotCommitted
	}
	if !importMark(lease, activation, read.Fence) {
		return ImportCompletion{}, ErrNotCommitted
	}
	if now.IsZero() {
		return ImportCompletion{}, ErrInvalidRequest
	}
	guard, err := importLeaseGuard(lease, activation)
	if err != nil {
		return ImportCompletion{}, err
	}
	snapshot, err := readImportStages(lease, read)
	if err != nil {
		return ImportCompletion{}, err
	}
	write := func(op KeyOp) ImportCompletion {
		batch := NewBatch(LeaseBucket, []WriteKind{WriteImportCompletion}, guard, op)
		return ImportCompletion{Write: &batch}
	}
	switch owed, err := snapshot.owed(activation); {
	case err != nil:
		return ImportCompletion{}, err
	case owed != nil && owed.Action.Key == "":
		return write(DeleteOp(owed.Stage.Key, owed.Stage.Revision)), nil
	case owed != nil:
		return ImportCompletion{Apply: owed}, nil
	}
	for _, s := range snapshot.sends {
		if !snapshot.missing(lease, read, s.send) || !snapshot.importedBy(lease, activation, s.send) {
			continue
		}
		if !read.Proved {
			return ImportCompletion{}, fmt.Errorf("%w: the mailbox does not show the undecided copy at %d", ErrCopyUnverified, s.send.Copy.Sequence)
		}
		if overdueStage(s.send, now) {
			s.send.Decision = &SendDecision{Reason: NoticeExpired, Nonce: newNonce(), ReadState: ReadUnknown, Owed: true}
		} else {
			s.send.Original, s.send.Copy = s.send.Copy, nil
			s.send.endLost(LossRecovery)
			s.send.Decision.Owed = !s.send.Unaddressed()
		}
		value, err := EncodeAdmissionRecord(s.entry.Key, AdmissionRecord{Send: &s.send})
		if err != nil {
			return ImportCompletion{}, err
		}
		return write(UpdateOp(s.entry.Key, value, s.entry.Revision)), nil
	}
	for _, s := range snapshot.sends {
		if s.send.Path != PathAction || s.send.Converted || s.send.Copy == nil || s.send.Retired != nil || s.send.State != SendStored && s.send.State != SendSettled {
			continue
		}
		for _, g := range snapshot.groups {
			if g.group.StagedBy != "" && g.group.StagedBy != activation {
				continue
			}
			if hasImportOccurrence(g.group.Occurrences, ImportOccurrence{Sequence: s.send.Copy.Sequence, StoredAt: s.send.Copy.StoredAt}) {
				if err := snapshot.keepsTarget(lease, read, g.group.Target); err != nil {
					return ImportCompletion{}, err
				}
				return ImportCompletion{Retire: &ImportRetirement{Entry: s.entry, Record: s.send, Group: g.group}}, nil
			}
		}
	}
	for _, s := range snapshot.sends {
		if s.send.StagedBy != activation {
			continue
		}
		if s.send.StageDebt && s.send.Decision == nil {
			return ImportCompletion{}, ErrRecordState
		}
		s.send.StagedBy = ""
		if s.send.AnsweredAt.IsZero() {
			s.send.AnsweredAt = now
		}
		if s.send.State == SendStored && s.send.Decision == nil && overdueStage(s.send, now) {
			state := lease.Authority().Projects[s.send.Project]
			if s.send.Copy != nil && !CopyDecided(state, s.send.Copy.Sequence) {
				s.send.Decision = &SendDecision{Reason: NoticeExpired, Nonce: newNonce(), ReadState: ReadUnknown, Owed: true}
			}
		}
		value, err := EncodeAdmissionRecord(s.entry.Key, AdmissionRecord{Send: &s.send})
		if err != nil {
			return ImportCompletion{}, err
		}
		return write(UpdateOp(s.entry.Key, value, s.entry.Revision)), nil
	}
	for _, g := range snapshot.groups {
		if g.group.StagedBy != activation {
			continue
		}
		g.group.StagedBy = ""
		value, err := EncodeImportGroup(g.entry.Key, g.group)
		if err != nil {
			return ImportCompletion{}, err
		}
		return write(UpdateOp(g.entry.Key, value, g.entry.Revision)), nil
	}
	for _, c := range snapshot.coverage {
		if c.coverage.StagedBy != activation {
			continue
		}
		c.coverage.StagedBy = ""
		value, err := EncodeImportCoverage(c.entry.Key, c.coverage)
		if err != nil {
			return ImportCompletion{}, err
		}
		return write(UpdateOp(c.entry.Key, value, c.entry.Revision)), nil
	}
	next := lease.Lease
	next.Active = lease.Authority().clone()
	if by := next.Active.PendingImport.Recovery; by != nil {
		next.Active.Recovered = by
	}
	next.Active.PendingImport = nil
	value, err := EncodeLease(next)
	if err != nil {
		return ImportCompletion{}, err
	}
	batch := NewBatch(LeaseBucket, []WriteKind{WriteImportCompletion}, UpdateOp(lease.Key, value, lease.Revision))
	return ImportCompletion{Write: &batch}, nil
}

func overdueStage(s SendRecord, now time.Time) bool {
	return s.Anchor != nil && !now.Before(s.Anchor.StoredAt.Add(CopyWindow))
}

func (s importSnapshot) importedBy(lease RoleRecord, activation string, send SendRecord) bool {
	return send.StagedBy == activation || ImportRecordEffective(lease, send) && slices.ContainsFunc(s.groups, func(g importGroupEntry) bool {
		return g.group.StagedBy == activation && g.group.Target.same(*send.Copy)
	})
}

func (s importSnapshot) missing(lease RoleRecord, read ImportStageRead, send SendRecord) bool {
	return send.State == SendStored && send.Decision == nil && send.Copy != nil && importCopyAt(read.Copies, *send.Copy) == nil &&
		!CopyDecided(lease.Authority().Projects[send.Project], send.Copy.Sequence)
}

func (s importSnapshot) keepsTarget(lease RoleRecord, read ImportStageRead, target StoredCopy) error {
	if importCopyAt(read.Copies, target) != nil {
		return nil
	}
	for _, held := range s.sends {
		original := held.send.OriginalCopy()
		if original != nil && original.same(target) && ImportRecordEffective(lease, held.send) && !s.missing(lease, read, held.send) {
			return nil
		}
	}
	if slices.ContainsFunc(s.ended, func(held SendRecord) bool {
		original := held.OriginalCopy()
		return original != nil && original.same(target)
	}) {
		return nil
	}
	return fmt.Errorf("%w: neither the mailbox nor a record keeps the imported copy at %d", ErrCopyUnverified, target.Sequence)
}
