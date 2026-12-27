package rolelease

import "fmt"

// StagedDecision is one stage of a move's decision that its committed lease still owes: the stage's
// entry, and the entry of the action's admission record that the decision is of.
type StagedDecision struct {
	Stage  Entry
	Action Entry
}

type moveDecisionEntry struct {
	entry    Entry
	decision MoveDecision
}

func openLegacyAction(record AdmissionRecord) bool {
	switch {
	case record.Send != nil:
		return openAction(*record.Send)
	case record.Control != nil:
		return record.Control.ClosedBy == "" && (record.Control.State == ControlAdmitted || record.Control.State == ControlDispatched || record.Control.State == ControlStarted)
	}
	return false
}

func (s importSnapshot) actionOf(d moveDecisionEntry) (Entry, *AdmissionRecord, error) {
	info, err := keyOf(KindMoveDecision, d.entry.Key)
	if err != nil {
		return Entry{}, nil, err
	}
	key, err := FormatKey(KeyInfo{Kind: KindAdmission, Generation: s.generation, IDHash: info.IDHash})
	if err != nil {
		return Entry{}, nil, err
	}
	action, ok := s.entries[key]
	if !ok || action.Deleted {
		return Entry{}, nil, nil
	}
	record, err := DecodeAdmissionRecord(action.Key, action.Value)
	return action, &record, err
}

func (s importSnapshot) undecided(activation string) error {
	decided := make(map[string]bool, len(s.decisions))
	for _, d := range s.decisions {
		if d.decision.ActivationID != activation {
			continue
		}
		action, record, err := s.actionOf(d)
		switch {
		case err != nil:
			return err
		case record == nil:
			return fmt.Errorf("%w: the listing holds the decision %s and no record of its action", ErrIncompleteEvidence, d.entry.Key)
		}
		if err := checkDecisionOf(*record, d.decision); err != nil {
			return fmt.Errorf("%w: the stage %s can never be applied: %w", ErrIncompleteEvidence, d.entry.Key, err)
		}
		decided[action.Key] = true
	}
	for _, action := range s.open {
		if !decided[action.Key] {
			return fmt.Errorf("%w: activation %s staged no decision of the open action %s", ErrIncompleteEvidence, activation, action.Key)
		}
	}
	return nil
}

// owed names no Action where the purge took the action's record, also where a canonical send of the
// same id has the key since: the commit ended the role's legacy admissions, so the stage has nothing
// left to apply to.
func (s importSnapshot) owed(activation string) (*StagedDecision, error) {
	for _, d := range s.decisions {
		if d.decision.ActivationID != activation {
			continue
		}
		action, record, err := s.actionOf(d)
		if err != nil {
			return nil, err
		}
		if record == nil || record.Send != nil && record.Send.Action == nil {
			action = Entry{}
		}
		return &StagedDecision{Stage: d.entry, Action: action}, nil
	}
	return nil, nil
}
