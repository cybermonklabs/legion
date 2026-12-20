package cievents

import "github.com/sjawhar/envoy/internal/contracts"

// MergeOrderCheck is the check run the merge window posts in its order step, which a ruleset can
// require in place of contracts.MergeWindowCheck (mergewindow.OrderCheckRunName, which a test holds
// equal to it).
const MergeOrderCheck = "Legion merge order"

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
// alone, by any App (contracts.MergeWindowCheck, MergeOrderCheck, contracts.MergeBotCheck);
// legion-verdict (contracts.LegionVerdictCheck) by verdictApp (DISPATCH_VERDICT_APP_ID); and the
// verification writer's check, verificationCheck (`Legion verification` in production), by
// verificationApp. An App id of 0 or an empty name leaves that entry out.
func NewDispatchChecks(verdictApp int64, verificationCheck string, verificationApp int64) DispatchChecks {
	checks := DispatchChecks{{Name: contracts.MergeWindowCheck}, {Name: MergeOrderCheck}, {Name: contracts.MergeBotCheck}}
	for _, check := range []DispatchCheck{
		{Name: contracts.LegionVerdictCheck, AppID: verdictApp},
		{Name: verificationCheck, AppID: verificationApp},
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
