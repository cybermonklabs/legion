package model

const (
	commentIntentKindsSQL = `('comment')`
	messageIntentKindsSQL = `('message', 'broadcast')`
)

// AttemptWitness says whether message_deliveries has the columns that name the comment attempt each
// message attempt is (comment_target and comment_attempt), which the later release adds. A caller
// reads it from the catalog for the transaction or the pass that uses it, since a migration can
// commit while this build serves. MessageAttemptTargetSQL and MessageAttemptNumberSQL say how a row
// that holds no witness is read, on either schema.
type AttemptWitness bool

// MessageAttemptTargetSQL is the target that the message_deliveries row named row was written for:
// its stored witness. A row with no witness has its message's target where the message has no
// comment, and the original target that the comment's import fixed where the row's number is in the
// original range. Any other row is null, which names no target: an edit can give a message a mention
// of another target, and the later release writes that mention's attempts here too, so the target of
// a message that has a comment does not say which target such an attempt is of.
func MessageAttemptTargetSQL(w AttemptWitness, row string) string {
	if !w {
		return `(select attempt_message.target from messages attempt_message where attempt_message.id = ` + row + `.message_id)`
	}
	return `coalesce(` + row + `.comment_target, (
		select case when attempt_comment.id is null then attempt_message.target
			when ` + row + `.attempt <= attempt_comment.attempt_import_through then attempt_comment.attempt_import_target end
		from messages attempt_message left join comments attempt_comment on attempt_comment.id = attempt_message.id
		where attempt_message.id = ` + row + `.message_id))`
}

// MessageAttemptNumberSQL is the number that the message_deliveries row named row has among the
// attempts at its target, which is the comment attempt's own number. The row's attempt counts the
// attempts of the whole post.
func MessageAttemptNumberSQL(w AttemptWitness, row string) string {
	if !w {
		return row + `.attempt`
	}
	return `coalesce(` + row + `.comment_attempt, ` + row + `.attempt)`
}

// IntentNamesMessageAttemptSQL is true where the delivery_intents row named intent names the
// message_deliveries row named row: a message or broadcast intent by the post's number, a comment
// intent by the target's, and each only at the attempt's own target.
func IntentNamesMessageAttemptSQL(w AttemptWitness, intent, row string) string {
	return `(` + intent + `.post_id = ` + row + `.message_id
		and ` + intent + `.target = ` + MessageAttemptTargetSQL(w, row) + `
		and ` + intent + `.attempt = case when ` + intent + `.post_kind in ` + commentIntentKindsSQL + `
			then ` + MessageAttemptNumberSQL(w, row) + ` else ` + row + `.attempt end)`
}

// IntentNamesCommentAttemptSQL is IntentNamesMessageAttemptSQL for the comment_deliveries row named
// row.
func IntentNamesCommentAttemptSQL(w AttemptWitness, intent, row string) string {
	named := intent + `.attempt = ` + row + `.attempt`
	if w {
		named = `case when ` + intent + `.post_kind in ` + commentIntentKindsSQL + ` then ` + named + `
			else ` + messageAttemptIsSQL(w, intent+`.post_id`, intent+`.attempt`, row+`.target`, row+`.attempt`) + ` end`
	}
	return `(` + intent + `.post_id = ` + row + `.comment_id and ` + intent + `.target = ` + row + `.target and ` + named + `)`
}

func messageAttemptIsSQL(w AttemptWitness, post, attempt, target, number string) string {
	return `coalesce((select true from message_deliveries twin
		where twin.message_id = ` + post + ` and twin.attempt = ` + attempt + `
		  and ` + MessageAttemptTargetSQL(w, "twin") + ` = ` + target + `
		  and ` + MessageAttemptNumberSQL(w, "twin") + ` = ` + number + `), false)`
}

func commentIntentNamesSQL(post, target, number string) string {
	return `coalesce((select true from delivery_intents naming
		where naming.post_kind in ` + commentIntentKindsSQL + ` and naming.post_id = ` + post + `
		  and naming.target = ` + target + ` and naming.attempt = ` + number + ` limit 1), false)`
}

func messageIntentNamesSQL(w AttemptWitness, post, target, number string) string {
	named := `naming.attempt = ` + number
	if w {
		named = messageAttemptIsSQL(w, `naming.post_id`, `naming.attempt`, `naming.target`, number)
	}
	return `coalesce((select true from delivery_intents naming
		where naming.post_kind in ` + messageIntentKindsSQL + ` and naming.post_id = ` + post + `
		  and naming.target = ` + target + ` and ` + named + ` limit 1), false)`
}

func messageIntentNamesMessageAttemptSQL(w AttemptWitness, row string) string {
	return `coalesce((select true from delivery_intents naming
		where naming.post_kind in ` + messageIntentKindsSQL + ` and naming.post_id = ` + row + `.message_id
		  and naming.target = ` + MessageAttemptTargetSQL(w, row) + ` and naming.attempt = ` + row + `.attempt limit 1), false)`
}

// MessageAttemptHasIntentSQL is true of the message_deliveries row named row when an intent of
// either kind names it. The outbox adopts no such attempt: a second intent would send it again.
func MessageAttemptHasIntentSQL(w AttemptWitness, row string) string {
	return `(` + commentIntentNamesSQL(row+`.message_id`, MessageAttemptTargetSQL(w, row), MessageAttemptNumberSQL(w, row)) + `
		or ` + messageIntentNamesMessageAttemptSQL(w, row) + `)`
}

// CommentAttemptHasIntentSQL is MessageAttemptHasIntentSQL for the comment_deliveries row named row.
func CommentAttemptHasIntentSQL(w AttemptWitness, row string) string {
	return `(` + commentIntentNamesSQL(row+`.comment_id`, row+`.target`, row+`.attempt`) + `
		or ` + messageIntentNamesSQL(w, row+`.comment_id`, row+`.target`, row+`.attempt`) + `)`
}

// MessageIntentNamesCommentAttemptSQL is true of the comment_deliveries row named row when a message
// or broadcast intent names it, so the message relay sends it and no comment sender or Retry does.
func MessageIntentNamesCommentAttemptSQL(w AttemptWitness, row string) string {
	return messageIntentNamesSQL(w, row+`.comment_id`, row+`.target`, row+`.attempt`)
}

// FirstTargetEventSQL is the id of the event that the first attempt of post at target was written
// with, or null where that attempt has no intent or its intent names no event: such an attempt is
// from before the delivery intents. The event of a later attempt's intent says nothing of it, since
// the later release's Retry names its message's event or none.
func FirstTargetEventSQL(w AttemptWitness, post, target string) string {
	first := `first_intent.attempt = 1`
	if w {
		first = `case when first_intent.post_kind in ` + commentIntentKindsSQL + ` then ` + first + `
			else ` + messageAttemptIsSQL(w, `first_intent.post_id`, `first_intent.attempt`, `first_intent.target`, `1`) + ` end`
	}
	return `(select first_intent.event_id from delivery_intents first_intent
		where first_intent.post_id = ` + post + ` and first_intent.target = ` + target + ` and ` + first + `
		order by first_intent.created_at, first_intent.id limit 1)`
}

func commentOnIssueSQL(post string) string {
	return `coalesce((select issue_post.issue_key is not null from comments issue_post where issue_post.id = ` + post + `), false)`
}

func commentEventGaveMentionSQL(w AttemptWitness, post, target string) string {
	return `(` + commentOnIssueSQL(post) + ` and coalesce((select starts_with(first_event.type, 'comment.') from events first_event
		where first_event.id = ` + FirstTargetEventSQL(w, post, target) + `), false))`
}

func issuePairSQL(w AttemptWitness, post, target, number string) string {
	return `(` + commentOnIssueSQL(post) + ` and ` + messageIntentNamesSQL(w, post, target, number) + `)`
}

func laterReleaseSendsSQL(w AttemptWitness, post, target, number string) string {
	return `(` + LaterReleasePostSQL(post) + `
		and not ` + issuePairSQL(w, post, target, number) + `
		and not ` + commentEventGaveMentionSQL(w, post, target) + `)`
}

// LaterReleaseCommentAttemptSQL is true of the comment_deliveries row named row when a comment
// intent names it and the later release alone sends it: an attempt of a direct post or a carried
// post (LaterReleasePostSQL). On an issue two such attempts are this build's: one that a message or
// broadcast intent names too, and one at a target whose first attempt a comment's event gave, which
// is a mention that an edit gave the carried post.
func LaterReleaseCommentAttemptSQL(w AttemptWitness, row string) string {
	post, target := row+`.comment_id`, row+`.target`
	return `(` + commentIntentNamesSQL(post, target, row+`.attempt`) + `
		and ` + laterReleaseSendsSQL(w, post, target, row+`.attempt`) + `)`
}

// LaterReleaseMessageAttemptSQL is LaterReleaseCommentAttemptSQL for the message_deliveries row
// named row. It is also true of an attempt that a comment intent alone names on a post with a
// comment.created whose first event at the target is not known: no message sender takes that one,
// and this build's comment relay ends it.
func LaterReleaseMessageAttemptSQL(w AttemptWitness, row string) string {
	post, target := row+`.message_id`, MessageAttemptTargetSQL(w, row)
	return `(` + commentIntentNamesSQL(post, target, MessageAttemptNumberSQL(w, row)) + `
		and not (` + commentOnIssueSQL(post) + ` and ` + messageIntentNamesMessageAttemptSQL(w, row) + `)
		and not ` + commentEventGaveMentionSQL(w, post, target) + `)`
}

// CommentAttemptLeftSQL is true of the comment_deliveries row named row when this build's comment
// senders leave it alone: the later release's (LaterReleaseCommentAttemptSQL), one that a message or
// broadcast intent names, which the message relay sends, and one of a carried post that no intent
// names yet, which the outbox adopts on the message side.
func CommentAttemptLeftSQL(w AttemptWitness, row string) string {
	post, target := row+`.comment_id`, row+`.target`
	return `(` + messageIntentNamesSQL(w, post, target, row+`.attempt`) + `
		or (` + LaterReleasePostSQL(post) + ` and not ` + commentEventGaveMentionSQL(w, post, target) + `))`
}

// DeletedCommentAttemptLeftSQL leaves a message sender's sole attempt to that sender. Where both
// kinds name an issue attempt, either delete route can settle it and the mirror carries its outcome.
func DeletedCommentAttemptLeftSQL(w AttemptWitness, row string) string {
	post, target := row+`.comment_id`, row+`.target`
	return `(` + LaterReleaseCommentAttemptSQL(w, row) + `
		or (` + messageIntentNamesSQL(w, post, target, row+`.attempt`) + `
			and not ` + commentIntentNamesSQL(post, target, row+`.attempt`) + `))`
}

// MessageRowFirstSQL is true of the comment_deliveries row named row when whoever sends the attempt
// takes its message_deliveries row first: this build's message relay, or the outbox where it adopts
// the attempt on the message side. Every other sender takes the comment row first. The later
// release's mirror writes the other row inside the statement that writes one, so each writer of the
// attempt has both: it takes them in the sender's order, or the two can wait for each other.
func MessageRowFirstSQL(w AttemptWitness, row string) string {
	return `(` + CommentAttemptLeftSQL(w, row) + ` and not ` + LaterReleaseCommentAttemptSQL(w, row) + `)`
}

func pairedCommentIntentSQL(w AttemptWitness, intent string) string {
	return `(` + intent + `.post_kind in ` + commentIntentKindsSQL + `
		and ` + issuePairSQL(w, intent+`.post_id`, intent+`.target`, intent+`.attempt`) + `)`
}

func commentAttemptPendingSQL(intent string) string {
	return `coalesce((select named.state = 'pending' from comment_deliveries named
		where named.comment_id = ` + intent + `.post_id and named.target = ` + intent + `.target
		  and named.attempt = ` + intent + `.attempt), false)`
}

// PairedCommentIntentSettledSQL is true of the delivery_intents row named intent when it is the
// comment intent of an attempt that a message or broadcast intent names too, and that attempt has
// its outcome. The relay ends such an intent by the outcome, with no send and no receipt, so it is
// due at once: the back-off of a try from before the pair would hold its session's later copies.
func PairedCommentIntentSettledSQL(w AttemptWitness, intent string) string {
	return `(` + pairedCommentIntentSQL(w, intent) + ` and not ` + commentAttemptPendingSQL(intent) + `)`
}

// PairedCommentIntentHoldsClaimSQL is true of the message_deliveries row named row when its claim is
// that of a pending comment intent which names it too, as the later release's Retry of the attempt
// leaves it. One process relays at a time, and this build sends the attempt by its message or
// broadcast intent alone, so that relay takes the claim over and does not wait out its lease.
func PairedCommentIntentHoldsClaimSQL(w AttemptWitness, row string) string {
	return `coalesce((select paired.claimed_at = ` + row + `.claimed_at from delivery_intents paired
		where paired.post_kind in ` + commentIntentKindsSQL + ` and paired.post_id = ` + row + `.message_id
		  and paired.target = ` + MessageAttemptTargetSQL(w, row) + `
		  and paired.attempt = ` + MessageAttemptNumberSQL(w, row) + ` and paired.state = 'pending'), false)`
}

// LaterReleaseIntentSQL is true of the delivery_intents row named intent when the later release
// alone ends it: an intent of an attempt that release alone sends (LaterReleaseCommentAttemptSQL),
// and either intent of a direct post's attempt that both kinds name.
func LaterReleaseIntentSQL(w AttemptWitness, intent string) string {
	post, target := intent+`.post_id`, intent+`.target`
	paired := commentIntentNamesSQL(post, target, intent+`.attempt`)
	if w {
		paired = `coalesce((select ` + commentIntentNamesSQL(post, target, MessageAttemptNumberSQL(w, "sent_attempt")) + `
			from message_deliveries sent_attempt
			where sent_attempt.message_id = ` + post + ` and sent_attempt.attempt = ` + intent + `.attempt), false)`
	}
	return `((` + intent + `.post_kind in ` + commentIntentKindsSQL + `
			and ` + laterReleaseSendsSQL(w, post, target, intent+`.attempt`) + `)
		or (` + intent + `.post_kind in ` + messageIntentKindsSQL + ` and not ` + commentOnIssueSQL(post) + ` and ` + paired + `))`
}

// IntentPassedOverSQL is true of the delivery_intents row named intent when no due read, lane, event
// batch, timer, claim renewal or bound takes it: the later release's (LaterReleaseIntentSQL), and
// the comment intent of a pair while their attempt is pending, since the message or broadcast intent
// sends the attempt and an older intent in its lane would hold it back.
//
// It and the predicates it is made of look a row up by a scalar subquery and not by exists:
// PostgreSQL can run an exists as a hash of the whole table, and a pass would then read every post.
func IntentPassedOverSQL(w AttemptWitness, intent string) string {
	return `(` + LaterReleaseIntentSQL(w, intent) + `
		or (` + pairedCommentIntentSQL(w, intent) + ` and ` + commentAttemptPendingSQL(intent) + `))`
}
