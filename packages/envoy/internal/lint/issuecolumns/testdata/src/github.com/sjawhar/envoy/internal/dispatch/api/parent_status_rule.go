package api

import "errors"

type conflict struct{}

// refuseIssueWritePlan opens with R26's guard, its refusal returned.
func (s *server) refuseIssueWritePlan(writer, plan string) (*conflict, error) {
	if err := refuseLegionStatusWrite(writer, plan); err != nil { // allowed: R26's guard is the check's first statement
		return nil, err
	}
	return nil, nil
}

// refuseLegionStatusWrite is R26's guard.
func refuseLegionStatusWrite(writer, plan string) error {
	if writer == "" {
		return errors.New("refused")
	}
	return nil
}
