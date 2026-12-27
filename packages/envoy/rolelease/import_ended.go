package rolelease

import (
	"cmp"
	"slices"
)

func (g ImportGroup) anchor() ImportAnchor {
	first := slices.MinFunc(g.Occurrences, func(a, b ImportOccurrence) int {
		return cmp.Or(a.StoredAt.Compare(b.StoredAt), cmp.Compare(a.Sequence, b.Sequence))
	})
	return ImportAnchor{StreamID: first.StreamID, Sequence: first.Sequence, StoredAt: first.StoredAt}
}

func (g ImportGroup) names(role string, anchor ImportAnchor, target *StoredCopy) bool {
	return g.Role == role && (target != nil && g.Target.same(*target) || namesAnchor(g.Occurrences, anchor))
}

func namesAnchor(occurrences []ImportOccurrence, anchor ImportAnchor) bool {
	return slices.ContainsFunc(occurrences, func(o ImportOccurrence) bool { return occurrenceAnchor(o, anchor) })
}

type messageAttempts struct {
	role   string
	anchor ImportAnchor
	target *StoredCopy
	lanes  []ImportCandidate
	groups []ImportGroup
	ended  []ImportOccurrence
}

func (m messageAttempts) allEnded() (bool, uint64, error) {
	var attempts []ImportOccurrence
	ended := slices.Clone(m.ended)
	var last uint64
	for _, candidate := range m.lanes {
		if candidate.Evidence.Role != m.role || !candidateAnchor(candidate.Evidence, &m.anchor) {
			continue
		}
		for _, o := range candidate.Evidence.Occurrences {
			switch {
			case o.Kind != OccurrenceForward && !o.EndRead, o.Left == ImportEnded && o.EndSequence == 0:
				return false, 0, ErrIncompleteEvidence
			case o.Left == "":
				return false, 0, nil
			case o.Left == ImportEnded:
				ended, last = append(ended, o.ImportOccurrence), max(last, o.EndSequence)
			}
			attempts = append(attempts, o.ImportOccurrence)
		}
	}
	if len(ended) == 0 {
		return false, 0, nil
	}
	for _, group := range m.groups {
		if group.names(m.role, m.anchor, m.target) {
			attempts = append(attempts, group.Occurrences...)
		}
	}
	return namesAnchor(attempts, m.anchor) &&
		slices.ContainsFunc(attempts, func(o ImportOccurrence) bool { return hasImportOccurrence(ended, o) }) &&
		!slices.ContainsFunc(attempts, func(o ImportOccurrence) bool {
			return o.Kind != OccurrenceForward && !hasImportOccurrence(ended, o)
		}), last, nil
}

func (s importSnapshot) endedWithoutCommit(read ImportStageRead, anchor *ImportAnchor, target *StoredCopy) (bool, error) {
	if anchor == nil {
		return false, nil
	}
	ended, last, err := messageAttempts{role: s.role, anchor: *anchor, target: target, lanes: read.Lanes, groups: s.named}.allEnded()
	if err != nil || !ended || !read.Proved {
		return ended, err
	}
	if err := read.Fence.check(s.role); err != nil {
		return false, err
	}
	return !slices.ContainsFunc(read.Fence.Messages, func(m StoredTurn) bool { return m.Kind == TurnCommit && m.Sequence > last }), nil
}

func (s importSnapshot) groupEnded(read ImportStageRead, group ImportGroup) (bool, error) {
	anchor := group.anchor()
	return s.endedWithoutCommit(read, &anchor, &group.Target)
}

const endedStage = "ended"

func (s importSnapshot) endStages(lease RoleRecord, activation string, read ImportStageRead) error {
	if lease.Commits(activation) {
		return nil
	}
	for i, held := range s.sends {
		if held.send.StagedBy != activation {
			continue
		}
		if ended, err := s.endedWithoutCommit(read, held.send.Anchor, held.send.OriginalCopy()); err != nil {
			return err
		} else if ended {
			s.sends[i].send.StagedBy = endedStage
		}
	}
	for i, held := range s.groups {
		if held.group.StagedBy != activation {
			continue
		}
		if ended, err := s.groupEnded(read, held.group); err != nil {
			return err
		} else if ended {
			s.groups[i].group.StagedBy = endedStage
		}
	}
	return nil
}

func dischargeStage(entry Entry, send SendRecord) (KeyOp, error) {
	send.StagedBy, send.Original, send.Copy, send.MarkerOnly = "", send.OriginalCopy(), nil, false
	send.endLost(LossRecovery)
	send.Decision.Owed = false
	value, err := EncodeAdmissionRecord(entry.Key, AdmissionRecord{Send: &send})
	return UpdateOp(entry.Key, value, entry.Revision), err
}
