package cievents

import (
	"strconv"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type DispatchChecks struct {
	VerdictAppID string
	Approval     mergewindow.ApprovalCheck
}

func (d DispatchChecks) Written(r cievidence.CheckRun) bool {
	if mergewindow.IsMergeOutputCheck(r.Name) {
		return true
	}
	if contracts.ReviewerVerdictDecision(r.Name, strconv.FormatInt(r.AppID, 10), d.VerdictAppID) == contracts.VerdictAppsOwnRun {
		return true
	}
	return d.Approval.Name != "" && d.Approval.AppID > 0 && r.Name == d.Approval.Name && r.AppID == d.Approval.AppID
}
