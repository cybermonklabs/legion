package rolelease

func importEndedWithoutCommit(lease RoleRecord, read ImportStageRead, anchor *ImportAnchor) (bool, error) {
	if !read.Proved || anchor == nil {
		return false, nil
	}
	for _, candidate := range read.Lanes {
		if candidate.Evidence.Role != lease.Lease.Role || !candidateAnchor(candidate.Evidence, anchor) {
			continue
		}
		var endSequence uint64
		for _, occurrence := range candidate.Evidence.Occurrences {
			if occurrence.Kind != OccurrenceForward && !occurrence.EndRead {
				return false, ErrIncompleteEvidence
			}
			if occurrence.Left == "" {
				return false, nil
			}
			if occurrence.Left == ImportEnded && occurrenceAnchor(occurrence.ImportOccurrence, *anchor) {
				if occurrence.EndSequence == 0 {
					return false, ErrIncompleteEvidence
				}
				endSequence = occurrence.EndSequence
			}
		}
		if endSequence == 0 {
			return false, nil
		}
		if err := read.Fence.check(candidate.Evidence.Role); err != nil {
			return false, err
		}
		for _, message := range read.Fence.Messages {
			if message.Kind == TurnCommit && message.Sequence > endSequence {
				return false, nil
			}
		}
		return true, nil
	}
	return false, nil
}
