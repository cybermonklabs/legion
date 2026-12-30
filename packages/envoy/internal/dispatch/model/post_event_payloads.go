package model

// These declarations bind the comment.* and suggestion.* writers and readers to their payload types.
var (
	CommentAnchorRefreshed = declareEventPayload[CommentEventPayload]("comment.anchor_refreshed")
	CommentAnswered        = declareEventPayload[CommentEventPayload]("comment.answered")
	CommentCreated         = declareEventPayload[CommentEventPayload]("comment.created")
	CommentDeleted         = declareEventPayload[CommentEventPayload]("comment.deleted")
	CommentDeliveryEvent   = declareEventPayload[CommentDeliveryEventPayload]("comment.delivery")
	CommentEdited          = declareEventPayload[CommentEventPayload]("comment.edited")
	CommentReopened        = declareEventPayload[CommentEventPayload]("comment.reopened")
	CommentResolved        = declareEventPayload[CommentEventPayload]("comment.resolved")
	SuggestionAccepted     = declareEventPayload[CommentEventPayload]("suggestion.accepted")
	SuggestionRejected     = declareEventPayload[CommentEventPayload]("suggestion.rejected")
)

// These declarations bind the message.* writers and readers to their payload types.
var (
	MessageAccepted      = declareEventPayload[MessageAcceptedEventPayload]("message.accepted")
	MessageAnswered      = declareEventPayload[MessageEventPayload]("message.answered")
	MessageCreated       = declareEventPayload[MessageEventPayload]("message.created")
	MessageDeleted       = declareEventPayload[MessageEventPayload]("message.deleted")
	MessageDeliveryEvent = declareEventPayload[MessageDeliveryEventPayload]("message.delivery")
	MessageEdited        = declareEventPayload[MessageEventPayload]("message.edited")
	MessageWithdrawn     = declareEventPayload[MessageWithdrawnEventPayload]("message.withdrawn")
)

// These declarations bind the readers of a comment thread's followers, and of an undelivered role
// copy that an older build recorded, to their payload types.
var (
	ThreadFollowerAdded   = declareEventPayload[ThreadFollowerEventPayload]("thread.follower_added")
	ThreadFollowerRemoved = declareEventPayload[ThreadFollowerEventPayload]("thread.follower_removed")
	RoleUndelivered       = declareEventPayload[RoleUndeliveredEventPayload](RoleUndeliveredEventType)
)
