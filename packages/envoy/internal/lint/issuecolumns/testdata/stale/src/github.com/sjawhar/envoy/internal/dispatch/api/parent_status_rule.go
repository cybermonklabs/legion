package api

import "errors"

var refused bool

// refuseIssueWritePlan answers another check before the Legion status guard, which can answer first.
func (s *server) refuseIssueWritePlan(writer, plan string) error {
	if refused { // want `^issuecolumns: internal/dispatch/api/parent_status_rule\.go: the first statement of refuseIssueWritePlan is not R26's guard, if err := refuseLegionStatusWrite\(\.\.\.\); err != nil \{ return \.\.\., err \}, so R26 does not judge first each write that refuseIssueWritePlan judges`
		return errors.New("refused")
	}
	if err := refuseLegionStatusWrite(writer, plan); err != nil {
		return err
	}
	return nil
}

func refuseLegionStatusWrite(writer, plan string) error { return nil }
