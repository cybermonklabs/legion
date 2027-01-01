package cievents

import (
	"strconv"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
)

// DispatchChecks is the one list of the check runs Dispatch writes itself, which are never CI
// evidence, since such a run reports what Dispatch decided and not what CI ran: SelectionInput, the
// one builder of the selection's input for the results routes and the check states settler (and
// the merge bot gate, which reads the results read), leaves each out. VerdictAppID is
// DISPATCH_VERDICT_APP_ID as the server reads it. The merge window's required checks are not
// checks CI proves, so this list is not how the window judges them.
type DispatchChecks struct {
	VerdictAppID string
}

// Written says whether r is a run Dispatch writes: the merge window's and the merge bot's own runs,
// by name alone (mergewindow.IsMergeOutputCheck), and legion-verdict where the verdict rule calls it
// the verdict App's own run (contracts.ReviewerVerdictDecision answers VerdictAppsOwnRun).
func (d DispatchChecks) Written(r cievidence.CheckRun) bool {
	if mergewindow.IsMergeOutputCheck(r.Name) {
		return true
	}
	return contracts.ReviewerVerdictDecision(r.Name, strconv.FormatInt(r.AppID, 10), d.VerdictAppID) == contracts.VerdictAppsOwnRun
}
