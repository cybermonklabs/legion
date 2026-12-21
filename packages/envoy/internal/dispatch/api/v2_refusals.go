package api

// v2_refusals.go is the refusals, each a
// condition and its one code (dispatch://INFRA-4071/spec R7), and the families of them that one
// shared write answers.

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var (
	issueClosedRefusal         = apicode.Refusal{Condition: apicode.OwnerIssueClosed, Code: apicode.IssueClosed}
	postDeletedRefusal         = apicode.Refusal{Condition: apicode.PostWithdrawn, Code: apicode.PostDeleted}
	valuePastBoundRefusal      = apicode.Refusal{Condition: apicode.ValuePastBound, Code: apicode.CapExceeded}
	artifactNotDocumentRefusal = apicode.Refusal{Condition: apicode.ArtifactNotDocument, Code: apicode.NotDocument}
	sessionIDMalformedRefusal  = apicode.Refusal{Condition: apicode.SessionIDMalformed, Code: apicode.InvalidSessionID}
	anchorInvalidRefusal       = apicode.Refusal{Condition: apicode.AnchorInvalid, Code: apicode.InvalidAnchor}
	envoyUnreachableRefusal    = apicode.Refusal{Condition: apicode.EnvoyUnreachable, Code: apicode.EnvoyUnavailable}
	envoyRefillingRefusal      = apicode.Refusal{Condition: apicode.EnvoyListRefilling, Code: apicode.EnvoyRefilling}
	// actingSessionMismatchRefusal is actingPerson's refusal of a `session` parameter naming
	// another session than the credential proved, which a row declares where a value of its
	// request, not every request, acts as the person (openAPIOperationCodes declares it for a row
	// whose OAuthScopes hold person, and for a body that names its writer).
	actingSessionMismatchRefusal = apicode.Refusal{Condition: apicode.ActingSessionMismatch, Code: apicode.ActorSessionMismatch}
	assigneeNotSignedInRefusal   = apicode.Refusal{Condition: apicode.AssigneeNotSignedIn, Code: apicode.AssigneeNotAllowed}
	gitHubReadFailedRefusal      = apicode.Refusal{Condition: apicode.GitHubReadFailed, Code: apicode.GitHubUnreadable}
	refPrefixAmbiguousRefusal    = apicode.Refusal{Condition: apicode.RefPrefixAmbiguous, Code: apicode.IDAmbiguous}
	referenceInvalidRefusal      = apicode.Refusal{Condition: apicode.ReferenceQueryInvalid, Code: apicode.InvalidReference}
	issueStatusInvalidRefusal    = apicode.Refusal{Condition: apicode.IssueStatusInvalid, Code: apicode.InvalidStatus}
	rankInvalidRefusal           = apicode.Refusal{Condition: apicode.RankInvalid, Code: apicode.RankInput}
	reasonMissingRefusal         = apicode.Refusal{Condition: apicode.ReasonMissing, Code: apicode.ReasonRequired}
	// queryProjectMalformedRefusal is the refusal of a project filter whose value is no project key.
	queryProjectMalformedRefusal = apicode.Refusal{Condition: apicode.QueryProjectMalformed, Code: apicode.InvalidProject}
	// documentDeletedRefusal is the 410 ARTIFACT_DELETED of a read or a write of a document its
	// delete marked, or of an upload under the name or the slug that document holds
	// (artifactDeletedError), which every /api/v2 row that answers it declares.
	documentDeletedRefusal = apicode.Refusal{Condition: apicode.DocumentDeleted, Code: apicode.ArtifactDeleted}
)

// envoyListenerRefusals are the refusals of a route that needs the Envoy listener's list of
// agents, after more, the route's own: a Dispatch configured with no listener or whose listener
// did not answer, and a listener that refills its list.
func envoyListenerRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, envoyUnreachableRefusal, envoyRefillingRefusal)
}

// unsubscribeRefusals are the refusals of the unsubscription of a session from an owner's topics
// (unsubscribeSession), after more, the route's own: the listener's (envoyListenerRefusals) and
// an unsubscription the listener does not take, a topic only a broader one matches, and a session
// that holds none.
func unsubscribeRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return envoyListenerRefusals(append(more,
		apicode.Refusal{Condition: apicode.EnvoyUnsubscribeRefused, Code: apicode.EnvoyUnsubscribeFailed},
		apicode.Refusal{Condition: apicode.TopicNotRemovable, Code: apicode.NotRemovable},
		apicode.Refusal{Condition: apicode.SessionNotSubscribed, Code: apicode.SubscriberNotFound},
	)...)
}

// The refusals of a project document's route given a document that is no project's: an issue's
// document, and a file of an agent's conversation.
var (
	documentOfIssueRefusal        = apicode.Refusal{Condition: apicode.DocumentOfIssue, Code: apicode.ArtifactLinked}
	documentOfConversationRefusal = apicode.Refusal{Condition: apicode.DocumentOfConversation, Code: apicode.ArtifactAgentOwned}
)

// projectDocumentRefusals are the refusals of a route of a project document's comments, asks,
// events or subscribers, after more, the route's own: a document its {id} names that does not
// exist, an issue's document and a file of an agent's conversation, which documentOwnerFromRequest
// answers.
func projectDocumentRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, documentMissingRefusal, documentOfIssueRefusal, documentOfConversationRefusal)
}

// The refusals of a document the document service could not serve, which writeHandlerError
// names by documentErrorCode whichever route met it: a room or a service that cannot serve it, a
// stored history that does not load, an element a newer build wrote, and a tree outside the
// schema.
var (
	documentServiceDownRefusal   = apicode.Refusal{Condition: apicode.DocumentServiceDown, Code: apicode.DocServiceUnavailable}
	documentUnloadableRefusal    = apicode.Refusal{Condition: apicode.DocumentHistoryUnloadable, Code: apicode.DocumentUnloadable}
	documentNewerContentRefusal  = apicode.Refusal{Condition: apicode.DocumentNewerContent, Code: apicode.DocNewerContent}
	documentOutsideSchemaRefusal = apicode.Refusal{Condition: apicode.DocumentOutsideSchema, Code: apicode.DocSchema}
)

// docSchemaError is the 409 DOC_SCHEMA body of a tree outside the schema that a document holds:
// errorBody's members and the schema version of the build that answered. A page of this build
// offers its repair only for an answer marked with its own version: another build's answer,
// unmarked or marked with that build's version, may be content this build reads and that build
// cannot, which a replacement would delete.
type docSchemaError struct {
	Code          string `json:"code"`
	Error         string `json:"error"`
	SchemaVersion int    `json:"schema_version"`
}

// refusalAnswers are the bodies richer than errorBody of the refusals a row declares by its code
// (apiRoute.Refusals), which the OpenAPI emitter declares on every row that names the code, so no
// row that answers one can leave its body out of the document.
var refusalAnswers = map[apicode.Code]routeAnswer{
	apicode.DocSchema: {Status: http.StatusConflict, Body: docSchemaError{}},
}

// documentRefusals are the refusals of a route that opens or reads a document through the
// document service and passes its error on to writeHandlerError, after more, the route's own.
// The rebuild (POST /api/v2/artifacts/{id}/rebuilds)
// repairs a history that does not load and parses its source
// again, so neither a history that does not load nor a stored tree outside the schema is its
// refusal. A route that reaches the service only through anchorBlock declares none, since
// anchorBlock names the error in the answer's anchor_block_error and answers no refusal.
func documentRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, documentServiceDownRefusal, documentUnloadableRefusal, documentNewerContentRefusal, documentOutsideSchemaRefusal)
}

// The refusals of what a write puts into a document, and of what it names there, that the
// document service answers.
var (
	markdownRefusedRefusal       = apicode.Refusal{Condition: apicode.MarkdownRefused, Code: apicode.InvalidMarkdown}
	askBlockRefusedRefusal       = apicode.Refusal{Condition: apicode.AskBlockRefused, Code: apicode.InvalidAskBlock}
	ciCheckRuleBrokenRefusal     = apicode.Refusal{Condition: apicode.CICheckRuleBroken, Code: apicode.InvalidCICheck}
	checkBranchesInvalidRefusal  = apicode.Refusal{Condition: apicode.CheckBranchesInvalid, Code: apicode.InvalidCheckBranches}
	documentPastSizeBoundRefusal = apicode.Refusal{Condition: apicode.DocumentPastSizeBound, Code: apicode.CapExceededTooLarge}
	targetMissingRefusal         = apicode.Refusal{Condition: apicode.TargetMissing, Code: apicode.TargetNotFound}
	quoteAmbiguousRefusal        = apicode.Refusal{Condition: apicode.QuoteAmbiguous, Code: apicode.TargetAmbiguous}
	anchorDocumentMissingRefusal = apicode.Refusal{Condition: apicode.AnchorDocumentMissing, Code: apicode.NotFound}
	editLostRefusal              = apicode.Refusal{Condition: apicode.EditLost, Code: apicode.EditLostToConcurrentChange}
)

// markdownWriteRefusals are the refusals of markdown a write puts into a document whole or in
// part, after more, the route's own: markdown that is no Proof document or names a block it may
// not, an ask block that does not read or an open one it changes, a check block breaking a rule
// of a check CI proves or naming branches git does not take, and a document past its size bound.
// POST /api/v2/issues, which seeds its
// spec straight into the store, the rebuild,
// and the markdown round trips, which write no document, declare them through this helper
// and not documentContentRefusals; the edit route declares its own, since it answers a markdown
// refusal as INVALID_OP.
func markdownWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, markdownRefusedRefusal, askBlockRefusedRefusal, ciCheckRuleBrokenRefusal, checkBranchesInvalidRefusal,
		documentPastSizeBoundRefusal)
}

// documentContentRefusals are the refusals of markdown a write puts into a document through the
// document service (an upload, an accepted suggestion), after more, the route's own: those of the
// markdown (markdownWriteRefusals), and the creation hold's of the document's first widened
// content (creationHeldRefusal).
func documentContentRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return documentRefusals(markdownWriteRefusals(append(more, creationHeldRefusal)...)...)
}

// anchorRefusals are the refusals of the anchor a comment or an ask writes on a document
// (resolveAnchor), after more, the route's own: a quote the document does not hold or holds in
// several places, a mark_id it does not hold when the wait ends, marks past the document's size
// bound, and a document its delete marked (loadAnchorArtifact). The ambiguous quote's body
// is anchorRefusalAnswers'.
func anchorRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return documentRefusals(append(more, targetMissingRefusal, quoteAmbiguousRefusal, documentPastSizeBoundRefusal,
		apicode.Refusal{Condition: apicode.AnchorMarkMissing, Code: apicode.AnchorMissing}, documentDeletedRefusal)...)
}

// anchorRefusalAnswers are the refusal bodies richer than {code, error} of a write that anchors
// on a document: 409 TARGET_AMBIGUOUS with the places the quote matched (writeAmbiguousTarget).
func anchorRefusalAnswers() []routeAnswer {
	return []routeAnswer{{Status: http.StatusConflict, Body: ambiguousTargetError{}}}
}

// uploadPreconditionRefusalAnswers are the refusal bodies richer than {code, error} of an upload:
// 409 PRECONDITION_FAILED for a stale document or file token, naming the current version
// (uploadPreconditionBody, fileUploadPreconditionBody), and 409 CREATION_HELD naming the creation
// hold its first widened content met (writeCreationHeld).
func uploadPreconditionRefusalAnswers() []routeAnswer {
	return []routeAnswer{{Status: http.StatusConflict, Body: editPreconditionError{}}, creationHeldRefusalAnswer}
}
