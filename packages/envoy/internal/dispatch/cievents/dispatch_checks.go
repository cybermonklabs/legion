package cievents

import (
	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// DispatchChecks holds what the selection needs beyond checknames.DispatchWritten, the one list of
// the checks Dispatch's or Legion's own processes post, to know the check runs Dispatch writes
// itself, which are never CI evidence, since such a run reports what Dispatch decided and not what
// CI ran: SelectionInput, the one builder of the selection's input for the results routes and the
// check states settler (and the merge bot gate, which reads the results read) in event serving,
// leaves each out (Written). Legacy serving selects from the listener's record and reads none of
// this. Approval is the approval check the merge window reads
// (DISPATCH_MERGE_WINDOW_APPROVAL_CHECK and DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID). The merge
// window's required checks are not checks CI proves, so this is not how the window judges them.
type DispatchChecks struct {
	Approval mergewindow.ApprovalCheck
}

// Written says whether r is a run Dispatch writes: a run of a name that Dispatch's or Legion's own
// processes post (checknames.DispatchWritten), whichever App posted it, as document validation and
// the CI checks map refuse such a name as a check's proof (spec R32); and the approval check's run,
// keyed on both its name and its App, so a rename of the check changes the settings and no code.
// Where either approval setting is unset, no approval run is written by that rule; a same-name run
// of another App is not.
func (d DispatchChecks) Written(r cievidence.CheckRun) bool {
	if checknames.DispatchWritten(r.Name) {
		return true
	}
	return d.Approval.Name != "" && d.Approval.AppID > 0 && r.Name == d.Approval.Name && r.AppID == d.Approval.AppID
}
