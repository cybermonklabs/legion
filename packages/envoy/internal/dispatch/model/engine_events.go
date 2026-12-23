package model

import "github.com/sjawhar/envoy/internal/contracts"

const (
	EngineEventIssueStatusChanged                = contracts.EngineEventIssueStatusChanged
	EngineEventIssueParentChanged                = contracts.EngineEventIssueParentChanged
	EngineEventIssueLabelsChanged                = contracts.EngineEventIssueLabelsChanged
	EngineEventIssueEligibilityChanged           = contracts.EngineEventIssueEligibilityChanged
	EngineEventIssueApprovalChanged              = contracts.EngineEventIssueApprovalChanged
	EngineEventIssueModeChanged                  = contracts.EngineEventIssueModeChanged
	EngineEventIssueCloseBasis                   = contracts.EngineEventIssueCloseBasis
	EngineEventRankCommitted                     = contracts.EngineEventRankCommitted
	EngineEventAskAnswered                       = contracts.EngineEventAskAnswered
	EngineEventCheckStateChanged                 = contracts.EngineEventCheckStateChanged
	EngineEventWorkRoundOutcome                  = contracts.EngineEventWorkRoundOutcome
	EngineEventIssueGoalOpened                   = contracts.EngineEventIssueGoalOpened
	EngineEventIssueGoalClosed                   = contracts.EngineEventIssueGoalClosed
	EngineEventWorkCIFailure                     = contracts.EngineEventWorkCIFailure
	EngineEventPullRequestIndependentPassChanged = contracts.EngineEventPullRequestIndependentPassChanged
	EngineEventReviewReadyChanged                = contracts.EngineEventReviewReadyChanged
	EngineEventEvidenceStandingChanged           = contracts.EngineEventEvidenceStandingChanged
	EngineEventMergeQueueEntryChanged            = contracts.EngineEventMergeQueueEntryChanged
	EngineEventPullRequestFinalized              = contracts.EngineEventPullRequestFinalized
	EngineEventDefectRecorded                    = contracts.EngineEventDefectRecorded
	EngineEventDefectWithdrawn                   = contracts.EngineEventDefectWithdrawn
	EngineEventWorkTaskTerminal                  = contracts.EngineEventWorkTaskTerminal
	EngineEventSessionFactRecorded               = contracts.EngineEventSessionFactRecorded
	EngineEventWorkSessionRequested              = contracts.EngineEventWorkSessionRequested
	EngineEventWorkSessionCancelled              = contracts.EngineEventWorkSessionCancelled
	EngineEventWorkPlanSelected                  = contracts.EngineEventWorkPlanSelected
	EngineEventWorkReportRecorded                = contracts.EngineEventWorkReportRecorded
	EngineEventWorkObligationOpened              = contracts.EngineEventWorkObligationOpened
	EngineEventWorkObligationDecided             = contracts.EngineEventWorkObligationDecided
	EngineEventWorkObligationCancelled           = contracts.EngineEventWorkObligationCancelled
	EngineEventRequestAnswered                   = contracts.EngineEventRequestAnswered
)
