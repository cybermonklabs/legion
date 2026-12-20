package cievents

import (
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// DispatchCheck is one check run Dispatch writes on a head itself: its name, compared exactly as
// GitHub names a check run, and the App that posts it, where 0 is any App.
type DispatchCheck struct {
	Name  string
	AppID int64
}

// DispatchChecks is the check runs Dispatch writes itself, which are never CI evidence
// (dispatch://INFRA-7388/comment/a7ac99d8-aeaa-47c7-88e0-2c5df0a504f1): SelectionInput, the one
// builder of the selection's input for the results routes, the check states settler and the merge
// bot gate, leaves each out, and a name whose only runs at a head are such runs reads absent, saying
// so (cichecks.Head.DispatchWrote). The merge window's required checks are not checks CI proves, so
// this list is not how the window judges them.
type DispatchChecks []DispatchCheck

// NewDispatchChecks is the DispatchChecks of a deployment: the merge window's own runs by name
// alone, by any App (mergewindow.CheckRunName, OrderCheckRunName and BotCheckRunName);
// legion-verdict (contracts.LegionVerdictCheck) by verdictApp (DISPATCH_VERDICT_APP_ID); and the
// approval check the verification writer posts, approval, keyed on both its name
// (DISPATCH_MERGE_WINDOW_APPROVAL_CHECK, `Legion verification` today) and its App
// (DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID), so a rename of the check changes the settings and no
// code. A verdictApp of 0 leaves legion-verdict out of the list, and an approval check with either
// part unset leaves it out too.
func NewDispatchChecks(verdictApp int64, approval mergewindow.ApprovalCheck) DispatchChecks {
	checks := DispatchChecks{{Name: mergewindow.CheckRunName}, {Name: mergewindow.OrderCheckRunName}, {Name: mergewindow.BotCheckRunName}}
	for _, check := range []DispatchCheck{
		{Name: contracts.LegionVerdictCheck, AppID: verdictApp},
		{Name: approval.Name, AppID: approval.AppID},
	} {
		if check.Name != "" && check.AppID > 0 {
			checks = append(checks, check)
		}
	}
	return checks
}

// Holds says whether a run named name by the App appID is one Dispatch writes.
func (d DispatchChecks) Holds(name string, appID int64) bool {
	for _, check := range d {
		if check.Name == name && (check.AppID == 0 || check.AppID == appID) {
			return true
		}
	}
	return false
}
