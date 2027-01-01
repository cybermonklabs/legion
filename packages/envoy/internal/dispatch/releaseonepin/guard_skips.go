package releaseonepin

// GuardSkip is one place at which the pinned base leaves a row to the later release. Source is the
// call that skips it, which File, within the base's internal/dispatch, holds Count times, and Skips is
// the same predicate over the row named d of Table.
type GuardSkip struct {
	Site   string
	File   string
	Source string
	Count  int
	Table  string
	Skips  string
}

var GuardSkips = []GuardSkip{
	{"SettleUndeliverable, SettleUndeliverableMention and SettleSupersededMentions", "api/conversations/delivery_sweep.go",
		`model.LaterReleaseCommentAttemptSQL("d")`, 3, "comment_deliveries", LaterReleaseCommentAttemptSQL("d")},
	{"supersedeCommentDelivery", "api/conversations/comment_delivery.go",
		`model.LaterReleaseCommentAttemptSQL("comment_deliveries")`, 1, "comment_deliveries", LaterReleaseCommentAttemptSQL("d")},
	{"the delete of a comment", "api/conversations/post_history.go",
		`model.LaterReleaseCommentAttemptSQL("d")`, 1, "comment_deliveries", LaterReleaseCommentAttemptSQL("d")},
	{"the comment relay", "api/conversations/relay_comment_intent.go",
		`model.LaterReleaseCommentAttemptSQL("d")`, 1, "comment_deliveries", LaterReleaseCommentAttemptSQL("d")},
	{"readOwedAttempts and adoptAttempt, of a comment", "outbox/intents_adoption.go",
		`model.LaterReleaseCommentAttemptSQL("d")`, 2, "comment_deliveries", LaterReleaseCommentAttemptSQL("d")},
	{"keptCommentAttempts", "outbox/role_expiry_notices.go",
		`model.LaterReleasePostSQL("comments.id")`, 1, "comment_deliveries", LaterReleasePostSQL("d.comment_id")},
	{"the prune of ended kept copies", "outbox/role_expiry.go",
		`model.LaterReleasePostSQL("kept_delivery_expiries.post_id")`, 1, "comment_deliveries", LaterReleasePostSQL("d.comment_id")},
	{"the delete of a message", "api/conversations/post_history.go",
		`model.LaterReleaseMessageAttemptSQL("d")`, 1, "message_deliveries", LaterReleaseMessageAttemptSQL("d")},
	{"the message relay", "api/conversations/relay_message_intent.go",
		`model.LaterReleaseMessageAttemptSQL("d")`, 1, "message_deliveries", LaterReleaseMessageAttemptSQL("d")},
	{"recordPendingMessageDelivery", "api/conversations/message_delivery.go",
		`model.LaterReleaseMessageAttemptSQL("message_deliveries")`, 1, "message_deliveries", LaterReleaseMessageAttemptSQL("d")},
	{"readOwedAttempts and adoptAttempt, of a message", "outbox/intents_adoption.go",
		`model.LaterReleaseMessageAttemptSQL("d")`, 2, "message_deliveries", LaterReleaseMessageAttemptSQL("d")},
	{"stampTry", "api/conversations/relay_intent.go",
		`model.LaterReleaseIntentSQL("delivery_intents")`, 1, "delivery_intents", LaterReleaseIntentSQL("d")},
	{"the gauge of the oldest unsent delivery", "outbox/oldest_unsent.go",
		`model.LaterReleaseIntentSQL("d")`, 1, "delivery_intents", LaterReleaseIntentSQL("d")},
	{"the gauges of what the outbox still owes", "outbox/backlog.go",
		`model.LaterReleaseIntentSQL("d")`, 1, "delivery_intents", LaterReleaseIntentSQL("d")},
	{"the read of the oldest delivery the outbox still owes", "outbox/owed.go",
		`model.LaterReleaseIntentSQL("d")`, 2, "delivery_intents", LaterReleaseIntentSQL("d")},
	{"loadEventIntents, loadDuePassIntents and nextIntentPass", "outbox/intents.go",
		`model.LaterReleaseIntentSQL("d")`, 4, "delivery_intents", LaterReleaseIntentSQL("d")},
	{"earlierUnreadIntentSQL", "outbox/intents.go",
		`model.LaterReleaseIntentSQL("earlier")`, 1, "delivery_intents", LaterReleaseIntentSQL("d")},
	{"renewPendingIntentClaims", "outbox/intents_claims.go",
		`model.LaterReleaseIntentSQL("renewing")`, 1, "delivery_intents", LaterReleaseIntentSQL("d")},
}
