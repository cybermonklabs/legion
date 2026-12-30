package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var (
	sessionIDMalformedRefusal = apicode.Refusal{Condition: apicode.SessionIDMalformed, Code: apicode.InvalidSessionID}

	referenceInvalidRefusal   = apicode.Refusal{Condition: apicode.ReferenceQueryInvalid, Code: apicode.InvalidReference}
	messagePrefixBoundRefusal = apicode.Refusal{Condition: apicode.MessagePrefixTooBroad, Code: apicode.InvalidQuery}
)

const messagePrefixBoundDescription = "A message prefix that requires checking too many unreadable messages is 400 INVALID_QUERY. Write more of the message ID. "

var (
	documentOfIssueRefusal        = apicode.Refusal{Condition: apicode.DocumentOfIssue, Code: apicode.ArtifactLinked}
	documentOfConversationRefusal = apicode.Refusal{Condition: apicode.DocumentOfConversation, Code: apicode.ArtifactAgentOwned}
)

func projectDocumentRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(more, core.DocumentMissingRefusal, documentOfIssueRefusal, documentOfConversationRefusal)
}
