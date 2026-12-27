package rolelease

import (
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

func stageOldEnded(in StageLossInput, send SendRecord) bool {
	for _, group := range in.Groups {
		if send.Copy == nil || group.Role != send.Role || !group.Target.same(*send.Copy) {
			continue
		}
		kept := false
		for _, occurrence := range group.Occurrences {
			if occurrence.Kind == OccurrenceForward {
				continue
			}
			kept = true
			if !hasImportOccurrence(in.Ended, occurrence) {
				return false
			}
		}
		return kept
	}
	return slices.ContainsFunc(in.Ended, func(o ImportOccurrence) bool {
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
	digest, err := RecordDigest(send)
	if err != nil {
		return nil, err
	}
	var nonces []string
	for _, copy := range in.Copies {
		if marker, ok := gapOf(copy, digest.String()); ok && marker.id == NoticeLost {
			nonces = append(nonces, marker.nonce)
		}
	}
	n := PendingNotice{PublicationID: send.PublicationID, Digest: digest.String()}
	r := recovery{in: RecoveryInput{Notices: in.Notices}}
	told := r.told(n, send.OriginalCopy(), send.CreatedAt, "", nonces...)
	oldEnded := stageOldEnded(in, send)
	original := send.OriginalCopy()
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

// DecideImportCompletion retires originals, completes one stage, then clears PendingImport.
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
	for _, s := range snapshot.sends {
		if s.send.Path != PathAction || s.send.Converted || s.send.Copy == nil || s.send.Retired != nil || s.send.State != SendStored && s.send.State != SendSettled {
			continue
		}
		for _, g := range snapshot.groups {
			if g.group.StagedBy != "" && g.group.StagedBy != activation {
				continue
			}
			if hasImportOccurrence(g.group.Occurrences, ImportOccurrence{Sequence: s.send.Copy.Sequence, StoredAt: s.send.Copy.StoredAt}) {
				return ImportCompletion{Retire: &ImportRetirement{Entry: s.entry, Record: s.send, Group: g.group}}, nil
			}
		}
	}
	write := func(op KeyOp) ImportCompletion {
		batch := NewBatch(LeaseBucket, []WriteKind{WriteImportCompletion}, guard, op)
		return ImportCompletion{Write: &batch}
	}
	for _, s := range snapshot.sends {
		if s.send.StagedBy != activation {
			continue
		}
		if s.send.StageDebt && s.send.Decision == nil {
			return ImportCompletion{}, ErrRecordState
		}
		s.send.StagedBy = ""
		if s.send.State == SendStored && s.send.Decision == nil && s.send.Anchor != nil && !now.Before(s.send.Anchor.StoredAt.Add(CopyWindow)) {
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
