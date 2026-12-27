package releaseonepin

// OwnerlessCommentSQL is true of the comments row named alias when it has no issue and no
// document: a post a later release writes to one session, which this build answers no comment route
// of, resolves no node of and sends no comment attempt or intent of (a carried direct message's own
// message attempt that no comment intent names stays this build's to send). Each Dispatch statement
// that tells such a comment apart spells it here, so none of them can come to a different answer.
func OwnerlessCommentSQL(alias string) string {
	return `(` + alias + `.issue_key is null and ` + alias + `.artifact_id is null)`
}

// LaterReleasePostSQL is true of the comment id names when the later release wrote it: a comment
// with no issue and no document, which is a direct post, or a post that is a comment and a message
// of one id with no comment.created of its own, which is a message that release carried into
// comments. A post that release writes in a thread it moved onto an issue or a document has its
// comment.created, so this build relays its comment intent as one of its own.
//
// Its arm of a carried post is true of any id that a messages row holds and that no
// comment.created names, and every message of this build has no comment.created, so a caller
// applies it to a comment only: the expiry pass never tells apart a kept-expiry notice that names a
// message (internal/dispatch/outbox, settleKeptDelivery), and the prune deletes a
// kept_delivery_expiries row of post kind message at the bound whatever its post
// (internal/dispatch/outbox, pruneKeptDeliveryExpiries).
//
// The prune keeps a kept_delivery_expiries row of post kind comment whose post this is true of
// past the row's retention: the expiry pass records there, with no owner lock and no settle, the
// end of that post's kept copy, which the later release reads to settle the attempts the copy
// carried (internal/dispatch/outbox, settleKeptDelivery and pruneKeptDeliveryExpiries), so a
// rollback that leaves no process of that release for longer loses no record.
func LaterReleasePostSQL(id string) string {
	return `(coalesce((select ` + OwnerlessCommentSQL("later_post") + `
			from comments later_post where later_post.id = ` + id + `), false)
		or (coalesce((select true from messages later_message where later_message.id = ` + id + `), false)
			and coalesce((select false from events later_event
				where later_event.type = 'comment.created' and later_event.payload ->> 'id' = (` + id + `)::text
				limit 1), true)))`
}

const (
	commentIntentKindsSQL = `('comment')`
	messageIntentKindsSQL = `('message', 'broadcast')`
)

func intentNamesSQL(kinds, post, target, attempt string) string {
	return `coalesce((select true from delivery_intents later_intent
		where later_intent.post_kind in ` + kinds + ` and later_intent.post_id = ` + post + `
		  and later_intent.target = ` + target + ` and later_intent.attempt = ` + attempt + ` limit 1), false)`
}

// LaterReleaseIntentSQL is true of the delivery_intents row named row when it is a comment intent
// of a post the later release wrote (LaterReleasePostSQL), or an intent whose attempt an intent of
// the post's other side names (intentNamesSQL): an intent names an attempt only where post, target
// and attempt number all match, a message attempt's target being its message's. That is a message or
// broadcast intent whose attempt a comment intent names, which a Retry of this build in the
// attempt's own mode commits over a pending attempt of that release, and a comment intent whose
// attempt a message or broadcast intent names, which that release's Retry commits over its mirror
// of an attempt of this build. Such an attempt is that release's to send, so this build relays
// neither intent of the pair.
//
// An intent this is true of still makes its event one with intents, and its target still decides
// the event's copies: the publisher adds no relay destination for it (internal/dispatch/outbox,
// selectEventDestinations), and leaves a copy bound for its attempt's addressee to that release
// (LaterReleaseSendsAloneSQL). No copy waits on that attempt or is kept as a fallback copy, and
// an owed delivery supplies no historical delivered key.
func LaterReleaseIntentSQL(row string) string {
	return `((` + row + `.post_kind in ` + commentIntentKindsSQL + ` and (` + LaterReleasePostSQL(row+`.post_id`) + `
			or ` + intentNamesSQL(messageIntentKindsSQL, row+`.post_id`, row+`.target`, row+`.attempt`) + `))
		or (` + row + `.post_kind in ` + messageIntentKindsSQL + ` and ` + intentNamesSQL(commentIntentKindsSQL, row+`.post_id`, row+`.target`, row+`.attempt`) + `))`
}

// LaterReleaseCommentAttemptSQL is true of the comment_deliveries row named row when its comment
// is a post the later release wrote (LaterReleasePostSQL), or when a message or broadcast intent
// names its attempt (intentNamesSQL): that release mirrors an attempt of a message of this build
// to the comment side, and this build's message relay sends it under that intent.
func LaterReleaseCommentAttemptSQL(row string) string {
	return `(` + LaterReleasePostSQL(row+`.comment_id`) + `
		or ` + intentNamesSQL(messageIntentKindsSQL, row+`.comment_id`, row+`.target`, row+`.attempt`) + `)`
}

// LaterReleaseMessageAttemptSQL is true of the message_deliveries row named row when a comment
// intent names its attempt (intentNamesSQL), whether or not its claim has lapsed. A message with no
// target names no comment intent's attempt.
func LaterReleaseMessageAttemptSQL(row string) string {
	return intentNamesSQL(commentIntentKindsSQL, row+`.message_id`,
		`(select later_message.target from messages later_message where later_message.id = `+row+`.message_id)`, row+`.attempt`)
}
