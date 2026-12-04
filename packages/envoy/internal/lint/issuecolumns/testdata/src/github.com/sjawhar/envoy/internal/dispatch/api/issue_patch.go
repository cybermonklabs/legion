// Package api holds the PATCH's write core, which the Legion status guard judges, and the writers
// of an issue's status, labels or parent beside it.
package api

type server struct{}

// writeIssue checks its plan, then writes the status.
func (s *server) writeIssue(status string) error {
	if _, err := s.refuseIssueWritePlan("writer", "plan"); err != nil { // allowed: the judged writer calls the plan's check
		return err
	}
	set := func(column string, value any) {}
	set("status", status) // allowed: the judged writer's write, which issuecolumns.Writers names
	return nil
}
