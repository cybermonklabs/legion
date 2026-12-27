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

func (s importSnapshot) undecided(activation string) error {
	decided := make(map[string]bool, len(s.decisions))
	for _, d := range s.decisions {
		decided[d.entry.Key] = d.decision.ActivationID == activation
	}
	for _, action := range s.open {
		info, err := keyOf(KindAdmission, action.Key)
		if err != nil {
			return err
		}
		key, err := FormatKey(KeyInfo{Kind: KindMoveDecision, Generation: s.generation, Role: s.role, IDHash: info.IDHash})
		if err != nil {
			return err
		}
		if !decided[key] {
			return fmt.Errorf("%w: activation %s staged no decision of the open action %s", ErrIncompleteEvidence, activation, action.Key)
		}
	}
	return nil
}

func (s importSnapshot) owed(activation string) (*StagedDecision, error) {
	for _, d := range s.decisions {
		if d.decision.ActivationID != activation {
			continue
		}
		info, err := keyOf(KindMoveDecision, d.entry.Key)
		if err != nil {
			return nil, err
		}
		key, err := FormatKey(KeyInfo{Kind: KindAdmission, Generation: s.generation, IDHash: info.IDHash})
		if err != nil {
			return nil, err
		}
		action, ok := s.entries[key]
		if !ok || action.Deleted {
			return nil, fmt.Errorf("%w: the listing holds the decision %s and no record of its action", ErrIncompleteEvidence, d.entry.Key)
		}
		return &StagedDecision{Stage: d.entry, Action: action}, nil
	}
	return nil, nil
}
