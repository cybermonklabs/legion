package cievents

import (
	"strconv"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// DispatchChecks is the one list of the check runs Dispatch writes itself, which are never CI
// evidence (dispatch://INFRA-7388/comment/a7ac99d8-aeaa-47c7-88e0-2c5df0a504f1): SelectionInput,
// the one builder of the selection's input for the results routes and the check states settler
// (and the merge bot gate, which reads the results read), leaves each out. VerdictAppID is
// DISPATCH_VERDICT_APP_ID as the server reads it; Approval is the approval check the merge window
// reads (DISPATCH_MERGE_WINDOW_APPROVAL_CHECK and DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID). The merge
// window's required checks are not checks CI proves, so this list is not how the window judges
// them.
type DispatchChecks struct {
	VerdictAppID string
	Approval     mergewindow.ApprovalCheck
}

// Written says whether r is a run Dispatch writes: the merge window's own runs, by name alone
// (mergewindow.CheckRunName, OrderCheckRunName and BotCheckRunName); legion-verdict where the
// verdict rule calls it the verdict App's own run (contracts.ReviewerVerdictDecision answers
// VerdictAppsOwnRun); and the approval check's run, keyed on both its name and its App, so a rename
// of the check changes the settings and no code. Where either approval setting is unset, no
// approval run is written; a same-name run of another App is not.
func (d DispatchChecks) Written(r cievidence.CheckRun) bool {
	switch r.Name {
	case mergewindow.CheckRunName, mergewindow.OrderCheckRunName, mergewindow.BotCheckRunName:
		return true
	}
	if contracts.ReviewerVerdictDecision(r.Name, strconv.FormatInt(r.AppID, 10), d.VerdictAppID) == contracts.VerdictAppsOwnRun {
		return true
	}
	return d.Approval.Name != "" && d.Approval.AppID > 0 && r.Name == "Legion verification" && r.AppID == d.Approval.AppID
}
