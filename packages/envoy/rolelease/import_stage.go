package rolelease

import (
	"bytes"
	"fmt"
	"slices"
	"time"
)

// ImportStageRead is a complete leader read of one role's staged keys and canonical mailbox.
// Proved distinguishes canonical orphan wrappers from uncommitted import leftovers. Listing is whole
// and holds every key of the role (RoleFilters); an import that joined a record of an older
// generation needs that record in it too, since only it shows the end of the joined copy. Mailbox is the
// mailbox stream's identity and its last sequence, as its leader gave both before Copies were read, and the
// caller reads the mailbox after the listing: an index key is written once its copy is stored, so one above
// Mailbox shows a mailbox read from before that copy (ErrReadBehind). One mailbox read serves a whole pass of
// imports: the caller adds to Copies each copy that it stored and read back, and moves Mailbox to it. A
// disposal and a commit take a mailbox read of their own, since a copy that another helper stored under a
// claim meanwhile would read as gone. Both also need Lanes, the candidates of the scan that they go by: only
// they show that the old path ended a stage's original meanwhile. LanesRead says that this scan was
// complete, Unreadable names its messages that no build reads, and History is that of the notification
// stream, which orders an end or a delivery there against the fence of the activation that stored a copy.
type ImportStageRead struct {
	Read       bool
	Proved     bool
	Lanes      []ImportCandidate
	LanesRead  bool
	Unreadable []StreamPosition
	History    StreamHistory
	Fence      FenceLog
	Listing    Listing
	Mailbox    StreamPosition
	Copies     []MailboxCopy
	Sequences  []SequenceRead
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
// Keys is a whole listing of the role's keys (RoleFilters) and of the admission records of every
// generation (adm.>), made at or after the record's revision.
// Lanes are the candidates of a complete scan of the role's old lanes, and Ended those of every exact end
// notice whose occurrence left the lanes, with the notice's place: OldEndRead certifies both. Unreadable are
// the scan's messages that no build reads: with one of them nobody can say that the message is gone. Mailbox
// is the mailbox stream's identity and last sequence, as in ImportStageRead: a marker of another stream
// history tells nothing about this one. History is the notification stream's.
type StageLossInput struct {
	Key           string
	Read          Entry
	CanonicalRead bool
	Mailbox       StreamPosition
	Copies        []MailboxCopy
	OldEndRead    bool
	Lanes         []ImportCandidate
	Unreadable    []StreamPosition
	Ended         []ImportCandidate
	History       StreamHistory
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
	ended      []SendRecord
	coverage   []importCoverageEntry
	decisions  []moveDecisionEntry
	open       []Entry
	disposed   map[uint64]bool
	copied     CopyRecords
	recorded   map[StreamPosition]bool
	entries    map[string]Entry
	generation uint64
	role       string
}

func (p StreamPosition) reached(sequence uint64) error {
	if !isStreamID(p.StreamID) {
		return fmt.Errorf("%w: the mailbox read names no stream", ErrIncompleteEvidence)
	}
	if sequence > p.Sequence {
		return fmt.Errorf("%w: the mailbox read reached %d, before the copy at %d", ErrReadBehind, p.Sequence, sequence)
	}
	return nil
}

func olderEnd(entry Entry, role string) (*SendRecord, error) {
	r, err := DecodeAdmissionRecord(entry.Key, entry.Value)
	if err != nil || r.Send == nil || r.Send.Role != role || r.Send.StagedBy != "" || r.Send.StageDebt {
		return nil, err
	}
	if r.Send.Decision == nil && r.Send.State != SendSettled && r.Send.State != SendEnded {
		return nil, nil
	}
	return r.Send, nil
}

func readImportStages(lease RoleRecord, read ImportStageRead) (importSnapshot, error) {
	if !read.Read {
		return importSnapshot{}, ErrIncompleteEvidence
	}
	info, err := keyOf(KindLease, lease.Key)
	if err != nil {
		return importSnapshot{}, err
	}
	if err := read.Listing.whole(RoleFilters(info.Generation, info.Role)...); err != nil {
		return importSnapshot{}, err
	}
	if read.Listing.LastSequence < lease.Revision {
		return importSnapshot{}, fmt.Errorf("%w: the listing ends at %d, before the lease's revision %d", ErrIncompleteEvidence, read.Listing.LastSequence, lease.Revision)
	}
	copied, err := ReadCopyRecords(info.Generation, info.Role, read.Listing)
	if err != nil {
		return importSnapshot{}, err
	}
	recorded, err := recordedCopies(copied, read.Copies)
	if err != nil {
		return importSnapshot{}, err
	}
	out := importSnapshot{generation: info.Generation, role: info.Role, entries: map[string]Entry{}, disposed: map[uint64]bool{}, copied: copied, recorded: recorded}
	for _, entry := range read.Listing.Entries {
		key, err := ParseKey(entry.Key)
		if err != nil {
			return importSnapshot{}, err
		}
		if key.Generation < info.Generation && !entry.Deleted && key.Kind == KindAdmission {
			end, err := olderEnd(entry, info.Role)
			if err != nil {
				return importSnapshot{}, err
			}
			if end != nil {
				out.ended = append(out.ended, *end)
			}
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
		case KindIndex:
			if key.Role != info.Role {
				continue
			}
			index, err := DecodeIndexEntry(entry.Key, entry.Value)
			if err != nil {
				return importSnapshot{}, err
			}
			if err := read.Mailbox.reached(key.Sequence); err != nil {
				return importSnapshot{}, err
			}
			if index.Disposed {
				out.disposed[key.Sequence] = true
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

func recordedCopies(copied CopyRecords, copies []MailboxCopy) (map[StreamPosition]bool, error) {
	recorded := map[StreamPosition]bool{}
	for _, c := range copies {
		if _, ok := copyProjectOf(copied.Role, c); !ok {
			continue
		}
		own, err := copied.Of(c)
		if err != nil {
			return nil, err
		}
		if own != nil {
			recorded[StreamPosition{StreamID: storedStreamID(c), Sequence: c.Sequence}] = true
		}
	}
	return recorded, nil
}

// hasRecord reports whether the copy at target has a record of its own (CopyRecord), which alone says what
// the copy owes and when it goes.
func (s importSnapshot) hasRecord(target StoredCopy) bool {
	return s.recorded[StreamPosition{StreamID: target.StreamID, Sequence: target.Sequence}]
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

func (s importSnapshot) answeredFor(lease RoleRecord, target StoredCopy) bool {
	names := func(send SendRecord) bool {
		original := send.OriginalCopy()
		return original != nil && original.same(target)
	}
	return slices.ContainsFunc(s.ended, names) ||
		slices.ContainsFunc(s.sends, func(held importSendEntry) bool { return names(held.send) && ImportRecordEffective(lease, held.send) })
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
		if snapshot.hasRecord(d.Group.Target) {
			return Batch{}, fmt.Errorf("%w: the copy at %d has a record of its own, so nobody would receive it", ErrCopyUnverified, d.Group.Target.Sequence)
		}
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
	if !in.Join && importPassed(in.Lease, in.Record.Project, d.Group.Target.Sequence) {
		return Batch{}, fmt.Errorf("%w: the role's positions passed the copy at %d, so nobody would receive it", ErrCopyUnverified, d.Group.Target.Sequence)
	}
	group := d.Group
	group.StagedBy = in.ActivationID
	if entry, ok := snapshot.entries[d.GroupKey]; ok && !entry.Deleted {
		old, err := DecodeImportGroup(d.GroupKey, entry.Value)
		if err != nil {
			return Batch{}, err
		}
		if old.StagedBy == "" || old.StagedBy != in.ActivationID && in.Lease.Commits(old.StagedBy) {
			if !in.Join && snapshot.answeredFor(in.Lease, old.Target) ||
				in.Join && (!old.Target.same(group.Target) || old.Role != group.Role || old.EventID != group.EventID || old.Source != group.Source || old.SourceEventID != group.SourceEventID || old.IssuedAt != group.IssuedAt || old.Payload != group.Payload || old.Summary != group.Summary) {
				return Batch{}, ErrAdmissionReuse
			}
			if in.Join {
				group.Outcome, group.StagedBy = old.Outcome, old.StagedBy
				group.Deadline = minTime(group.Deadline, old.Deadline)
				for _, occurrence := range old.Occurrences {
					if !hasImportOccurrence(group.Occurrences, occurrence) {
						group.Occurrences = append(group.Occurrences, occurrence)
					}
				}
			}
		}
	}
	if in.Join && group.Outcome.Final == "" {
		joined, err := keyOf(KindAdmission, in.Key)
		if err != nil {
			return Batch{}, err
		}
		if joined.Generation != snapshot.generation && in.Record.finished() {
			group.Outcome = in.Record.finalOutcome()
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
	var staged *SendRecord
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
		staged, record.StageDebt = old.Send, old.Send.StageDebt
	}
	if !importTakes(in.ActivationID, *importCopyAt(in.Reads.Copies, d.Group.Target), staged) {
		return Batch{}, fmt.Errorf("%w: another activation stored the copy at %d, and no stage of this generation names it", ErrCopyUnverified, d.Group.Target.Sequence)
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

func importPassed(lease RoleRecord, project string, sequence uint64) bool {
	a := lease.Authority()
	if a == nil {
		return false
	}
	state := a.Projects[project]
	return CopyDecided(state, sequence) && !state.Pending.names(sequence)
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
