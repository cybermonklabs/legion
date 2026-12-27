package rolelease

import (
	"fmt"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func (s importSnapshot) disposed() (map[uint64]bool, error) {
	disposed := map[uint64]bool{}
	for key, entry := range s.entries {
		info, err := ParseKey(key)
		if entry.Deleted || err != nil || info.Kind != KindIndex || info.Role != s.role {
			continue
		}
		index, err := DecodeIndexEntry(key, entry.Value)
		if err != nil {
			return nil, err
		}
		if index.Disposed {
			disposed[info.Sequence] = true
		}
	}
	return disposed, nil
}

func (s importSnapshot) claim(copy MailboxCopy) (KeyOp, error) {
	project, ok := copyProjectOf(s.role, copy)
	if !ok {
		return KeyOp{}, fmt.Errorf("%w: the copy at %d is no copy of role %s", ErrInvalidRequest, copy.Sequence, s.role)
	}
	key, err := FormatKey(KeyInfo{Kind: KindIndex, Generation: s.generation, Role: s.role, Project: project, Sequence: copy.Sequence})
	if err != nil {
		return KeyOp{}, err
	}
	admission, err := FormatKey(KeyInfo{Kind: KindAdmission, Generation: s.generation, IDHash: ImportedKeyHash(copy.PublicationID)})
	if err != nil {
		return KeyOp{}, err
	}
	index := IndexEntry{Admission: admission}
	if entry, ok := s.entries[key]; ok && !entry.Deleted {
		if index, err = DecodeIndexEntry(key, entry.Value); err != nil {
			return KeyOp{}, err
		}
	}
	index.Disposed = true
	value, err := EncodeIndexEntry(key, index)
	if err != nil {
		return KeyOp{}, err
	}
	return importWriteAt(s, key, value), nil
}

func stageTargetTaken(lease RoleRecord, activation string, snapshot importSnapshot, target StoredCopy) bool {
	for _, g := range snapshot.groups {
		if g.group.Target.same(target) && (g.group.StagedBy == "" || g.group.StagedBy == activation || lease.Commits(g.group.StagedBy)) {
			return true
		}
	}
	for _, s := range snapshot.sends {
		original := s.send.OriginalCopy()
		if original != nil && original.same(target) && (s.send.StagedBy == activation || ImportRecordEffective(lease, s.send) && !s.send.StageDebt) {
			return true
		}
	}
	return false
}

func importGroupDebt(group ImportGroup, snapshot importSnapshot) bool {
	for _, s := range snapshot.sends {
		if s.send.StageDebt && s.send.Decision == nil && s.send.Copy != nil && s.send.Copy.same(group.Target) {
			return true
		}
	}
	return false
}

// DecideDisposal removes the stages and copies that no committed move took, one step for each answer.
// No store deletes a copy on a condition, and a later move can take a copy that this one does not:
// the old path can deliver the same message again meanwhile. So Write first claims each such copy in
// its index key, on the lease's revision, and an import binds no claimed copy (IndexEntry.Disposed).
// Only then does Copies name it, and a delete that is executed late, by whatever helper, removes
// nothing that a move took. Once the copies are gone, Write deletes the exact inactive key revisions.
// Debt records and their original-association groups survive until their loss has been decided.
// One answer deletes at most what one batch holds, and first the index entries, which only the stage's
// other keys lead to, so the caller decides again on a new read until nothing is left to delete. It
// deletes each decision that a move staged and did not commit.
func DecideDisposal(lease RoleRecord, activation string, read ImportStageRead) (StageDisposal, error) {
	return decideDisposal(lease, activation, read, true)
}

func decideDisposal(lease RoleRecord, activation string, read ImportStageRead, preserveEligible bool) (StageDisposal, error) {
	guard, err := importLeaseGuard(lease, activation)
	if err != nil {
		return StageDisposal{}, err
	}
	snapshot, err := readImportStages(lease, read)
	if err != nil {
		return StageDisposal{}, err
	}
	preservedAdmissions := map[string]bool{}
	var preservedCopies []StoredCopy
	if preserveEligible {
		preservedAdmissions, preservedCopies, err = importPreserved(lease, read, snapshot)
		if err != nil {
			return StageDisposal{}, err
		}
	}
	disposed, err := snapshot.disposed()
	if err != nil {
		return StageDisposal{}, err
	}
	preserved := func(target StoredCopy) bool {
		return !disposed[target.Sequence] && slices.ContainsFunc(preservedCopies, func(copy StoredCopy) bool { return copy.same(target) })
	}
	var targets []StoredCopy
	inactiveAdmissions := map[string]bool{}
	inactiveTargets := map[uint64]bool{}
	var keys []KeyOp
	for _, s := range snapshot.sends {
		ended, err := importEndedWithoutCommit(lease, read, s.send.Anchor)
		if err != nil {
			return StageDisposal{}, err
		}
		if !ended && preservedAdmissions[s.entry.Key] && !(s.send.Copy != nil && disposed[s.send.Copy.Sequence]) {
			continue
		}
		if s.send.StagedBy == "" && !s.send.StageDebt || s.send.StagedBy == activation || lease.Commits(s.send.StagedBy) {
			continue
		}
		if s.send.Copy != nil && !stageTargetTaken(lease, activation, snapshot, *s.send.Copy) {
			targets = append(targets, *s.send.Copy)
			inactiveTargets[s.send.Copy.Sequence] = true
		}
		inactiveAdmissions[s.entry.Key] = true
		if !s.send.StageDebt && s.send.Decision == nil {
			keys = append(keys, DeleteOp(s.entry.Key, s.entry.Revision))
		}
	}
	for _, g := range snapshot.groups {
		ended := false
		for _, occurrence := range g.group.Occurrences {
			anchor := ImportAnchor{StreamID: occurrence.StreamID, Sequence: occurrence.Sequence, StoredAt: occurrence.StoredAt}
			excluded, err := importEndedWithoutCommit(lease, read, &anchor)
			if err != nil {
				return StageDisposal{}, err
			}
			ended = ended || excluded
		}
		if !ended && preserved(g.group.Target) {
			continue
		}
		if g.group.StagedBy == "" || g.group.StagedBy == activation || lease.Commits(g.group.StagedBy) {
			continue
		}
		if !stageTargetTaken(lease, activation, snapshot, g.group.Target) {
			targets = append(targets, g.group.Target)
			inactiveTargets[g.group.Target.Sequence] = true
		}
		if !importGroupDebt(g.group, snapshot) {
			keys = append(keys, DeleteOp(g.entry.Key, g.entry.Revision))
		}
	}
	for _, c := range snapshot.coverage {
		if c.coverage.StagedBy != "" && c.coverage.StagedBy != activation && !lease.Commits(c.coverage.StagedBy) {
			keys = append(keys, DeleteOp(c.entry.Key, c.entry.Revision))
		}
	}
	for _, d := range snapshot.decisions {
		if d.decision.ActivationID != activation && !lease.Commits(d.decision.ActivationID) {
			keys = append(keys, DeleteOp(d.entry.Key, d.entry.Revision))
		}
	}
	for _, c := range read.Copies {
		if _, ok := copyProjectOf(snapshot.role, c); !ok {
			continue
		}
		_, wrapper, err := DecodeStoredRoleCopy(c.Body)
		if err != nil {
			return StageDisposal{}, err
		}
		ended, err := importEndedWithoutCommit(lease, read, wrapper.Anchor)
		if err != nil {
			return StageDisposal{}, err
		}
		if wrapper.Anchor == nil || read.Proved && !ended && !disposed[c.Sequence] {
			continue
		}
		target := StoredCopy{StreamID: storedStreamID(c), Sequence: c.Sequence, StoredAt: c.StoredAt}
		if !preserved(target) && !stageTargetTaken(lease, activation, snapshot, target) {
			targets = append(targets, target)
			inactiveTargets[target.Sequence] = true
		}
	}
	out := StageDisposal{}
	var claims []KeyOp
	for _, target := range targets {
		copy := importCopyAt(read.Copies, target)
		if copy == nil || slices.ContainsFunc(out.Copies, func(c StoredCopy) bool { return c.same(target) }) {
			continue
		}
		out.Copies = append(out.Copies, target)
		if disposed[target.Sequence] {
			continue
		}
		claim, err := snapshot.claim(*copy)
		if err != nil {
			return StageDisposal{}, err
		}
		claims = append(claims, claim)
	}
	if len(claims) != 0 {
		batch := NewBatch(LeaseBucket, []WriteKind{WriteStageDisposal}, append([]KeyOp{guard}, claims[:min(len(claims), MaxBatchOps-1)]...)...)
		return StageDisposal{Write: &batch}, nil
	}
	if len(out.Copies) != 0 {
		return out, nil
	}
	var indexes []KeyOp
	for _, entry := range read.Listing.Entries {
		if entry.Deleted {
			continue
		}
		info, err := ParseKey(entry.Key)
		if err != nil {
			return StageDisposal{}, err
		}
		if info.Generation != snapshot.generation || info.Kind != KindIndex || info.Role != snapshot.role {
			continue
		}
		index, err := DecodeIndexEntry(entry.Key, entry.Value)
		if err != nil {
			return StageDisposal{}, err
		}
		if !index.Disposed && !inactiveAdmissions[index.Admission] && !inactiveTargets[info.Sequence] {
			continue
		}
		kept := !index.Disposed && slices.ContainsFunc(snapshot.sends, func(s importSendEntry) bool {
			return s.entry.Key == index.Admission && s.send.Copy != nil && stageTargetTaken(lease, activation, snapshot, *s.send.Copy)
		})
		if !kept {
			indexes = append(indexes, DeleteOp(entry.Key, entry.Revision))
		}
	}
	if keys = append(indexes, keys...); len(keys) != 0 {
		batch := NewBatch(LeaseBucket, []WriteKind{WriteStageDisposal}, append([]KeyOp{guard}, keys[:min(len(keys), MaxBatchOps-1)]...)...)
		out.Write = &batch
	}
	return out, nil
}

// ImportSweepWatermark returns the highest missing predecessor named by surviving canonical mail.
// Missing predecessors require exact sequence reads and supply no handled or floor authority.
func ImportSweepWatermark(read ImportStageRead) (StreamPosition, error) {
	if !read.Read {
		return StreamPosition{}, ErrIncompleteEvidence
	}
	var watermark StreamPosition
	for _, c := range read.Copies {
		value := headerValue(c.Headers, native.HeaderRolePredecessor)
		if value == "" {
			continue
		}
		predecessor, err := strconv.ParseUint(value, 10, 64)
		if err != nil || predecessor > MaxCounter || predecessor >= c.Sequence {
			return StreamPosition{}, ErrIncompleteEvidence
		}
		if predecessor == 0 {
			continue
		}
		present := slices.ContainsFunc(read.Copies, func(p MailboxCopy) bool {
			return p.StreamID == c.StreamID && p.Sequence == predecessor
		})
		if present {
			continue
		}
		missing := slices.ContainsFunc(read.Sequences, func(p SequenceRead) bool {
			return p.StreamID == c.StreamID && p.Sequence == predecessor && p.Empty
		})
		if !missing || !isStreamID(c.StreamID) || watermark.StreamID != "" && watermark.StreamID != c.StreamID {
			return StreamPosition{}, ErrIncompleteEvidence
		}
		watermark.StreamID, watermark.Sequence = c.StreamID, max(watermark.Sequence, predecessor)
	}
	return watermark, nil
}

// ImportCommitOps are the operations that the commit of activation adds to its lease write: one for
// each stage that still owes the report of an unknown past. They cancel the debt in the commit's own
// batch, so the commit and the loss decision of that stage have one winner. Every other write of a
// stage raises the lease's revision, which the commit is conditioned on, so those stages are only
// checked: a role can have more of them than one batch holds.
func ImportCommitOps(lease RoleRecord, activation string, read ImportStageRead) ([]KeyOp, error) {
	snapshot, err := readImportStages(lease, read)
	if err != nil {
		return nil, err
	}
	return importCommitOps(lease, activation, read, snapshot)
}

func importCommitOps(lease RoleRecord, activation string, read ImportStageRead, snapshot importSnapshot) ([]KeyOp, error) {
	disposal, err := decideDisposal(lease, activation, read, false)
	if err != nil {
		return nil, err
	}
	if disposal.Write != nil || len(disposal.Copies) != 0 {
		return nil, fmt.Errorf("%w: unused import stages remain", ErrIncompleteEvidence)
	}
	var ops []KeyOp
	for _, s := range snapshot.sends {
		if s.send.StagedBy != activation || s.send.Decision != nil && s.send.Decision.Reason == NoticeLost {
			continue
		}
		switch stored := s.send.Copy != nil && importCopyAt(read.Copies, *s.send.Copy) != nil; {
		case !stored && !read.Proved:
			return nil, ErrCopyUnverified
		case stored:
			index, err := IndexWrite(s.entry.Key, s.send, *s.send.Copy)
			if err != nil {
				return nil, err
			}
			entry, ok := snapshot.entries[index.Ops[0].Key]
			if !ok || entry.Deleted {
				return nil, ErrIncompleteEvidence
			}
			if indexed, err := DecodeIndexEntry(entry.Key, entry.Value); err != nil || indexed.Admission != s.entry.Key || indexed.Disposed {
				return nil, ErrCopyUnverified
			}
		}
		if !s.send.StageDebt {
			continue
		}
		s.send.StageDebt = false
		value, err := EncodeAdmissionRecord(s.entry.Key, AdmissionRecord{Send: &s.send})
		if err != nil {
			return nil, err
		}
		ops = append(ops, UpdateOp(s.entry.Key, value, s.entry.Revision))
	}
	return ops, nil
}

// RestageOps requires from to be the Active lease's pending import.
// Its ops belong in the same revision-conditioned batch that replaces PendingImport.
func RestageOps(lease RoleRecord, from, to string, read ImportStageRead) ([]KeyOp, error) {
	if !isNonce(to) {
		return nil, ErrActivationMismatch
	}
	if _, err := importLeaseGuard(lease, to); err != nil {
		return nil, err
	}
	if !lease.Commits(from) {
		return nil, ErrNotCommitted
	}
	snapshot, err := readImportStages(lease, read)
	if err != nil {
		return nil, err
	}
	var ops []KeyOp
	for _, g := range snapshot.groups {
		if g.group.StagedBy != from {
			continue
		}
		g.group.StagedBy = to
		value, err := EncodeImportGroup(g.entry.Key, g.group)
		if err != nil {
			return nil, err
		}
		ops = append(ops, UpdateOp(g.entry.Key, value, g.entry.Revision))
	}
	for _, s := range snapshot.sends {
		if s.send.StagedBy != from {
			continue
		}
		s.send.StagedBy = to
		value, err := EncodeAdmissionRecord(s.entry.Key, AdmissionRecord{Send: &s.send})
		if err != nil {
			return nil, err
		}
		ops = append(ops, UpdateOp(s.entry.Key, value, s.entry.Revision))
	}
	for _, c := range snapshot.coverage {
		if c.coverage.StagedBy != from {
			continue
		}
		c.coverage.StagedBy = to
		value, err := EncodeImportCoverage(c.entry.Key, c.coverage)
		if err != nil {
			return nil, err
		}
		ops = append(ops, UpdateOp(c.entry.Key, value, c.entry.Revision))
	}
	for _, d := range snapshot.decisions {
		if d.decision.ActivationID != from {
			continue
		}
		d.decision.ActivationID = to
		value, err := EncodeMoveDecision(d.entry.Key, d.decision)
		if err != nil {
			return nil, err
		}
		ops = append(ops, UpdateOp(d.entry.Key, value, d.entry.Revision))
	}
	return ops, nil
}
