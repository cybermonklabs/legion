package sessionanswers

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MessageReplacedUntried is the error of a message's attempt that a Retry in another mode of a build
// before release 1 replaced and never tried to send, as model.MessageSupersededByModeChange is that
// of one it may have sent. Its words are a stored format too.
const MessageReplacedUntried = "not sent: replaced by a retry in another mode"

// MessageReplacedErrors are both errors of an attempt that such a Retry replaced: the post is still on
// its way, by a later attempt, so the answers list keeps it.
var MessageReplacedErrors = []string{model.MessageSupersededByModeChange, MessageReplacedUntried}

const receiptTypes = `('comment.delivery', 'message.delivery')`

// unsettled is the SQL predicate that the intent i of a post's own write still lists its post: its
// attempt has no receipt, or its receipt and each later attempt's at the same target says that a
// Retry in another mode replaced it (MessageReplacedErrors). So it lists the post from the write's
// commit until an attempt's receipt decides the post's delivery: once an attempt is taken, the arm of
// the attempts lists the post, and once a receipt says that one failed, nothing does. Every writer of
// an attempt but one commits its new state with its receipt, an event that names the post. The
// exception is an attempt that the relay ends as failed past its bound, because its rows cannot be
// read (api's endUnreadableIntent). It has no receipt, so a read as of a bound and a read at a cut go
// on listing its post, and a read of the attempts' states now does not. The test is of the attempts,
// never of the intent, which can settle with no event after another writer's receipt (api's
// SettleRelayIntent).
//
// As of the event id bound, where it is not empty, the receipts at or below it say which attempts
// had settled, whatever the attempts' states are now, each attempt's newest receipt its own. With
// no bound the attempts' states now say it, and at a cut (atCut) their shadow's: it holds the empty
// string as the state of an attempt that no receipt, and no reply that answered it, dates at the
// cut (asof's commentDeliveriesShadow).
//
// The order and the offset keep the read of a post's attempts a walk along their primary key, and
// keep the tests of their states outside it: without them the planner reads every attempt of the
// table where a post holds many, or the whole of the partial index of pending attempts.
func unsettled(atCut bool, bound string) string {
	open := model.DeliveryStatePending
	if atCut {
		open = ""
	}
	replaced := func(failure string) string {
		return `coalesce(` + failure + ` in ('` + strings.Join(MessageReplacedErrors, "', '") + `'), false)`
	}
	settled := `select walked.attempt = i.attempt as own,
			       walked.state = '` + model.DeliveryStateFailed + `' and ` + replaced("walked.error") + ` as superseded
			from (
				select attempt, state, error from comment_deliveries settled_attempt
				where settled_attempt.comment_id = i.post_id and settled_attempt.target = i.target
				order by attempt offset 0
			) walked
			where walked.state <> '` + open + `'`
	if bound != "" && !atCut {
		settled = `select distinct on (settled_receipt.payload->>'attempt') settled_receipt.payload->>'attempt' = i.attempt::text as own,
			       settled_receipt.payload->>'state' = '` + model.DeliveryStateFailed + `' and ` + replaced("settled_receipt.payload->>'error'") + ` as superseded
			from ` + postReceipts("settled_receipt", "i.post_id::text") + ` and ` + receiptTarget("settled_receipt") + ` = i.target
			  and settled_receipt.id <= ` + bound + `
			order by settled_receipt.payload->>'attempt', settled_receipt.id desc`
	}
	return `(
			select not coalesce(bool_or(own), false) or bool_and(superseded)
			from (
				` + settled + `
			) settled_attempts)`
}

// postReceipts is the from item and where clause, under the alias alias, of the receipts of the
// post that the SQL expression post (text) names, as their payloads carry it. They are read through
// events_delivery_receipts (migration 20261224210000) by the post, and by the id where the caller
// bounds it, whose predicate the where clause states.
func postReceipts(alias, post string) string {
	return `events ` + alias + `
			where ` + alias + `.type in ` + receiptTypes + ` and ` + receiptPost(alias) + ` is not null
			  and ` + receiptPost(alias) + ` = ` + post
}

// attemptReceipts is the from item and where clause, under the alias alias, of the receipts at or
// below the event id bound of the attempt that the SQL expressions post, target and attempt key,
// post and attempt each as its receipt's payload carries it (text) (postReceipts). A message's
// receipt can hold an empty target. Its message was written to one target, the mention that the
// comment of the same id was made with (receiptTarget; asof's commentDeliveriesShadow).
func attemptReceipts(alias, post, target, attempt, bound string) string {
	return postReceipts(alias, post) + ` and ` + alias + `.payload->>'attempt' = ` + attempt + `
			  and ` + receiptTarget(alias) + ` = ` + target + ` and ` + alias + `.id <= ` + bound
}

// takenAt is the SQL predicate that holds where the attempt that the SQL expressions post, target
// and attempt key (attemptReceipts) was taken for the session $1 as of the event
// id bound: its latest receipt at or below bound is sent, or queued for a session that is not
// running, and names the session.
func takenAt(post, target, attempt, bound string) string {
	return `exists (
			select from (
				select attempt_receipt.payload->>'state' as state, attempt_receipt.payload->>'session_id' as session_id
				from ` + attemptReceipts("attempt_receipt", post, target, attempt, bound) + `
				order by attempt_receipt.id desc limit 1
			) attempt_at_bound
			where attempt_at_bound.state in ` + model.DeliveryTakenStatesSQL + ` and attempt_at_bound.session_id = $1)`
}

// takenAtBound is the select of the posts that a receipt after the event id bound names
// (moved_attempts) and that an attempt took for the session $1 as of bound, each attempt by its own
// key: an attempt such a receipt names counts where its latest receipt at or below bound took it
// (takenAt), and any other attempt of the post where it is taken for the session now, read by the
// post's id, which comments gives for the id as text, along the attempts' primary key. A receipt of
// one attempt says nothing of another's state, which can have changed with no receipt (a reply that
// takes a role's kept copy for its holder): the other attempt is in its state of now. The offsets
// and the order keep that read a walk of each moved post's attempts along the primary key: pulled up
// into a join, the planner reads every attempt of the session through its index on session_id, and
// unordered, every attempt of the table where a post holds many.
func takenAtBound(bound string) string {
	return `select moved_attempt.post from moved_attempts moved_attempt
		where ` + takenAt("moved_attempt.post", "moved_attempt.target", "moved_attempt.attempt", bound) + `
		union
		select moved_post.post
		from (select distinct post from moved_attempts) moved_post
		where exists (
			select from (
				select target, attempt, session_id, state from comment_deliveries unmoved_attempt
				where unmoved_attempt.comment_id = (select unmoved_post.id from comments unmoved_post where unmoved_post.id::text = moved_post.post)
				order by target, attempt offset 0
			) unmoved
			where unmoved.session_id = $1 and unmoved.state in ` + model.DeliveryTakenStatesSQL + `
			  and not exists (select from moved_attempts moved
			      where moved.post = moved_post.post and moved.target = unmoved.target and moved.attempt = unmoved.attempt::text)
			offset 0)`
}

// failedCommandAt is the SQL predicate that the accepted attempt of a command, which the SQL
// expressions post, target and attempt key (attemptReceipts) and whose command_outcome_at is the
// expression outcomeAt, had failed with an outcome or stopped as of the event id bound: its latest
// receipt at or below bound is failed, and that receipt's error is the stopped one or the attempt's
// outcome dates at or before that receipt. The session's failure records its outcome in the
// transaction that commits its receipt, and both take that transaction's now() (api's
// answerCommentDelivery), so an outcome dated after the receipt is one a later write recorded, which
// the attempt did not hold when that receipt failed it.
func failedCommandAt(post, target, attempt, outcomeAt, bound string) string {
	return `coalesce((
			select command_receipt.payload->>'state' = 'failed'
			       and (` + outcomeAt + ` <= command_receipt.created_at or command_receipt.payload->>'error' = '` + stoppedBeforeCommand + `')
			from ` + attemptReceipts("command_receipt", post, target, attempt, bound) + `
			order by command_receipt.id desc limit 1), false)`
}

// receiptPost is the SQL expression, on the receipt event that the alias receipt names
// (comment.delivery or message.delivery), of the post its attempt delivers, which
// events_delivery_receipts keys.
func receiptPost(receipt string) string {
	return `coalesce(` + receipt + `.payload->>'comment_id', ` + receipt + `.payload->>'message_id')`
}

func receiptTarget(receipt string) string {
	return `coalesce(nullif(` + receipt + `.payload->>'target', ''), (
			select min(written.target) from comment_mentions written
			where written.comment_id = ` + store.CastableUUID(receiptPost(receipt)) + ` and written.added_at is null))`
}

// queries read, in one statement for each reader (readerFlags), every item a person wrote that
// Dispatch addressed to the session $1 since $2, of those the viewer $3 may read
// (access.VisibilityArgument), as the current state decides it: each attempt and each ask by its
// state now, at no position in the log (itemSources). They read posts as comments alone: a message
// that an older build writes is a comment with the same id, so each post is one row. Their two
// sources:
//
//   - S1 (reached_by_destination, recipientsArm): events a person wrote of a type that carries a
//     person's words to a session - ask.answered, comment.created, message.created,
//     message.answered (the two of a message, whose id is its comment's) and ask.resolved, of
//     which the list takes the declines alone (an ask a person chose not to answer) - created
//     since the window's start,
//     of which event_recipients holds a row that addresses the session: the route, claimant,
//     credit, author, follower and answer-party rows the write records at the event's commit,
//     and the rows the outbox's lookup path records for an event with no mark, and for an
//     issue's architect of any event, once the session's copy reached the session and those the
//     catch-up pass records for an event an older build wrote or published, each of which records
//     a copy that reached the session. A role's row names no session, so the list never holds what
//     an issue's role: route
//     delivered. A row is listed from its write, whatever then becomes of the event's copies: an
//     item whose copy the outbox could not send after the write's commit is still the session's
//     to read. The arm reads the session's rows in the window through event_recipients_session,
//     partial on a session's rows of a person's words and keyed by (addressee, event_at), and each
//     row's event through events_pkey, so it reads no row of another session, none before the
//     window and none it cannot list.
//   - S2 (mentioned): the session's comment deliveries the listener took
//     (comment_deliveries_session, 0146): a mention's, and each attempt of a post of a direct
//     conversation, which an older build writes as a message's attempt that the bridge carries.
//     `sent` is one it handed to the running session, `queued` one it stored for a session
//     that is not running and hands over when it runs again (api/conversations/envoy_resolve.go,
//     deliveryOutcome); both are words a person wrote that reach the session, so both are read
//     (model.DeliveryTakenStatesSQL). Beside the deliveries, the intents to the session that the
//     post's own write, or the edit that added a mention, committed and no attempt's receipt has
//     decided (pendingIntents, unsettled): from the write's commit until the attempt's receipt.
//     Readers that declare commandOutcomes also list failed accepted commands with an explicit
//     outcome or the exact stopped receipt. Their failed_receipt_ids arm reads the session's failed
//     attempts in the window through the same index. Other readers omit this source.
//
// A delivery row's created_at, and an intent's, is its transaction's now(), which for a first
// attempt can precede the post's own clock_timestamp() created_at by as long as that transaction
// ran, so the window is applied to the post and not to its delivery. Each delivery arm and each
// intent arm still reads only the session's rows created since an hour before the window, a range
// of its index on (session_id, created_at desc) or on (target, created_at), so a long-lived
// session's earlier deliveries - a session that receives every broadcast copy holds tens of
// thousands - are not read on every request: a delivery of an item in the window was created in or
// after the transaction that wrote the item, and no such transaction runs for an hour.
//
// Each source names a row by its id, and each kind's ids are a set, so an item reached several ways
// is one row. Every row is then read at its current words: an ask's current answer as every read
// of an answer shows it (R3, askrows.NodeAnswerJSONOf) - the answer its node holds on an ask it holds
// answered, null on an ask it holds otherwise, and the row's own answer where the row names no
// node, its answer's one record - when that answer's own time is in the window; a comment's current
// body, with its edit time and deletion mark. The answer is read in the statement rather than
// through the decoder every reader in Go
// shares (asks.NodeAnswer), since the window and the order take its time (the answer arm's
// `(a.answer->>'at')::timestamptz`), whose cast refuses an answered_at that is no time and so
// fails the read as that decoder fails it. A decline is read from its ask.resolved event, of which
// event_recipients holds a row that addresses the session. The asks row supplies the question,
// owner and whether the session owns the ask. The read excludes agent and system posts. IDs are
// compared as text through the asks_id_text and comments_id_text indexes, so an event with a
// non-UUID payload ID cannot fail the read.
//
// owns, on the three arms that name an ask, says whether the session owns that ask (ownsAsk): the
// answer's ask, the decline's ask, and the ask whose thread a comment is in (none outside one).
// scan tells the session that an ask is its own only then. The follower route reaches the ask's
// followers, but the session route, the claimant route, a credit on the issue's primary document
// and a mention reach other sessions too, and each of those reads the item by its own reason.
//
// replaced counts an ask's real answers as askrows.AnswerEvents does: the ask.answered events
// whose actor is the user the answer names, one per answer time (a settlement that restores an
// answered block writes the same answer again under its editor). answer_events reads the listed
// asks' ask.answered events by their payload id alone (presentAnswerEvents, through
// events_ask_payload_id; cutAnswerEvents at a cut) and is materialized, so the actor check runs on
// those few rows: with it inside the scan, the planner ANDs in events_person_words_with_declines,
// whose predicate the check implies, and reads every entry of that index for each ask. row_answer
// is the row's own answer beside it, whose act scan lays on the node's answer; it is null on every
// other arm.
var queries = statementsOf(func(reader readerFlags) string { return presentQuery(reader, "", sourceFilter{}) })

// asOfQueries are queries as of the position whose event id is $4 (itemSources), which ListAsOf reads
// at the position it hands out, $5 being the posts that receipts after it name (movedPostsQuery).
var asOfQueries = statementsOf(func(reader readerFlags) string { return presentQuery(reader, "$4", asOfFilter) })
