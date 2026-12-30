package rolelease

import (
	"cmp"
	"fmt"
	"slices"
)

func (g ImportGroup) anchor() ImportAnchor {
	first := slices.MinFunc(g.Occurrences, func(a, b ImportOccurrence) int {
		return cmp.Or(a.StoredAt.Compare(b.StoredAt), cmp.Compare(a.Sequence, b.Sequence))
	})
	return ImportAnchor{StreamID: first.StreamID, Sequence: first.Sequence, StoredAt: first.StoredAt}
}

// stagedMessage is the message that a staged copy was made from, as a scan and its end notices name it: by its
// event, or by the occurrence that the copy's anchor names.
type stagedMessage struct {
	role   string
	anchor ImportAnchor
	event  importedMessage
}

func stagedMessageOf(send SendRecord) stagedMessage {
	event, _ := messageOf(send)
	return stagedMessage{role: send.Role, anchor: *send.Anchor, event: event}
}

func (m stagedMessage) is(e ImportEvidence) bool {
	if e.Role != m.role || len(e.Occurrences) == 0 {
		return false
	}
	f := e.Occurrences[0].Fields
	same := m.event.eventID != "" && e.EventID == m.event.eventID && f.Source == m.event.source && f.SourceEventID == m.event.sourceEventID
	return same || candidateAnchor(e, &m.anchor)
}

// oldPathLook is what the old path shows of a staged copy's message: the occurrences that it did not end, and
// the place of the last exact end notice after the copy's fence, or 0.
type oldPathLook struct {
	standing []ImportedOccurrence
	ended    uint64
}

// look goes by the fence that the copy's anchor names, by the notification stream's order and by no clock,
// and never by the attempts that a scan or an import group names. One notice after the fence told the sender,
// whatever became of another attempt. One before it belongs to an earlier attempt, also where that attempt
// sets the copy's deadline, and the later one can be gone with nothing that names it.
func (m stagedMessage) look(history StreamHistory, reads ...[]ImportCandidate) (oldPathLook, error) {
	var out oldPathLook
	for _, c := range slices.Concat(reads...) {
		if !m.is(c.Evidence) {
			continue
		}
		for _, o := range c.Evidence.Occurrences {
			switch {
			case o.Kind != OccurrenceForward && !o.EndRead, o.Left == ImportEnded && o.EndSequence == 0:
				return oldPathLook{}, fmt.Errorf("%w: nobody read whether the old path ended the occurrence at %d", ErrIncompleteEvidence, o.Sequence)
			case o.Left == ImportWithdrawn:
			case o.Left == "":
				out.standing = append(out.standing, o)
			default:
				after, err := m.after(history, o, o.EndSequence)
				if err != nil {
					return oldPathLook{}, err
				}
				if after {
					out.ended = max(out.ended, o.EndSequence)
				}
			}
		}
	}
	return out, nil
}

func (m stagedMessage) after(history StreamHistory, o ImportedOccurrence, place uint64) (bool, error) {
	if o.StreamID != history.StreamID {
		return false, fmt.Errorf("%w: the occurrence at %d is of stream %s, and the history of %q", ErrIncompleteEvidence, o.Sequence, o.StreamID, history.StreamID)
	}
	return history.After(m.anchor.Fence, place)
}

// kept returns the occurrence by which the old path has the message of a role that keeps no lease, or nil:
// one that still waits, or that was handed over after the copy's fence. An occurrence of which nobody read
// that is ErrIncompleteEvidence.
func (m stagedMessage) kept(history StreamHistory, look oldPathLook) (*ImportedOccurrence, error) {
	for _, o := range look.standing {
		if !o.DeliveryRead || o.StreamID != history.StreamID {
			return nil, fmt.Errorf("%w: nobody read on the stream %q whether the occurrence at %d still waits", ErrIncompleteEvidence, history.StreamID, o.Sequence)
		}
		if o.DeliverySequence == 0 {
			return &o, nil
		}
		after, err := m.after(history, o, o.DeliverySequence)
		if err != nil {
			return nil, err
		}
		if after {
			return &o, nil
		}
	}
	return nil, nil
}

// endedWithoutCommit reports whether the old path ended the message of an activation's own stage: its look
// holds an end notice, no commit mark lies after that, and no occurrence stands. A standing one keeps the
// stage, since the activation imports it, while in a role that keeps no lease the old path has it (kept).
func (s importSnapshot) endedWithoutCommit(read ImportStageRead, m stagedMessage) (bool, error) {
	look, err := m.look(read.History, read.Lanes)
	if err != nil || look.ended == 0 || len(look.standing) != 0 || !read.Proved {
		return look.ended != 0 && len(look.standing) == 0, err
	}
	if err := read.Fence.check(s.role); err != nil {
		return false, err
	}
	return !slices.ContainsFunc(read.Fence.Messages, func(t StoredTurn) bool { return t.Kind == TurnCommit && t.Sequence > look.ended }), nil
}

// groupEnded goes by the fence that the group's target names, in its record or in the copy itself. A group
// whose target neither holds shows no end.
func (s importSnapshot) groupEnded(read ImportStageRead, group ImportGroup) (bool, error) {
	m := stagedMessage{
		role: s.role, anchor: group.anchor(),
		event: importedMessage{eventID: group.EventID, source: group.Source, sourceEventID: group.SourceEventID},
	}
	for _, held := range s.sends {
		if original := held.send.OriginalCopy(); original != nil && original.same(group.Target) && held.send.Anchor != nil {
			m.anchor.Fence = held.send.Anchor.Fence
			return s.endedWithoutCommit(read, m)
		}
	}
	copy := importCopyAt(read.Copies, group.Target)
	if copy == nil || s.hasRecord(group.Target) {
		return false, nil
	}
	_, wrapper, err := DecodeStoredRoleCopy(copy.Body)
	if err != nil || wrapper.Anchor == nil {
		return false, err
	}
	m.anchor.Fence = wrapper.Anchor.Fence
	return s.endedWithoutCommit(read, m)
}

const endedStage = "ended"

func (s importSnapshot) endStages(lease RoleRecord, activation string, read ImportStageRead) error {
	if lease.Commits(activation) {
		return nil
	}
	for i, held := range s.sends {
		if held.send.StagedBy != activation || held.send.Anchor == nil {
			continue
		}
		if ended, err := s.endedWithoutCommit(read, stagedMessageOf(held.send)); err != nil {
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
