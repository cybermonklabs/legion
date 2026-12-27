package rolelease

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// DecideStageDebt preserves one unknown-history report obligation before releasing a recovery guard.
// A copy that has no record in this generation gets one from its wrapper, and beside it the import
// group of every attempt that the scan or an import group of an earlier generation names, staged by the
// activation that stored the copy. An attempt that is gone is named in no later scan, and without it the
// old path's end of another attempt would pass for the end of the message (DecideStageLoss).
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
		ops := []KeyOp{guard, importWriteAt(snapshot, key, value)}
		group, err := debtGroup(snapshot, read.Lanes, copy, send)
		if err != nil {
			return nil, err
		}
		if group != nil {
			ops = append(ops, *group)
		}
		batch := NewBatch(LeaseBucket, []WriteKind{WriteRecoveryGuard}, ops...)
		return &batch, nil
	}
	return nil, nil
}

func debtGroup(snapshot importSnapshot, lanes []ImportCandidate, copy MailboxCopy, send SendRecord) (*KeyOp, error) {
	_, stagedBy, ok := native.ParseRoleCopyMsgID(copy.MsgID)
	if !ok || stagedBy == "" {
		return nil, nil
	}
	var message *ImportGroup
	add := func(g ImportGroup) {
		if message == nil {
			g.Occurrences = slices.Clone(g.Occurrences)
			message = &g
			return
		}
		for _, o := range g.Occurrences {
			if !hasImportOccurrence(message.Occurrences, o) {
				message.Occurrences = append(message.Occurrences, o)
			}
		}
	}
	for _, g := range snapshot.named {
		if g.names(send.Role, *send.Anchor, send.Copy) {
			add(g)
		}
	}
	for _, c := range lanes {
		if c.Evidence.Role != send.Role || !candidateAnchor(c.Evidence, send.Anchor) {
			continue
		}
		fields, _, occurrences, err := importOccurrences(c.Evidence)
		if err != nil && !errors.Is(err, ErrNoImportOccurrence) {
			return nil, err
		}
		add(ImportGroup{
			Role: c.Evidence.Role, Source: fields.Source, EventID: c.Evidence.EventID, SourceEventID: fields.SourceEventID,
			IssuedAt: fields.IssuedAt, Payload: fields.Payload, Summary: fields.Summary, Occurrences: occurrences,
		})
	}
	if message == nil {
		return nil, nil
	}
	message.Target, message.Deadline, message.StagedBy = *send.Copy, send.Anchor.StoredAt.Add(CopyWindow), stagedBy
	message.Outcome = ImportOutcome{Answer: SelectedAnswer{Outcome: OutcomeStored}}
	key, err := FormatKey(KeyInfo{
		Kind: KindImportGroup, Generation: snapshot.generation, Role: message.Role,
		GroupID: ImportGroupID(message.Role, message.Source, message.EventID, message.SourceEventID),
	})
	if err != nil {
		return nil, err
	}
	if entry, held := snapshot.entries[key]; held && !entry.Deleted {
		return nil, nil
	}
	value, err := EncodeImportGroup(key, *message)
	if err != nil {
		return nil, err
	}
	op := importWriteAt(snapshot, key, value)
	return &op, nil
}

func lossGroups(in StageLossInput, send SendRecord) ([]ImportGroup, error) {
	if in.Keys.LastSequence < in.Read.Revision {
		return nil, fmt.Errorf("%w: the import groups were listed at %d, before the record's revision %d", ErrIncompleteEvidence, in.Keys.LastSequence, in.Read.Revision)
	}
	admission, err := keyOf(KindAdmission, in.Key)
	if err != nil {
		return nil, err
	}
	if err := in.Keys.whole(append(RoleFilters(admission.Generation, send.Role), "adm.>")...); err != nil {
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

func stageAnswered(in StageLossInput, send SendRecord) (bool, error) {
	if stands, err := originalStands(in.Lanes, send); err != nil || stands {
		return stands, err
	}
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
	r := recovery{in: RecoveryInput{Role: send.Role, Basis: RecoveryBasis{Generation: stage.Generation}}}
	for _, c := range in.Copies {
		project, ok := copyProjectOf(send.Role, c)
		if !ok {
			continue
		}
		if _, held, err := r.orphanRecord(project, c); err == nil && held.Anchor == nil && same(held) {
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

// DecideStageLoss commits a provisional stage's recovery loss at its original deadline.
// It retains original coordinates and notice inputs and never grants authority to an aborted copy.
// The sender's notice is owed unless this loss was told already, or the old path ended every attempt
// that the import group or the scan names, the stage's own original among them: where neither names
// the original, no evidence shows its end.
//
// Where an eligible original on the old lanes, a canonical copy or an effective record of the message
// answers for it, that one gives the message its one notice, and the stage's record is deleted. An end
// as lost would stand in the way of the other: a retry would be answered with it, and a later import
// would join the original to it.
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
	if !in.CanonicalRead || !in.OldEndRead || !isStreamID(in.Mailbox.StreamID) {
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
	var told *SentNotice
	if at := slices.IndexFunc(in.Notices, func(sent SentNotice) bool { return n.toldBy(sent, original, nonces...) }); at >= 0 {
		told = &in.Notices[at]
	}
	oldEnded, _, err := messageAttempts{role: send.Role, anchor: *send.Anchor, target: original, lanes: in.Lanes, groups: groups, ended: in.Ended}.allEnded()
	if err != nil {
		return nil, err
	}
	if told == nil && len(nonces) == 0 {
		answered, err := stageAnswered(in, send)
		if err != nil {
			return nil, err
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
