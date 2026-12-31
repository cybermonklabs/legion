package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var (
	sessionIDMalformedRefusal = apicode.Refusal{Condition: apicode.SessionIDMalformed, Code: apicode.InvalidSessionID}

	referenceInvalidRefusal = apicode.Refusal{Condition: apicode.ReferenceQueryInvalid, Code: apicode.InvalidReference}

	referencedByIncompleteRefusal = apicode.Refusal{Condition: apicode.ReferencedByListingIncomplete, Code: apicode.InvalidQuery}
)

var (
	documentOfIssueRefusal        = apicode.Refusal{Condition: apicode.DocumentOfIssue, Code: apicode.ArtifactLinked}
	documentOfConversationRefusal = apicode.Refusal{Condition: apicode.DocumentOfConversation, Code: apicode.ArtifactAgentOwned}
)

func projectDocumentRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, core.DocumentMissingRefusal, documentOfIssueRefusal, documentOfConversationRefusal)
}
