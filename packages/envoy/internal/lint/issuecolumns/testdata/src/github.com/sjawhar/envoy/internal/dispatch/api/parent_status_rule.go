package api

import "errors"

type conflict struct{}

// refuseIssueWritePlan opens with the Legion status guard, its refusal returned.
func (s *server) refuseIssueWritePlan(writer, plan string) (*conflict, error) {
	if err := refuseLegionStatusWrite(writer, plan); err != nil { // allowed: the Legion status guard is the check's first statement
		return nil, err
	}
	return nil, nil
}

// refuseLegionStatusWrite is the Legion status guard.
func refuseLegionStatusWrite(writer, plan string) error {
	if writer == "" {
		return errors.New("refused")
	}
	return nil
}
