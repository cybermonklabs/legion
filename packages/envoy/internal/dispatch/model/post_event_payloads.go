package model

import "encoding/json"

// These declarations bind the comment.* and suggestion.* writers and readers to their payload types.
var (
	CommentAccepted        = declareEventPayload[CommentAcceptedEventPayload]("comment.accepted")
	CommentAnchorRefreshed = declareEventPayloadRead("comment.anchor_refreshed", readCommentEventPayload)
	CommentAnswered        = declareEventPayloadRead("comment.answered", readCommentEventPayload)
	CommentCreated         = declareEventPayloadRead("comment.created", readCommentEventPayload)
	CommentDeleted         = declareEventPayloadRead("comment.deleted", readCommentEventPayload)
	CommentDeliveryEvent   = declareEventPayload[CommentDeliveryEventPayload]("comment.delivery")
	CommentEdited          = declareEventPayloadRead("comment.edited", readCommentEventPayload)
	CommentReopened        = declareEventPayloadRead("comment.reopened", readCommentEventPayload)
	CommentResolved        = declareEventPayloadRead("comment.resolved", readCommentEventPayload)
	CommentWithdrawn       = declareEventPayload[CommentWithdrawnEventPayload]("comment.withdrawn")
	CommentWritten         = declareEventPayload[CommentWrittenEventPayload]("comment.written")
	SuggestionAccepted     = declareEventPayloadRead("suggestion.accepted", readCommentEventPayload)
	SuggestionRejected     = declareEventPayloadRead("suggestion.rejected", readCommentEventPayload)
)

// These declarations bind the message.* writers and readers to their payload types.
var (
	MessageAccepted      = declareEventPayload[MessageAcceptedEventPayload]("message.accepted")
	MessageAnswered      = declareEventPayloadRead("message.answered", readMessageEventPayload)
	MessageCreated       = declareEventPayloadRead("message.created", readMessageEventPayload)
	MessageDeleted       = declareEventPayloadRead("message.deleted", readMessageEventPayload)
	MessageDeliveryEvent = declareEventPayload[MessageDeliveryEventPayload]("message.delivery")
	MessageEdited        = declareEventPayloadRead("message.edited", readMessageEventPayload)
	MessageWithdrawn     = declareEventPayload[MessageWithdrawnEventPayload]("message.withdrawn")
)

// These declarations bind the writers and readers of a comment thread's followers, and the readers of an
// undelivered role copy that an older build recorded, to their payload types.
var (
	ThreadFollowerAdded   = declareEventPayload[ThreadFollowerEventPayload]("thread.follower_added")
	ThreadFollowerRemoved = declareEventPayload[ThreadFollowerEventPayload]("thread.follower_removed")
	RoleUndelivered       = declareEventPayload[RoleUndeliveredEventPayload](RoleUndeliveredEventType)
)

func readCommentEventPayload(raw []byte) (payload CommentEventPayload, err error) {
	stored := struct {
		*CommentEventPayload
		Body *string `json:"body"`
	}{CommentEventPayload: &payload}
	err = json.Unmarshal(raw, &stored)
	payload.Body, payload.NoBody = storedText(stored.Body)
	return payload, err
}

func readMessageEventPayload(raw []byte) (payload MessageEventPayload, err error) {
	stored := struct {
		*MessageEventPayload
		Body *string `json:"body"`
	}{MessageEventPayload: &payload}
	err = json.Unmarshal(raw, &stored)
	payload.Body, payload.NoBody = storedText(stored.Body)
	return payload, err
}

func storedText(member *string) (text string, absent bool) {
	if member == nil {
		return "", true
	}
	return *member, false
}
