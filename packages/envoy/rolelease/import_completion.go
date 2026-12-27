package rolelease

import (
	"fmt"
	"slices"
	"time"
)

// DecideStageDebt preserves one unknown-history report obligation before releasing a recovery guard.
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
	for _, s := range snapshot.sends {
		if s.send.Anchor == nil || s.send.StageDebt || s.send.Decision != nil || ImportRecordEffective(lease, s.send) || s.send.Copy == nil || known(*s.send.Copy) {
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
		if !ok {
			continue
		}
		_, wrapper, err := DecodeStoredRoleCopy(copy.Body)
		if err != nil {
			return nil, err
		}
		if wrapper.Anchor == nil {
			continue
		}
		target := StoredCopy{StreamID: storedStreamID(copy), Sequence: copy.Sequence, StoredAt: copy.StoredAt}
		if known(target) {
			continue
		}
		r := recovery{in: RecoveryInput{Role: snapshot.role, Basis: RecoveryBasis{Generation: snapshot.generation}}}
		key, send, err := r.orphanRecord(project, copy)
		if err != nil {
			return nil, err
		}
		if entry, ok := snapshot.entries[key]; ok && !entry.Deleted {
			continue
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

func lossGroups(in StageLossInput, send SendRecord) ([]ImportGroup, error) {
	if in.Keys.LastSequence < in.Read.Revision {
		return nil, fmt.Errorf("%w: the import groups were listed at %d, before the record's revision %d", ErrIncompleteEvidence, in.Keys.LastSequence, in.Read.Revision)
	}
	admission, err := keyOf(KindAdmission, in.Key)
	if err != nil {
		return nil, err
	}
	var groups []ImportGroup
	for _, entry := range in.Keys.Entries {
		info, err := ParseKey(entry.Key)
		if err != nil {
			return nil, err
		}
		if entry.Deleted || info.Kind != KindImportGroup || info.Generation != admission.Generation || info.Role != send.Role {
			continue
		}
		group, err := DecodeImportGroup(entry.Key, entry.Value)
		if err != nil {
			return nil, err
		}
		groups = append(groups, group)
	}
	return groups, nil
}

func stageOldEnded(ended []ImportOccurrence, groups []ImportGroup, send SendRecord) bool {
	for _, group := range groups {
		if send.Copy == nil || group.Role != send.Role || !group.Target.same(*send.Copy) {
			continue
		}
		kept := false
		for _, occurrence := range group.Occurrences {
			if occurrence.Kind == OccurrenceForward {
				continue
			}
			kept = true
			if !hasImportOccurrence(ended, occurrence) {
				return false
			}
		}
		return kept
	}
	return slices.ContainsFunc(ended, func(o ImportOccurrence) bool {
		return occurrenceAnchor(o, *send.Anchor)
	})
}

// DecideStageLoss commits a provisional stage's recovery loss at its original deadline.
// It retains original coordinates and notice inputs and never grants authority to an aborted copy.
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
	if !in.CanonicalRead || !in.OldEndRead {
		return nil, ErrIncompleteEvidence
	}
	groups, err := lossGroups(in, send)
	if err != nil {
		return nil, err
	}
	digest, err := RecordDigest(send)
	if err != nil {
		return nil, err
	}
	original := send.OriginalCopy()
	n := PendingNotice{PublicationID: send.PublicationID, Digest: digest.String(), Reason: NoticeLost}
	var nonces []string
	for _, copy := range in.Copies {
		if marker, ok := gapOf(copy, digest.String()); ok && marker.marks(n, &send) {
			nonces = append(nonces, marker.nonce)
		}
	}
	r := recovery{in: RecoveryInput{Notices: in.Notices}}
	told := r.told(n, original, begun(send, original), "", nonces...)
	oldEnded := stageOldEnded(in.Ended, groups, send)
	send.Copy, send.Original, send.MarkerOnly = nil, original, false
	send.endLost(LossRecovery)
	if told != nil {
		send.Decision.Nonce = noticeNonce(*told)
	} else if len(nonces) != 0 {
		send.Decision.Nonce = nonces[0]
	}
	send.Decision.Owed = !oldEnded && told == nil && !send.Unaddressed()
	batch, err := sendUpdate(in.Key, in.Read.Revision, send, WriteAdmissionTransition)
	batch.UnknownSender = !oldEnded && told == nil && send.Unaddressed()
	return &batch, err
}

// DecideImportCompletion has each staged decision applied (ApplyMoveSend, ApplyMoveControl), decides
// each proved import whose undecided copy is gone, retires originals, completes one stage, then
// clears PendingImport: without that import no decision of the move can be applied any more. An
// original is retired only while its imported copy is stored or its record holds the end of it, so a
// gone copy is decided first, expired past its deadline and lost before it.
// Completing an overdue copy atomically records its owed expiry before the copy can become DATA.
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
	if owed, err := snapshot.owed(activation); err != nil || owed != nil {
		return ImportCompletion{Apply: owed}, err
	}
	write := func(op KeyOp) ImportCompletion {
		batch := NewBatch(LeaseBucket, []WriteKind{WriteImportCompletion}, guard, op)
		return ImportCompletion{Write: &batch}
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
	return fmt.Errorf("%w: neither the mailbox nor a record keeps the imported copy at %d", ErrCopyUnverified, target.Sequence)
}
