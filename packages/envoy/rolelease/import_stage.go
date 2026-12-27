package rolelease

import (
	"bytes"
	"fmt"
	"time"
)

// ImportStageRead is a complete leader read of one role's staged keys and canonical mailbox.
// Proved distinguishes canonical orphan wrappers from uncommitted import leftovers.
type ImportStageRead struct {
	Read      bool
	Proved    bool
	Lanes     []ImportCandidate
	Fence     FenceLog
	Listing   Listing
	Copies    []MailboxCopy
	Sequences []SequenceRead
}

// ImportBatchInput binds a staged import to the exact activation and key revisions read.
// Join writes only its group, retaining the existing canonical admission and index.
type ImportBatchInput struct {
	Lease        RoleRecord
	ActivationID string
	Key          string
	Record       SendRecord
	Join         bool
	Rebuild      bool
	Reads        ImportStageRead
}

// StageDisposal is one step of a disposal: the write to apply, or else the claimed copies to delete
// from the mailbox. The caller reads again after each step. Neither is set once nothing is left.
type StageDisposal struct {
	Copies []StoredCopy
	Write  *Batch
}

// ImportRetirement is a legacy original whose committed target still needs transport retirement.
type ImportRetirement struct {
	Entry  Entry
	Record SendRecord
	Group  ImportGroup
}

// ImportCompletion returns one staged decision to apply, one retirement or one durable completion
// step.
type ImportCompletion struct {
	Apply  *StagedDecision
	Retire *ImportRetirement
	Write  *Batch
	Done   bool
}

// StageLossInput supplies complete canonical and exact old-end reads for a provisional debt.
// Keys is a complete listing of the role's import groups made at or after the record's revision: a
// group keeps every original occurrence, so an ended earlier attempt cannot discharge a live one.
type StageLossInput struct {
	Key           string
	Read          Entry
	CanonicalRead bool
	Copies        []MailboxCopy
	OldEndRead    bool
	Ended         []ImportOccurrence
	Keys          Listing
	Notices       []SentNotice
	Now           time.Time
}

type importGroupEntry struct {
	entry Entry
	group ImportGroup
}

type importSendEntry struct {
	entry Entry
	send  SendRecord
}

type importCoverageEntry struct {
	entry    Entry
	coverage ImportCoverage
}

type importSnapshot struct {
	groups     []importGroupEntry
	sends      []importSendEntry
	coverage   []importCoverageEntry
	decisions  []moveDecisionEntry
	open       []Entry
	entries    map[string]Entry
	generation uint64
	role       string
}

func readImportStages(lease RoleRecord, read ImportStageRead) (importSnapshot, error) {
	if !read.Read {
		return importSnapshot{}, ErrIncompleteEvidence
	}
	info, err := keyOf(KindLease, lease.Key)
	if err != nil {
		return importSnapshot{}, err
	}
	if read.Listing.LastSequence < lease.Revision {
		return importSnapshot{}, fmt.Errorf("%w: the listing ends at %d, before the lease's revision %d", ErrIncompleteEvidence, read.Listing.LastSequence, lease.Revision)
	}
	out := importSnapshot{generation: info.Generation, role: info.Role, entries: make(map[string]Entry)}
	for _, entry := range read.Listing.Entries {
		key, err := ParseKey(entry.Key)
		if err != nil {
			return importSnapshot{}, err
		}
		if key.Generation != info.Generation {
			continue
		}
		if entry.Revision == 0 {
			return importSnapshot{}, ErrIncompleteEvidence
		}
		out.entries[entry.Key] = entry
		if entry.Deleted {
			continue
		}
		switch key.Kind {
		case KindImportGroup:
			if key.Role != info.Role {
				continue
			}
			g, err := DecodeImportGroup(entry.Key, entry.Value)
			if err != nil {
				return importSnapshot{}, err
			}
			out.groups = append(out.groups, importGroupEntry{entry: entry, group: g})
		case KindImportCoverage:
			if key.Role != info.Role {
				continue
			}
			c, err := DecodeImportCoverage(entry.Key, entry.Value)
			if err != nil {
				return importSnapshot{}, err
			}
			out.coverage = append(out.coverage, importCoverageEntry{entry: entry, coverage: c})
		case KindAdmission:
			r, err := DecodeAdmissionRecord(entry.Key, entry.Value)
			if err != nil {
				return importSnapshot{}, err
			}
			if r.Send != nil && r.Send.Role == info.Role {
				out.sends = append(out.sends, importSendEntry{entry: entry, send: *r.Send})
			}
			if (r.Send != nil && r.Send.Role == info.Role || r.Control != nil && r.Control.Role == info.Role) && openLegacyAction(r) {
				out.open = append(out.open, entry)
			}
		case KindMoveDecision:
			if key.Role != info.Role {
				continue
			}
			d, err := DecodeMoveDecision(entry.Key, entry.Value)
			if err != nil {
				return importSnapshot{}, err
			}
			out.decisions = append(out.decisions, moveDecisionEntry{entry: entry, decision: d})
		}
	}
	return out, nil
}

func importLeaseGuard(lease RoleRecord, activation string) (KeyOp, error) {
	if !isNonce(activation) || lease.Revision == 0 {
		return KeyOp{}, ErrActivationMismatch
	}
	switch {
	case lease.Authority() != nil:
	case lease.Lease.Activating != nil && lease.Lease.Activating.ActivationID == activation && (lease.Lease.Activating.Phase == PhaseGuard || lease.Lease.Activating.Phase == PhaseQuiesced):
	default:
		return KeyOp{}, ErrActivationMismatch
	}
	value, err := EncodeLease(lease.Lease)
	return UpdateOp(lease.Key, value, lease.Revision), err
}

func importWriteAt(snapshot importSnapshot, key string, value []byte) KeyOp {
	if entry, ok := snapshot.entries[key]; ok {
		return UpdateOp(key, value, entry.Revision)
	}
	return CreateOp(key, value)
}

func sameStageValue(snapshot importSnapshot, key string, value []byte) bool {
	entry, ok := snapshot.entries[key]
	return ok && !entry.Deleted && bytes.Equal(entry.Value, value)
}

func (d ImportDecision) stageBatch(in ImportBatchInput) (Batch, error) {
	guard, err := importLeaseGuard(in.Lease, in.ActivationID)
	if err != nil {
		return Batch{}, err
	}
	snapshot, err := readImportStages(in.Lease, in.Reads)
	if err != nil {
		return Batch{}, err
	}
	groupInfo, err := keyOf(KindImportGroup, d.GroupKey)
	if err != nil {
		return Batch{}, err
	}
	if groupInfo.Generation != snapshot.generation || groupInfo.Role != snapshot.role {
		return Batch{}, ErrInvalidRequest
	}
	if in.Join {
		if !ImportRecordEffective(in.Lease, in.Record) {
			return Batch{}, ErrNotCommitted
		}
		d, err = d.bindJoined(in.Record)
	} else {
		d, err = d.bindStored(in.Record, in.Reads.Copies)
	}
	if err != nil {
		return Batch{}, err
	}
	if in.Lease.Commits(in.ActivationID) {
		for _, held := range snapshot.groups {
			if held.entry.Key == d.GroupKey && held.group.Target.same(d.Group.Target) && (held.group.StagedBy == "" || held.group.StagedBy == in.ActivationID) {
				return Batch{}, nil
			}
		}
		return Batch{}, ErrRecordState
	}
	group := d.Group
	group.StagedBy = in.ActivationID
	if entry, ok := snapshot.entries[d.GroupKey]; ok && !entry.Deleted {
		old, err := DecodeImportGroup(d.GroupKey, entry.Value)
		if err != nil {
			return Batch{}, err
		}
		if old.StagedBy == "" || old.StagedBy != in.ActivationID && in.Lease.Commits(old.StagedBy) {
			if !in.Join || !old.Target.same(group.Target) || old.Role != group.Role || old.EventID != group.EventID || old.Source != group.Source || old.SourceEventID != group.SourceEventID || old.IssuedAt != group.IssuedAt || old.Payload != group.Payload || old.Summary != group.Summary {
				return Batch{}, ErrAdmissionReuse
			}
			group.Outcome, group.StagedBy = old.Outcome, old.StagedBy
			group.Deadline = minTime(group.Deadline, old.Deadline)
			for _, occurrence := range old.Occurrences {
				if !hasImportOccurrence(group.Occurrences, occurrence) {
					group.Occurrences = append(group.Occurrences, occurrence)
				}
			}
		}
	}
	groupValue, err := EncodeImportGroup(d.GroupKey, group)
	if err != nil {
		return Batch{}, err
	}
	if in.Join {
		if sameStageValue(snapshot, d.GroupKey, groupValue) {
			return Batch{}, nil
		}
		return NewBatch(LeaseBucket, []WriteKind{WriteMoveImport}, guard, importWriteAt(snapshot, d.GroupKey, groupValue)), nil
	}
	admission, err := keyOf(KindAdmission, in.Key)
	if err != nil {
		return Batch{}, err
	}
	if admission.Generation != snapshot.generation || in.Record.Role != snapshot.role {
		return Batch{}, ErrInvalidRequest
	}
	record, err := d.ImportedRecord(in.Record)
	if err != nil {
		return Batch{}, err
	}
	if in.Rebuild {
		record = in.Record
		if record.Anchor == nil || record.Copy == nil || !record.Copy.same(d.Group.Target) || record.Caller != nil || record.Decision != nil {
			return Batch{}, ErrRecordState
		}
	}
	record.StagedBy = in.ActivationID
	if entry, ok := snapshot.entries[in.Key]; ok && !entry.Deleted {
		old, err := DecodeAdmissionRecord(in.Key, entry.Value)
		if err != nil {
			return Batch{}, err
		}
		if old.Send == nil || old.Send.Anchor == nil || old.Send.Decision != nil || old.Send.StagedBy != in.ActivationID && ImportRecordEffective(in.Lease, *old.Send) {
			return Batch{}, ErrAdmissionReuse
		}
		if old.Send.PublicationID != record.PublicationID || old.Send.Role != record.Role || old.Send.StatedSender != record.StatedSender {
			return Batch{}, ErrAdmissionReuse
		}
		record.StageDebt = old.Send.StageDebt
	}
	index, err := IndexWrite(in.Key, record, *record.Copy)
	if err != nil {
		return Batch{}, err
	}
	indexOp := index.Ops[0]
	if entry, ok := snapshot.entries[indexOp.Key]; ok && !entry.Deleted {
		held, err := DecodeIndexEntry(entry.Key, entry.Value)
		if err != nil {
			return Batch{}, err
		}
		if held.Admission != in.Key || held.Disposed {
			return Batch{}, ErrAdmissionReuse
		}
	}
	value, err := EncodeAdmissionRecord(in.Key, AdmissionRecord{Send: &record})
	if err != nil {
		return Batch{}, err
	}
	if sameStageValue(snapshot, d.GroupKey, groupValue) && sameStageValue(snapshot, in.Key, value) && sameStageValue(snapshot, indexOp.Key, indexOp.Value) {
		return Batch{}, nil
	}
	return NewBatch(LeaseBucket, []WriteKind{WriteMoveImport}, guard, importWriteAt(snapshot, d.GroupKey, groupValue), importWriteAt(snapshot, indexOp.Key, indexOp.Value), importWriteAt(snapshot, in.Key, value)), nil
}

func importCopyAt(copies []MailboxCopy, target StoredCopy) *MailboxCopy {
	for _, c := range copies {
		if c.Sequence == target.Sequence && storedStreamID(c) == target.StreamID && c.StoredAt.Equal(target.StoredAt) {
			return &c
		}
	}
	return nil
}

func hasImportOccurrence(occurrences []ImportOccurrence, target ImportOccurrence) bool {
	for _, occurrence := range occurrences {
		if occurrence.Sequence == target.Sequence && occurrence.StoredAt.Equal(target.StoredAt) {
			return true
		}
	}
	return false
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func importMark(lease RoleRecord, activation string, fence FenceLog) bool {
	info, err := keyOf(KindLease, lease.Key)
	if err != nil || fence.check(info.Role) != nil {
		return false
	}
	mark := fence.Find(TurnCommit, activation)
	return mark != nil && mark.Sequence != 0
}
