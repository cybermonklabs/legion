package model

import "github.com/sjawhar/envoy/engineevent"

const (
	EngineEventIssueStatusChanged                = engineevent.EngineEventIssueStatusChanged
	EngineEventIssueParentChanged                = engineevent.EngineEventIssueParentChanged
	EngineEventIssueLabelsChanged                = engineevent.EngineEventIssueLabelsChanged
	EngineEventIssueEligibilityChanged           = engineevent.EngineEventIssueEligibilityChanged
	EngineEventIssueApprovalChanged              = engineevent.EngineEventIssueApprovalChanged
	EngineEventIssueModeChanged                  = engineevent.EngineEventIssueModeChanged
	EngineEventIssueCloseBasis                   = engineevent.EngineEventIssueCloseBasis
	EngineEventRankCommitted                     = engineevent.EngineEventRankCommitted
	EngineEventAskAnswered                       = engineevent.EngineEventAskAnswered
	EngineEventCheckStateChanged                 = engineevent.EngineEventCheckStateChanged
	EngineEventWorkRoundOutcome                  = engineevent.EngineEventWorkRoundOutcome
	EngineEventIssueGoalOpened                   = engineevent.EngineEventIssueGoalOpened
	EngineEventIssueGoalClosed                   = engineevent.EngineEventIssueGoalClosed
	EngineEventWorkCIFailure                     = engineevent.EngineEventWorkCIFailure
	EngineEventPullRequestIndependentPassChanged = engineevent.EngineEventPullRequestIndependentPassChanged
	EngineEventReviewReadyChanged                = engineevent.EngineEventReviewReadyChanged
	EngineEventEvidenceStandingChanged           = engineevent.EngineEventEvidenceStandingChanged
	EngineEventMergeQueueEntryChanged            = engineevent.EngineEventMergeQueueEntryChanged
	EngineEventPullRequestFinalized              = engineevent.EngineEventPullRequestFinalized
	EngineEventDefectRecorded                    = engineevent.EngineEventDefectRecorded
	EngineEventDefectWithdrawn                   = engineevent.EngineEventDefectWithdrawn
	EngineEventWorkTaskTerminal                  = engineevent.EngineEventWorkTaskTerminal
	EngineEventSessionFactRecorded               = engineevent.EngineEventSessionFactRecorded
	EngineEventWorkSessionRequested              = engineevent.EngineEventWorkSessionRequested
	EngineEventWorkSessionCancelled              = engineevent.EngineEventWorkSessionCancelled
	EngineEventWorkPlanSelected                  = engineevent.EngineEventWorkPlanSelected
	EngineEventWorkReportRecorded                = engineevent.EngineEventWorkReportRecorded
	EngineEventWorkObligationOpened              = engineevent.EngineEventWorkObligationOpened
	EngineEventWorkObligationDecided             = engineevent.EngineEventWorkObligationDecided
	EngineEventWorkObligationCancelled           = engineevent.EngineEventWorkObligationCancelled
	EngineEventRequestAnswered                   = engineevent.EngineEventRequestAnswered
)
