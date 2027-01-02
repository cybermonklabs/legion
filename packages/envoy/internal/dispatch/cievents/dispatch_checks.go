package cievents

import (
	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
)

// DispatchChecks knows the check runs Dispatch writes itself, which are never CI evidence, since
// such a run reports what Dispatch decided and not what CI ran: SelectionInput, the one builder of
// the selection's input for the results routes and the check states settler (and the merge bot
// gate, which reads the results read) in event serving, leaves each out (Written). Legacy serving
// selects from the listener's record and reads none of this. The merge window's required checks
// are not checks CI proves, so this is not how the window judges them.
type DispatchChecks struct{}

// Written says whether r is a run Dispatch writes: a run of a name that Dispatch's or Legion's own
// processes post (checknames.DispatchWritten), whichever App posted it, as document validation and
// the CI checks map refuse such a name as a check's proof (spec R32).
func (d DispatchChecks) Written(r cievidence.CheckRun) bool {
	return checknames.DispatchWritten(r.Name)
}
