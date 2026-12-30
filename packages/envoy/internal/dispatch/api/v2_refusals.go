package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var (
	issueClosedRefusal           = apicode.Refusal{Condition: apicode.OwnerIssueClosed, Code: apicode.IssueClosed}
	postDeletedRefusal           = apicode.Refusal{Condition: apicode.PostWithdrawn, Code: apicode.PostDeleted}
	valuePastBoundRefusal        = apicode.Refusal{Condition: apicode.ValuePastBound, Code: apicode.CapExceeded}
	artifactNotDocumentRefusal   = apicode.Refusal{Condition: apicode.ArtifactNotDocument, Code: apicode.NotDocument}
	sessionIDMalformedRefusal    = apicode.Refusal{Condition: apicode.SessionIDMalformed, Code: apicode.InvalidSessionID}
	anchorInvalidRefusal         = apicode.Refusal{Condition: apicode.AnchorInvalid, Code: apicode.InvalidAnchor}
	envoyUnreachableRefusal      = apicode.Refusal{Condition: apicode.EnvoyUnreachable, Code: apicode.EnvoyUnavailable}
	envoyRefillingRefusal        = apicode.Refusal{Condition: apicode.EnvoyListRefilling, Code: apicode.EnvoyRefilling}
	actingSessionMismatchRefusal = apicode.Refusal{Condition: apicode.ActingSessionMismatch, Code: apicode.ActorSessionMismatch}
	assigneeNotSignedInRefusal   = apicode.Refusal{Condition: apicode.AssigneeNotSignedIn, Code: apicode.AssigneeNotAllowed}
	gitHubReadFailedRefusal      = apicode.Refusal{Condition: apicode.GitHubReadFailed, Code: apicode.GitHubUnreadable}
	refPrefixAmbiguousRefusal    = apicode.Refusal{Condition: apicode.RefPrefixAmbiguous, Code: apicode.IDAmbiguous}
	referenceInvalidRefusal      = apicode.Refusal{Condition: apicode.ReferenceQueryInvalid, Code: apicode.InvalidReference}
	issueStatusInvalidRefusal    = apicode.Refusal{Condition: apicode.IssueStatusInvalid, Code: apicode.InvalidStatus}
	rankInvalidRefusal           = apicode.Refusal{Condition: apicode.RankInvalid, Code: apicode.RankInput}
	reasonMissingRefusal         = apicode.Refusal{Condition: apicode.ReasonMissing, Code: apicode.ReasonRequired}
	queryProjectMalformedRefusal = apicode.Refusal{Condition: apicode.QueryProjectMalformed, Code: apicode.InvalidProject}
	documentDeletedRefusal       = apicode.Refusal{Condition: apicode.DocumentDeleted, Code: apicode.ArtifactDeleted}
	earlierPageRefusedRefusal    = apicode.Refusal{Condition: apicode.EarlierPageWrite, Code: apicode.EarlierPageRefused}
	deletedSinceReadRefusal      = apicode.Refusal{Condition: apicode.DeletedSinceRead, Code: apicode.DocumentDeletedSinceRead}
)

func envoyListenerRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, envoyUnreachableRefusal, envoyRefillingRefusal)
}

func unsubscribeRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return envoyListenerRefusals(append(more,
		apicode.Refusal{Condition: apicode.UnsubscribeFromEarlierPage, Code: apicode.EarlierPageRefused},
		apicode.Refusal{Condition: apicode.TopicNotRemovable, Code: apicode.NotRemovable},
		apicode.Refusal{Condition: apicode.SessionNotSubscribed, Code: apicode.SubscriberNotFound},
	)...)
}

var (
	documentOfIssueRefusal        = apicode.Refusal{Condition: apicode.DocumentOfIssue, Code: apicode.ArtifactLinked}
	documentOfConversationRefusal = apicode.Refusal{Condition: apicode.DocumentOfConversation, Code: apicode.ArtifactAgentOwned}
)

func projectDocumentRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, documentMissingRefusal, documentOfIssueRefusal, documentOfConversationRefusal)
}

var (
	documentServiceDownRefusal   = apicode.Refusal{Condition: apicode.DocumentServiceDown, Code: apicode.DocServiceUnavailable}
	documentUnloadableRefusal    = apicode.Refusal{Condition: apicode.DocumentHistoryUnloadable, Code: apicode.DocumentUnloadable}
	documentNewerContentRefusal  = apicode.Refusal{Condition: apicode.DocumentNewerContent, Code: apicode.DocNewerContent}
	documentOutsideSchemaRefusal = apicode.Refusal{Condition: apicode.DocumentOutsideSchema, Code: apicode.DocSchema}
)

func documentRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, documentServiceDownRefusal, documentUnloadableRefusal, documentNewerContentRefusal, documentOutsideSchemaRefusal)
}

var (
	retiredDocumentWrittenRefusal  = apicode.Refusal{Condition: apicode.RetiredDocumentWritten, Code: apicode.DocumentRetired}
	retiredDecisionsWrittenRefusal = apicode.Refusal{Condition: apicode.RetiredDecisionsDocumentWritten, Code: apicode.DecisionsAreNodes}
)

func retiredWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, retiredDocumentWrittenRefusal, retiredDecisionsWrittenRefusal)
}

func documentWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return documentRefusals(retiredWriteRefusals(more...)...)
}

func planDocumentWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more,
		apicode.Refusal{Condition: apicode.PlanDocumentWriterNotHolder, Code: apicode.RunReportForbidden},
		apicode.Refusal{Condition: apicode.PlanDocumentGrantStale, Code: apicode.RunReportConflict},
		apicode.Refusal{Condition: apicode.PlanHolderIssueLocked, Code: apicode.StateStale},
		apicode.Refusal{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope},
	)
}

var (
	markdownRefusedRefusal       = apicode.Refusal{Condition: apicode.MarkdownRefused, Code: apicode.InvalidMarkdown}
	askBlockRefusedRefusal       = apicode.Refusal{Condition: apicode.AskBlockRefused, Code: apicode.InvalidAskBlock}
	answeredAskKeptRefusal       = apicode.Refusal{Condition: apicode.AnsweredAskBlockDropped, Code: apicode.AnsweredAskKept}
	ciCheckRuleBrokenRefusal     = apicode.Refusal{Condition: apicode.CICheckRuleBroken, Code: apicode.InvalidCICheck}
	checkBranchesInvalidRefusal  = apicode.Refusal{Condition: apicode.CheckBranchesInvalid, Code: apicode.InvalidCheckBranches}
	documentPastSizeBoundRefusal = apicode.Refusal{Condition: apicode.DocumentPastSizeBound, Code: apicode.CapExceededTooLarge}
	targetMissingRefusal         = apicode.Refusal{Condition: apicode.TargetMissing, Code: apicode.TargetNotFound}
	quoteAmbiguousRefusal        = apicode.Refusal{Condition: apicode.QuoteAmbiguous, Code: apicode.TargetAmbiguous}
	anchorDocumentMissingRefusal = apicode.Refusal{Condition: apicode.AnchorDocumentMissing, Code: apicode.NotFound}
	editLostRefusal              = apicode.Refusal{Condition: apicode.EditLost, Code: apicode.EditLostToConcurrentChange}
)

func markdownWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, markdownRefusedRefusal, askBlockRefusedRefusal, ciCheckRuleBrokenRefusal, checkBranchesInvalidRefusal,
		documentPastSizeBoundRefusal)
}

func documentContentRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return documentRefusals(append(markdownWriteRefusals(more...), retiredDocumentWrittenRefusal)...)
}

func anchorRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return documentRefusals(append(more, retiredDocumentWrittenRefusal, targetMissingRefusal, quoteAmbiguousRefusal, documentPastSizeBoundRefusal,
		apicode.Refusal{Condition: apicode.AnchorMarkMissing, Code: apicode.AnchorMissing}, documentDeletedRefusal)...)
}

func anchorRefusalAnswers() []routeAnswer {
	return []routeAnswer{{Status: http.StatusConflict, Body: ambiguousTargetError{}}}
}

func uploadPreconditionRefusalAnswers() []routeAnswer {
	return []routeAnswer{{Status: http.StatusConflict, Body: editPreconditionError{}}}
}
