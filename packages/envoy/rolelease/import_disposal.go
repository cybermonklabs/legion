package rolelease

import (
	"fmt"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const disposalKeys = MaxBatchOps - 2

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
// nothing that a move took. Once the copies are gone, Write deletes the exact inactive key revisions,
// the claims included: a mailbox read that did not reach a claimed copy does not show it gone.
// A debt keeps its record, its import group and its copy until its loss has been decided: the copy alone
// can say who is owed the notice, should the bucket be lost first. DeliverCopy withholds it meanwhile.
//
// A stage of the activation itself goes the same way where the old path ended the message: read.Lanes holds
// an exact end notice after the fence of the activation that stored the copy (stagedMessage.look), and no
// occurrence that stands. Its sender was told, so nobody may receive it any more, and ImportCommitOps refuses
// while the stage is left. That notice discharges a record that owed its report too. It ends as lost with
// nothing owed, so a retry gets that answer. A notice before the fence is an earlier attempt's, so the stage
// stays, and the message is mail until its deadline.
//
// A copy with a record of its own (CopyRecord) is passed over, with every key that names it: that record
// alone says when the copy goes, and only its bytes can say who is owed a notice.
//
// One answer deletes at most what one batch holds beside the lease and a recovery's pin, and first the
// index entries, which only the stage's other keys lead to, so the caller decides again on a new read
// until nothing is left to delete. It deletes each decision that a move staged and did not commit.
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
	if err := snapshot.endStages(lease, activation, read); err != nil {
		return StageDisposal{}, err
	}
	preservedAdmissions := map[string]bool{}
	var preservedCopies []StoredCopy
	if preserveEligible {
		preservedAdmissions, preservedCopies, err = importPreserved(lease, activation, read, snapshot)
		if err != nil {
			return StageDisposal{}, err
		}
	}
	disposed := snapshot.disposed
	preserved := func(target StoredCopy) bool {
		return !disposed[target.Sequence] && slices.ContainsFunc(preservedCopies, func(copy StoredCopy) bool { return copy.same(target) })
	}
	var targets []StoredCopy
	inactiveAdmissions := map[string]bool{}
	inactiveTargets := map[uint64]bool{}
	var keys, sendKeys []KeyOp
	for _, s := range snapshot.sends {
		if s.send.StageDebt && s.send.Decision == nil && s.send.StagedBy != activation && s.send.Copy != nil {
			preservedAdmissions[s.entry.Key] = true
			preservedCopies = append(preservedCopies, *s.send.Copy)
		}
	}
	for _, s := range snapshot.sends {
		if s.send.Copy != nil && snapshot.hasRecord(*s.send.Copy) {
			continue
		}
		ended := false
		if s.send.Anchor != nil {
			if ended, err = snapshot.endedWithoutCommit(read, stagedMessageOf(s.send)); err != nil {
				return StageDisposal{}, err
			}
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
		switch {
		case s.send.Decision != nil:
		case !s.send.StageDebt:
			sendKeys = append(sendKeys, DeleteOp(s.entry.Key, s.entry.Revision))
		case s.send.StagedBy == endedStage:
			op, err := dischargeStage(s.entry, s.send)
			if err != nil {
				return StageDisposal{}, err
			}
			sendKeys = append(sendKeys, op)
		}
	}
	for _, g := range snapshot.groups {
		if snapshot.hasRecord(g.group.Target) {
			continue
		}
		ended, err := snapshot.groupEnded(read, g.group)
		if err != nil {
			return StageDisposal{}, err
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
		if g.group.StagedBy == endedStage || !importGroupDebt(g.group, snapshot) {
			keys = append(keys, DeleteOp(g.entry.Key, g.entry.Revision))
		}
	}
	// A group shows its end by the fence that its target's record names, so no batch deletes the record first.
	keys = append(keys, sendKeys...)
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
		target := StoredCopy{StreamID: storedStreamID(c), Sequence: c.Sequence, StoredAt: c.StoredAt}
		if _, ok := copyProjectOf(snapshot.role, c); !ok || snapshot.hasRecord(target) {
			continue
		}
		_, wrapper, err := DecodeStoredRoleCopy(c.Body)
		if err != nil {
			return StageDisposal{}, err
		}
		if wrapper.Anchor == nil {
			continue
		}
		project, _ := copyProjectOf(snapshot.role, c)
		_, send, err := readRoleCopy(snapshot.generation, snapshot.role, project, c)
		if err != nil {
			return StageDisposal{}, err
		}
		ended, err := snapshot.endedWithoutCommit(read, stagedMessageOf(send))
		if err != nil {
			return StageDisposal{}, err
		}
		if read.Proved && !ended && !disposed[c.Sequence] {
			continue
		}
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
		batch := NewBatch(LeaseBucket, []WriteKind{WriteStageDisposal}, append([]KeyOp{guard}, claims[:min(len(claims), disposalKeys)]...)...)
		return StageDisposal{Write: &batch}, nil
	}
	if len(out.Copies) != 0 {
		return out, nil
	}
	recorded := map[uint64]bool{}
	for at := range snapshot.recorded {
		recorded[at.Sequence] = true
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
		if info.Generation != snapshot.generation || info.Kind != KindIndex || info.Role != snapshot.role || recorded[info.Sequence] {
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
		batch := NewBatch(LeaseBucket, []WriteKind{WriteStageDisposal}, append([]KeyOp{guard}, keys[:min(len(keys), disposalKeys)]...)...)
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
