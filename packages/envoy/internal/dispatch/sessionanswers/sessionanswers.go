// Package sessionanswers is the read model of what people wrote that Dispatch addressed to one
// session: the read of GET /api/v1/agents/{session_id}/answers and of GET
// /api/v2/agents/{session_id}/answers alike (List), which the outbox's tests read back through
// too. It lists an item from the rows of event_recipients: those that a marked event's write
// records at its commit, those that the outbox's lookup path records for an event with no mark once
// a copy reached the session, and those that the catch-up pass records for an event that an older
// build wrote or published. It lists it from the commit of its write by the delivery intents that a
// mention's or a message's own write commits to the session, until an attempt's receipt decides
// them, a message's through a Retry in another mode (attemptKind.unsettled). The
// read finds the session's rows in the window through the partial index event_recipients_session,
// keyed by the addressee and the event's time, so it reads no row of another session and no row
// before the window (query). List reads the list the current state decides; a read that hands out a
// cursor reads it as of its position (ListAsOf), and an after read (Changes) answers what changed in
// that list since an earlier read's position, rendering the items that changed as List renders
// them.
package sessionanswers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// declinedResolution is the SQL predicate, on a resolution the events carry, that holds for an
// ask a person declined to answer (model.AskResolutionDeclined).
const declinedResolution = `resolution->>'kind' = '` + model.AskResolutionDeclined + `'`

// ownsAsk is the SQL predicate, on the ask that the alias a names, that holds when the session $1
// owns that ask: it wrote the ask (asks.author) or follows it, read through the primary
// key of its followers (ask_id, session_id). It is false, never null, where a is null: a comment outside an
// ask's thread.
const ownsAsk = `((a.author->>'kind' = 'session' and a.author->>'id' = $1) is true
	       or exists (select 1 from ` + askrows.FollowersUnchecked + ` f where f.ask_id = a.id and f.session_id = $1))`

// recipientsArm is the select of S1 (reached_by_destination): the event of each row of
// event_recipients that addresses the session $1 as a session, of a person's event of the five
// types created since the window's start $2, by its type, the id its payload names and the
// resolution an ask.resolved carries. Its tests of the row repeat the predicate of
// event_recipients_session (a session's row of a person's words) and name both of its keys, the
// addressee and the event's time, so the planner reads the session's rows in the window from that
// index alone and each row's event by its primary key. The row alone holds the arm's tests of the
// event: person_words holds that the event is a person's of the types of
// model.PersonWordsEventTypesSQL, and event_at holds its created_at, as each writer of a row
// computes them from the event. A test of the event's actor and type as well would name the
// predicate of events_person_words_with_declines, which the planner prices far below the events
// it holds (no statistics hold actor->>'kind'), so it would read every person's event through
// that index and look up each one's rows, rather than read the session's rows and their events.
// A row the write wrote at the event's commit counts from that commit. At the present a row the
// outbox's lookup path or the catch-up pass wrote counts from its own write,
// since each records a copy that reached the session: the lookup path writes a session's row once
// its copy reached the session (outbox.recordBatch), and the catch-up pass one for each session
// subject an older build's outbox recorded as reached. Such rows never leave the list, so the arm
// reads them whatever the position; an answer or a decline does leave it, so as of a position, an
// event id bound that is not empty, the arm reads one only of an event at or below it (ListAsOf). At
// a cut ($3, atCut) the events shadow holds the event by the cut: a row written at the commit counts
// then, and any other row only where the event was published by the cut, whenever the row was
// written. The arm bounds event_at by the cut too, since the planner does not carry the shadow's
// bound on created_at onto it.
func recipientsArm(atCut bool, bound string) string {
	arm := `
		select e.type, e.payload->>'id' as id, e.payload->'resolution' as resolution
		from event_recipients r
		join events e on e.id = r.event_id
		where r.addressee_kind = '` + model.RecipientKindSession + `' and r.person_words
		  and r.addressee = $1 and r.event_at >= $2`
	if atCut {
		return arm + ` and r.event_at <= $3::timestamptz
		  and (r.at_commit or (select case when d.id is not null then d.published_at else e.published_at end
		      from (select 1) one left join event_delivery_state d on d.id = e.id) <= $3::timestamptz)`
	}
	if bound == "" {
		return arm
	}
	return arm + `
		  and ` + answerBound("e", bound)
}

// answerBound is the SQL predicate, on the event that the alias event names, that holds of an
// event of any type the list reads whatever its position, and of an answer's or a decline's event
// only where its id is at or below the position's event id bound.
func answerBound(event, bound string) string {
	return `(` + event + `.type not in ('ask.answered', 'ask.resolved') or ` + event + `.id <= ` + bound + `)`
}

// personWords is the SQL predicate, on the event e, of a person's event of a type that carries a
// person's words to a session (model.PersonWordsEventTypesSQL).
const personWords = `e.actor->>'kind' = 'user'
		  and e.type in ` + model.PersonWordsEventTypesSQL

// pendingIntents is the select of the SQL list columns from the delivery intents i to the session $1
// (target session:<id>), of a kind the SQL predicate postKind holds of i.post_kind, that were
// created since an hour before the window's start $2 by their post's own write (ownWrite) and that
// still list their post at the position (attempt.unsettled), read through
// delivery_intents_session_target (target, created_at), or narrowed by filter, a condition
// appended to its where clause (sourceFilter). As of a position, an event id bound that is not
// empty, an intent counts where its post's event is at or below it (ownWrite), and at a cut ($3,
// atCut) where it was created by the cut.
func pendingIntents(columns, postKind string, attempt attemptKind, atCut bool, filter, bound string) string {
	createdByTheCut, own := "", ownWrite(bound)
	if atCut {
		createdByTheCut, own = ` and i.created_at <= $3::timestamptz`, ownWrite("")
	}
	return `select ` + columns + `
		from delivery_intents i
		where i.target = 'session:' || $1 and ` + postKind + `
		  and i.created_at >= ` + deliveredSince + createdByTheCut + own + `
		  and ` + attempt.unsettled(atCut, bound) + filter
}

// ownWrite holds the delivery intents i to those their post's own write committed, and, where
// bound is not empty, whose event is at or below the event id bound: a comment's create, or the
// edit that adds a mention, and a message's or a broadcast copy's create, each of which inserts the
// intent beside the event it appends, in one transaction, naming that event (api's
// QueueLatestEventDeliveryIntent), so the intent shares the event's created_at, that transaction's
// now(). A Retry's intent names the post's first event, which an earlier transaction wrote, and the
// outbox adopts an older build's attempt in a transaction of its own, so neither passes: their item
// is listed once their attempt is taken, as every taken attempt is. At a cut, events is the events
// shadow, which holds the event of each intent created by the cut. The event's created_at is read
// by events_pkey in a subquery of its own and compared outside it: with both columns tested
// inside, the planner reads the event through events_created_at instead, and with the bound on
// i.event_id, it reads delivery_intents through delivery_intents_event_id.
func ownWrite(bound string) string {
	condition := `own_write.id = i.event_id`
	if bound != "" {
		condition += ` and own_write.id <= ` + bound
	}
	return `
		  and i.created_at = (select own_write.created_at from events own_write where ` + condition + `)`
}

// MessageReplacedUntried is the error of a message's attempt that a Retry in another mode replaced
// and that Dispatch never tried to send, as model.MessageSupersededByModeChange is that of one it may
// have sent. Its words are a stored format too.
const MessageReplacedUntried = "not sent: replaced by a retry in another mode"

// MessageReplacedErrors are both errors of an attempt that a Retry in another mode replaced: the
// message is still on its way, by a later attempt, so the answers list keeps it.
var MessageReplacedErrors = []string{model.MessageSupersededByModeChange, MessageReplacedUntried}

// MessageReplacedError is the one of MessageReplacedErrors for an attempt that Dispatch never tried
// to send (untried), or may have sent.
func MessageReplacedError(untried bool) string {
	if untried {
		return MessageReplacedUntried
	}
	return model.MessageSupersededByModeChange
}

// attemptKind is what the list reads of the delivery attempts of one kind of post: receipt, the
// type of their receipt event; posts, the table of the posts, and attempts, that of their
// attempts, whose column post holds the post's id; keyedByTarget, whether an attempt's key holds
// its target, as a mention's (comment_id, target, attempt) does and a message's (message_id,
// attempt) does not; and superseded, the errors of an attempt that a Retry in another mode replaced
// with a later one, which leaves the post on its way, or none for a kind that has no such error.
type attemptKind struct {
	receipt, posts, attempts, post string
	keyedByTarget                  bool
	superseded                     []string
}

var (
	mentionAttempts = attemptKind{
		receipt: "comment.delivery", posts: "comments", attempts: "comment_deliveries", post: "comment_id", keyedByTarget: true,
	}
	// A broadcast copy is a message of its own, which its intent names as the post.
	messageAttempts = attemptKind{
		receipt: "message.delivery", posts: "messages", attempts: "message_deliveries", post: "message_id",
		superseded: MessageReplacedErrors,
	}
)

// unsettled is the SQL predicate that the intent i of a post's own write still lists its post: its
// attempt has no receipt, or, of a kind with superseded, its receipt and each later attempt's is
// a superseded one. So it lists the post from the write's commit until an attempt's receipt
// decides the post's delivery: once an attempt is taken, the arm of the attempts lists the post,
// and once a receipt says that one failed, nothing does. Every writer of an attempt but one commits
// its new state with its receipt (comment.delivery, message.delivery), an event that names the
// post. The exception is an attempt that the relay ends as failed past its bound, because its rows
// cannot be read (api's endUnreadableIntent). It has no receipt, so a read as of a bound and a read
// at a cut go on listing its post, and a read of the attempts' states now does not. The test is of
// the attempts, never of the intent, which can settle with no event after another writer's receipt
// (api's SettleRelayIntent).
//
// As of the event id bound, where it is not empty, the receipts at or below it say which attempts
// had settled, whatever the attempts' states are now, each attempt's newest receipt its own. With
// no bound the attempts' states now say it, and at a cut (atCut) their shadow's: it holds the empty
// string as the state of an attempt that no receipt, and no reply that answered it, dates at the
// cut (asof's commentDeliveriesShadow and messageDeliveriesShadow).
//
// A mention's attempt is read by its primary key, and its state compared outside that read: with
// the comparison inside, as an exists, the planner reads the whole of the partial index of pending
// attempts, comment_deliveries_pending, for each intent. The order and the offset keep the read of
// a message's attempts a walk along their primary key: without them the planner reads every
// attempt of the table where a message holds many.
func (k attemptKind) unsettled(atCut bool, bound string) string {
	open := model.DeliveryStatePending
	if atCut {
		open = ""
	}
	asOfBound := bound != "" && !atCut
	if len(k.superseded) == 0 {
		if asOfBound {
			return `not exists (select from ` + k.receipts("settled_receipt", "i.post_id::text", "i.target", "i.attempt::text", bound) + `)`
		}
		return `(select own_attempt.state from ` + k.attempts + ` own_attempt
			where own_attempt.` + k.post + ` = i.post_id and own_attempt.target = i.target and own_attempt.attempt = i.attempt) = '` + open + `'`
	}
	replaced := func(failure string) string {
		return `coalesce(` + failure + ` in ('` + strings.Join(k.superseded, "', '") + `'), false)`
	}
	settled := `select walked.attempt = i.attempt as own,
			       walked.state = '` + model.DeliveryStateFailed + `' and ` + replaced("walked.error") + ` as superseded
			from (
				select attempt, state, error from ` + k.attempts + ` settled_attempt
				where settled_attempt.` + k.post + ` = i.post_id
				order by attempt offset 0
			) walked
			where walked.state <> '` + open + `'`
	if asOfBound {
		settled = `select distinct on (settled_receipt.payload->>'attempt') settled_receipt.payload->>'attempt' = i.attempt::text as own,
			       settled_receipt.payload->>'state' = '` + model.DeliveryStateFailed + `' and ` + replaced("settled_receipt.payload->>'error'") + ` as superseded
			from ` + k.postReceipts("settled_receipt", "i.post_id::text") + ` and settled_receipt.id <= ` + bound + `
			order by settled_receipt.payload->>'attempt', settled_receipt.id desc`
	}
	return `(
			select not coalesce(bool_or(own), false) or bool_and(superseded)
			from (
				` + settled + `
			) settled_attempts)`
}

// postReceipts is the from item and where clause, under the alias alias, of the receipts of the
// kind of the post that the SQL expression post (text) names, as their payloads carry it. They are
// read through events_delivery_receipts (migration 20261224210000) by the post, and by the id
// where the caller bounds it, whose predicate the where clause states.
func (k attemptKind) postReceipts(alias, post string) string {
	return `events ` + alias + `
			where ` + alias + `.type = '` + k.receipt + `' and ` + receiptPost(alias) + ` is not null
			  and ` + receiptPost(alias) + ` = ` + post
}

// receipts is the from item and where clause, under the alias alias, of the receipts at or below
// the event id bound of the attempt that the SQL expressions post, target and attempt key, each
// as its receipt's payload carries it (text), target read only of a kind keyed by it
// (postReceipts).
func (k attemptKind) receipts(alias, post, target, attempt, bound string) string {
	from := k.postReceipts(alias, post) + ` and ` + alias + `.payload->>'attempt' = ` + attempt
	if k.keyedByTarget {
		from += ` and ` + alias + `.payload->>'target' = ` + target
	}
	return from + ` and ` + alias + `.id <= ` + bound
}

// takenAt is the SQL predicate that holds where the attempt that the SQL expressions post, target
// and attempt key (text, as its receipts carry them) was taken for the session $1 as of the event
// id bound: its latest receipt at or below bound is sent, or queued for a session that is not
// running, and names the session.
func (k attemptKind) takenAt(post, target, attempt, bound string) string {
	return `exists (
			select from (
				select attempt_receipt.payload->>'state' as state, attempt_receipt.payload->>'session_id' as session_id
				from ` + k.receipts("attempt_receipt", post, target, attempt, bound) + `
				order by attempt_receipt.id desc limit 1
			) attempt_at_bound
			where attempt_at_bound.state in ` + model.DeliveryTakenStatesSQL + ` and attempt_at_bound.session_id = $1)`
}

// movedAttempt is the SQL predicate that a receipt after the position names the attempt that the
// SQL expressions post, target and attempt key (text), as moved_attempts holds it (movedAttempts).
func (k attemptKind) movedAttempt(post, target, attempt string) string {
	condition := `moved.type = '` + k.receipt + `' and moved.post = ` + post + ` and moved.attempt = ` + attempt
	if k.keyedByTarget {
		condition += ` and moved.target = ` + target
	}
	return `exists (select from moved_attempts moved where ` + condition + `)`
}

// takenAtBound is the select of the posts of the kind that a receipt after the event id bound names
// (moved_attempts) and that an attempt took for the session $1 as of bound, each attempt by its own
// key: an attempt such a receipt names counts where its latest receipt at or below bound took it
// (takenAt), and any other attempt of the post where it is taken for the session now, read by the
// post's id, which its own table gives for the id as text, along the attempts' primary key. A
// receipt of one attempt says nothing of another's state, which can have changed with no receipt
// (a reply that takes a role's kept copy for its holder): the other attempt is in its state of now.
// The offsets and the order keep that read a walk of each moved post's attempts along the primary
// key: pulled up into a join, the planner reads every attempt of the session through its index on
// session_id, and unordered, every attempt of the table where a post holds many.
func (k attemptKind) takenAtBound(bound string) string {
	key := "attempt"
	if k.keyedByTarget {
		key = "target, attempt"
	}
	return `select moved_attempt.post from moved_attempts moved_attempt
		where moved_attempt.type = '` + k.receipt + `'
		  and ` + k.takenAt("moved_attempt.post", "moved_attempt.target", "moved_attempt.attempt", bound) + `
		union
		select moved_post.post
		from (select distinct post from moved_attempts where type = '` + k.receipt + `') moved_post
		where exists (
			select from (
				select ` + key + `, session_id, state from ` + k.attempts + ` unmoved_attempt
				where unmoved_attempt.` + k.post + ` = (select unmoved_post.id from ` + k.posts + ` unmoved_post where unmoved_post.id::text = moved_post.post)
				order by ` + key + ` offset 0
			) unmoved
			where unmoved.session_id = $1 and unmoved.state in ` + model.DeliveryTakenStatesSQL + `
			  and not ` + k.movedAttempt("moved_post.post", "unmoved.target", "unmoved.attempt::text") + `
			offset 0)`
}

// failedCommandAt is the SQL predicate that the accepted attempt of a command, which the SQL
// expressions post and attempt key (text) and whose command_outcome_at is the expression outcomeAt,
// had failed with an outcome or stopped as of the event id bound: its latest receipt at or below
// bound is failed, and that receipt's error is the stopped one or the attempt's outcome dates at or
// before that receipt. The session's failure records its outcome in the transaction that commits
// its receipt, and both take that transaction's now() (api's answerMessageDelivery), so an outcome
// dated after the receipt is one a later write recorded, which the attempt did not hold when that
// receipt failed it.
func failedCommandAt(post, attempt, outcomeAt, bound string) string {
	return `coalesce((
			select command_receipt.payload->>'state' = 'failed'
			       and (` + outcomeAt + ` <= command_receipt.created_at or command_receipt.payload->>'error' = '` + stoppedBeforeCommand + `')
			from ` + messageAttempts.receipts("command_receipt", post, "", attempt, bound) + `
			order by command_receipt.id desc limit 1), false)`
}

// receiptPost is the SQL expression, on the receipt event that the alias receipt names
// (comment.delivery or message.delivery), of the post its attempt delivers, which
// events_delivery_receipts keys.
func receiptPost(receipt string) string {
	return `coalesce(` + receipt + `.payload->>'comment_id', ` + receipt + `.payload->>'message_id')`
}

// query reads, in one statement, every item a person wrote that Dispatch addressed to the session
// $1 since $2, of those the viewer $3 may read (access.VisibilityArgument), as the current state
// decides it: each attempt and each ask by its state now, at no position in the log (itemSources).
// Its three sources:
//
//   - S1 (reached_by_destination, recipientsArm): events a person wrote of a type that carries a
//     person's words to a session - ask.answered, comment.created, message.created,
//     message.answered (a reply to a message) and ask.resolved, of which the list takes the
//     declines alone (an ask a person chose not to answer) - created since the window's start,
//     of which event_recipients holds a row that addresses the session: the route, claimant,
//     credit, author, follower and answer-party rows the write records at the event's commit,
//     and the rows the outbox's lookup path records for an event with no mark once the
//     session's copy reached the session and those the catch-up pass records for an event an
//     older build wrote or published, each of which records a copy that reached the session. A
//     role's row names no session, so the list never holds what an issue's role: route
//     delivered. A row is listed from its write, whatever then becomes of the event's copies: an
//     item whose copy the outbox could not send after the write's commit is still the session's
//     to read. The arm reads the session's rows in the window through event_recipients_session,
//     partial on a session's rows of a person's words and keyed by (addressee, event_at), and each
//     row's event through events_pkey, so it reads no row of another session, none before the
//     window and none it cannot list.
//   - S2 (message_ids' second and third arms): the session's message deliveries the listener
//     took: targeted messages, direct or on an issue, and broadcast copies. `sent` is one it
//     handed to the running session, `queued` one it stored for a session that is not running
//     and hands over when it runs again (api/conversations/envoy_resolve.go, deliveryOutcome); both are words a
//     person wrote that reach the session, so both are read (model.DeliveryTakenStatesSQL). It is
//     an index-only scan of message_deliveries_session_taken (20261114081435, which replaced
//     0147's message_deliveries_session_created), whose predicate holds both states and which
//     carries `state` beside message_id: Postgres drops a predicate's clause from a scan only
//     where it can prove it, and over two states it keeps the arm's own state test, which the
//     carried column answers from the index. message_id is the one column the arm returns, so a
//     cached generic plan chooses it over message_deliveries_session (0051, session_id alone)
//     too. Beside the deliveries, the message intents to the session (post kinds message and
//     broadcast) that the message's own write committed and no attempt's receipt has decided
//     (pendingIntents, attemptKind.unsettled): from the write's commit until the attempt's
//     receipt, and through a Retry in another mode until a later attempt's. Readers that declare
//     commandOutcomes also list failed accepted commands with an explicit outcome or the exact
//     stopped receipt. Their failed_receipt_ids arm reads session-authored failures through
//     events_session_failed_message_deliveries. Other readers omit this source.
//   - S3 (mentioned): the session's comment deliveries the listener took, a mention's
//     (comment_deliveries_session, 0146), by the same two states, and the mention intents to the
//     session that the comment's create, or the edit that added the mention, committed, while their
//     attempts are pending (pendingIntents).
//
// A delivery row's created_at, and an intent's, is its transaction's now(), which for a first
// attempt can precede the comment's or message's own clock_timestamp() created_at by as long as
// that transaction ran, so the window is applied to the comment or message and not to its
// delivery. Each delivery arm and each intent arm still reads only the session's rows created
// since an hour before the window, a range of its index on (session_id, created_at desc) or on
// (target, created_at), so a long-lived session's earlier deliveries - a session that receives
// every broadcast copy holds tens of thousands - are not read on every request: a delivery of an
// item in the window was created in or after the transaction that wrote the item, and no such
// transaction runs for an hour.
//
// Each source names a row by its id, and each kind's ids are a set, so an item reached several ways
// is one row. Every row is then read at its current words: an ask's current answer as every read
// of an answer shows it (R3, askrows.NodeAnswerJSONOf) - the answer its node holds on an ask it holds
// answered, null on an ask it holds otherwise, and the row's own answer where the row names no
// node, its answer's one record - when that answer's own time is in the window; a comment or
// message's current body, with its edit time and deletion mark. The answer is read in the
// statement rather than through the decoder every reader in Go
// shares (asks.NodeAnswer), since the window and the order take its time (the answer arm's
// `(a.answer->>'at')::timestamptz`), whose cast refuses an answered_at that is no time and so
// fails the read as that decoder fails it. A decline is read from its ask.resolved event, of which
// event_recipients holds a row that addresses the session. The asks row supplies the question,
// owner and whether the session owns the ask. The read excludes agent and system posts. IDs are
// compared as text through the asks_id_text, comments_id_text and messages_id_text indexes, so an
// event with a non-UUID payload ID cannot fail the read.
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
//
// targeted, on the message arm, holds where the message has a target (m.target is not null),
// whatever that target names. Neither the write's rows of event_recipients nor the outbox give a
// message that has a target a route, claim or author copy (outbox.eventDestinations), so such a
// message reaches a session only through a delivery attempt to it, or that attempt's intent,
// which S2 lists: a person's direct message, a message on an issue sent to the session, a message
// sent to a role the session holds (role:<name>), which the attempt resolved to the role's holder,
// a person's reply that continues any of those threads, which takes its root's target (api's
// CreateStoredMessage), and a broadcast copy, whose target is its recipient (api's
// broadcasts.go). A failed command that a receipt lists (failed_receipt_ids) is a direct Send to
// the session, so it holds there too. The test reads a column of the row the arm already reads
// rather than one more probe of message_deliveries. It is false on every other row: a message
// with no target, which reached the session only through its issue's route, its claim or its
// author route, and every answer, comment and decline.
var query = presentQuery(false, "", sourceFilter{})
var commandQuery = presentQuery(true, "", sourceFilter{})

// asOfQuery is query as of the position whose event id is $4 (itemSources), which ListAsOf reads at
// the position it hands out, $5 being the posts that receipts after it name (movedPostsQuery).
var asOfQuery = presentQuery(false, "$4", asOfFilter)
var commandAsOfQuery = presentQuery(true, "$4", asOfFilter)

// asOfFilter holds asOfQuery's moved attempts to the posts $5 (movedAttempts), and narrows nothing
// else.
var asOfFilter = sourceFilter{movedPosts: "$5::text[]"}

// presentQuery is query, with failed commands where commandOutcomes, as of the event id bound where
// bound is not empty, its sources narrowed by filter.
func presentQuery(commandOutcomes bool, bound string, filter sourceFilter) string {
	return `
	with ` + access.LimitedPeopleCTE + `, reached_by_destination as (` + recipientsArm(false, bound) + `
	), ` + itemSources(presentAnswerEvents, commandOutcomes, false, filter, bound) + itemRows("$3", false, bound) + itemOrder
}

// cutQuery is query at the cut $3, of what the viewer $4 may read. The events shadow supplies the
// upper created_at bound of S1's events, and a row of event_recipients counts as recipientsArm
// counts it at a cut: a row the write wrote at the commit dates itself by its event, and every
// other row by its event's publish. The intents count as pendingIntents counts them at a cut, and
// the deliveries the listener took as their shadows give them. answer_events reads the answered
// asks' events at the cut $3 (cutAnswerEvents), and the arms of the deliveries the listener took
// build the attempts on the session's posts alone (cutSources).
var cutQuery = queryAtCut(false)
var commandCutQuery = queryAtCut(true)

func queryAtCut(commandOutcomes bool) string {
	return `
	with ` + access.LimitedPeopleCTE + `, reached_by_destination as (` + recipientsArm(true, "") + `
	), ` + itemSources(cutAnswerEvents, commandOutcomes, true, cutSources, "") + itemRows("$4", true, "") + itemOrder
}

var cutSources = sourceFilter{
	mentions: ` and cd.comment_id = any(array(` +
		asof.PostsAttemptedTo("comment_deliveries", "comment_id", "$1", deliveredSince, "$3::timestamptz") + `))`,
	deliveries: ` and md.message_id = any(array(` +
		asof.PostsAttemptedTo("message_deliveries", "message_id", "$1", deliveredSince, "$3::timestamptz") + `))`,
}

const deliveredSince = `$2 - interval '1 hour'`

// presentAnswerEvents is the from item and the where clause of answer_events at the present: the
// ask.answered events of the asks answer_ids lists, read by their type and their payload id
// through events_ask_payload_id.
const presentAnswerEvents = `events e
		where e.type = 'ask.answered' and e.payload->>'id' in (select id from answer_ids)`

// cutAnswerEvents is the from item and the where clause of answer_events at the cut $3 (cutQuery):
// the events of the asks answer_ids lists from asof.AskEventsAtCut, the type tested outside it.
// query keeps presentAnswerEvents, since only a read at a cut may take events_ask_state (migration
// 20261120004316).
var cutAnswerEvents = asof.AskEventsAtCut(`array(select id from answer_ids)`, `$3::timestamptz`) + `
		where e.type = 'ask.answered'`

// itemSources lists the items of each source of query, asOfQuery and cutQuery, answerEvents being
// the from item and the where clause of answer_events (presentAnswerEvents or cutAnswerEvents),
// atCut whether the sources read at the cut $3, and each delivery and intent arm narrowed by filter
// (sourceFilter). Only readers that can mark commands include failed receipts.
//
// At the present with no bound the list is the one the current state decides (query): an attempt
// the listener took counts where it is taken for the session now, read through
// comment_deliveries_session or message_deliveries_session_taken, a post's own intent while no
// attempt has decided it (pendingIntents), an answer where the ask's node holds one now (itemRows),
// and a decline and a failed receipt in the window. No arm reads an attempt's receipts or the
// events after a position: Postgres prices a generic plan's read of events above an id it does not
// know at a third of the log, so with such an arm it plans the statement afresh on every run.
//
// Where bound is not empty the list is the list as of the position whose event id is bound, from
// events at or below it alone, whatever happened after it: each source that leaves the list is read
// as the events at or below bound decide it. A post's own intent counts while no receipt by then
// had decided it (pendingIntents). An attempt the listener took counts where it was taken for the
// session as of bound, whatever its state is now. A change of an attempt commits its receipt beside
// it, so the arm reads the attempts that receipts after bound name (moved_attempts, movedAttempts):
// a post none of whose attempts such a receipt names counts where an attempt of it is taken now,
// read through comment_deliveries_session or message_deliveries_session_taken, and a post one of
// whose attempts one names counts by each attempt's own state at bound (attemptKind.takenAtBound).
// An answer counts where the ask's latest answer or resolution by then is an answer (answer_ids),
// read through events_ask_payload_id, whose time answer_at the after read's reach holds to the
// window; a decline, and a failed receipt, where its event is at or below bound. Rows of
// event_recipients never leave the list and count whatever the position (recipientsArm).
func itemSources(answerEvents string, commandOutcomes, atCut bool, filter sourceFilter, bound string) string {
	failedReceipts := `select null::text as id where false`
	if commandOutcomes {
		failedReceipts = failedReceiptIDs(filter.failedMessages, bound)
	}
	mentionsTaken := `
		select cd.comment_id::text as id
		from comment_deliveries cd
		where cd.session_id = $1 and cd.state in ` + model.DeliveryTakenStatesSQL + ` and cd.created_at >= ` + deliveredSince + filter.mentions
	// A Retry's own intent holds the mode of the attempt it opened, which at a cut nothing else does.
	pendingDelivery := `i.delivery`
	if atCut {
		pendingDelivery = `(select newest.delivery from delivery_intents newest
			where newest.post_kind = i.post_kind and newest.post_id = i.post_id and newest.target = i.target
			  and newest.created_at <= $3::timestamptz
			order by newest.attempt desc limit 1)`
	}
	messagesTaken := `
		select md.message_id::text as id
		from message_deliveries md
		where md.session_id = $1 and md.state in ` + model.DeliveryTakenStatesSQL + `
		  and md.created_at >= ` + deliveredSince + filter.deliveries
	answers := `answer_ids as (
		select distinct id, null::text as answer_at, null::text as answer_by from reached_by_destination where type = 'ask.answered'
	)`
	moved := ""
	if !atCut && bound != "" {
		mentionsTaken += `
		  and not exists (select from moved_attempts moved where moved.type = 'comment.delivery' and moved.post = cd.comment_id::text)
		union
		` + mentionAttempts.takenAtBound(bound)
		messagesTaken += `
		  and not exists (select from moved_attempts moved where moved.type = 'message.delivery' and moved.post = md.message_id::text)
		union
		` + messageAttempts.takenAtBound(bound)
		// The ask's state events are aggregated rather than ordered and limited: with a limit the
		// planner walks events_pkey down from the bound through every event until one of the ask's.
		answers = `answer_ids as (
		select x.id, latest.answer_at, latest.answer_by
		from (select distinct id from reached_by_destination where type = 'ask.answered') x
		cross join lateral (
			select (array_agg(state_event.type order by state_event.id desc))[1] as type,
			       (array_agg(state_event.payload->'answer'->>'at' order by state_event.id desc))[1] as answer_at,
			       (array_agg(state_event.payload->'answer'->>'user' order by state_event.id desc))[1] as answer_by
			from events state_event
			where state_event.type in ('ask.answered', 'ask.resolved') and state_event.payload->>'id' = x.id
			  and state_event.id <= ` + bound + `
		) latest
		where latest.type = 'ask.answered'
	)`
		moved = movedAttempts(filter.movedPosts, bound)
	}
	return moved + `mentioned as (` + mentionsTaken + `
		union
		` + pendingIntents(`i.post_id::text`, `i.post_kind = '`+model.IntentPostComment+`'`, mentionAttempts, atCut, filter.mentionIntents, bound) + `
	), ` + answers + `, answer_events as materialized (
		select e.payload->>'id' as id, e.actor, e.payload->'answer' as answer
		from ` + answerEvents + `
	), decline_ids as (
		-- A decline carries its own words, so the arm keeps the resolution the event recorded.
		-- An ask holds at most one decline: a resolved ask is not resolved again
		-- (usecases/asking), and the only resolutions anything takes back are the retraction a
		-- document's settlement wrote when the block left (docs.settlementRetraction) and the
		-- withdrawal an issue's close wrote, which its reopen undoes - never a decline. The
		-- distinct on is what holds the list to one item per ask, the latest decline of it,
		-- whatever the events hold.
		select distinct on (id) id, resolution
		from reached_by_destination
		where type = 'ask.resolved' and ` + declinedResolution + `
		order by id, (resolution->>'at')::timestamptz desc
	), comment_ids as (
		select id, bool_or(m) as mentioned
		from (
			select id, false as m from reached_by_destination where type = 'comment.created'
			union all
			select id, true from mentioned
		) s
		group by id
	), message_ids as (
		select id, max(delivery) as pending_delivery
		from (
			select id, null::text as delivery from reached_by_destination where type in ('message.created', 'message.answered')
			union all
			select id, null from (` + messagesTaken + `
			) taken_messages
			union all
			` + pendingIntents(`i.post_id::text, `+pendingDelivery, `i.post_kind in ('`+model.IntentPostMessage+`', '`+model.IntentPostBroadcast+`')`, messageAttempts, atCut, filter.messageIntents, bound) + `
		) s
		group by id
	), failed_receipt_ids as (
		` + failedReceipts + `
	)`
}

// failedReceiptIDs is the select of failed_receipt_ids: the messages that a failed receipt the
// session $1 wrote (message.delivery) names, of which itemRows lists those whose accepted attempt
// had failed with an outcome or stopped. Where messages is empty, as every full read's is, it reads
// the session's failed receipts created since an hour before the window's start $2 through
// events_session_failed_message_deliveries, keyed by the session and the time, and those at or
// below the event id bound where bound is not empty. Where messages, a text[] expression, names the
// messages an after read touched, it reads each one's receipts at or below bound through
// events_delivery_receipts, so its cost follows the touched messages whatever start its caller
// passes: from the reach's start, -infinity (unbounded), a read of the session's index would take
// every failed receipt the session ever wrote. The offset keeps that read a lookup of each
// message's receipts: with the tests of the session and the state inside it, its where clause
// implies the predicate of events_session_failed_message_deliveries, which the planner can read by
// the session alone instead.
func failedReceiptIDs(messages, bound string) string {
	if messages == "" {
		ids := `select distinct e.payload->>'message_id' as id
		from events e
		where e.actor->>'kind' = 'session' and e.actor->>'id' = $1
		  and e.created_at >= ` + deliveredSince + `
		  and e.type = 'message.delivery' and e.payload->>'state' = 'failed'`
		if bound != "" {
			ids += ` and e.id <= ` + bound
		}
		return ids
	}
	return `select failed_message.id
		from unnest(` + messages + `) failed_message(id)
		where exists (
			select from (
				select failed_receipt.actor, failed_receipt.payload->>'state' as state
				from ` + messageAttempts.postReceipts("failed_receipt", "failed_message.id") + ` and failed_receipt.id <= ` + bound + `
				offset 0
			) failure
			where failure.state = 'failed' and failure.actor->>'kind' = 'session' and failure.actor->>'id' = $1)`
}

// sourceFilter narrows the delivery and intent arms of itemSources, each to a condition appended to
// its where clause: mentions to the mention arm's comment_deliveries cd, deliveries to the message
// arm's message_deliveries md, and mentionIntents and messageIntents to the pending intents i of the
// mention arm and of the message arm; movedPosts, a text[] expression of the posts whose attempts
// moved after the position the arms read (movedAttempts), which a read as of a position needs; and
// failedMessages, a text[] expression of the messages whose failed receipts the arms read
// (failedReceiptIDs). query takes the zero value, which narrows nothing; cutQuery narrows the two
// delivery arms to the posts with an attempt to the session (cutSources), so a read at a cut builds
// no attempt on another post; asOfQuery names only the moved posts (asOfFilter); and an after read
// narrows each arm to the items it touched (touchedFilter).
type sourceFilter struct {
	mentions, deliveries, movedPosts, failedMessages, mentionIntents, messageIntents string
}

// movedAttempts is the CTE moved_attempts: each delivery attempt of a post the text[] expression
// posts names that a receipt after the event id bound names, by the receipt's type, post, target and
// attempt as its payload carries them. A full read as of a position passes the posts that receipts
// after it name (movedPostsQuery), and an after read the posts it touched. It reads each post's
// receipts after bound through events_delivery_receipts, from the post and bound on, so its cost
// follows the posts whatever the log holds above bound, as it does while an open event writer holds
// an after read's horizon below the events its snapshot sees, and a cached generic plan prices the
// posts as an array's few, not as the events above a position it does not know, which it prices at
// a third of the log. The bound is a comparison of the index's whole key, which events_pkey cannot
// answer, and the offset keeps the read one lookup for each post: as a join, the planner reads the
// whole index where it holds few receipts, or the events above bound along events_pkey where it
// prices them few.
func movedAttempts(posts, bound string) string {
	return `moved_attempts as (
		select distinct r.type, moved_post.id as post, r.payload->>'target' as target, r.payload->>'attempt' as attempt
		from unnest(` + posts + `) moved_post(id)
		cross join lateral (
			select r.type, r.payload from events r
			where r.type in ('comment.delivery', 'message.delivery') and ` + receiptPost("r") + ` is not null
			  and ` + receiptPost("r") + ` = moved_post.id and (` + receiptPost("r") + `, r.id) > (moved_post.id, ` + bound + `)
			offset 0
		) r
	), `
}

// movedPostsQuery reads the posts that receipts after the event id $1 name, as they carry them
// (receiptPost), along events_pkey from $1 to the newest event the snapshot sees: at a full read's
// position, the horizon api proved after the request began (SinceHorizon), they are the few events
// committed while the read ran. ListAsOf runs it under its generic plan (listAsOfPlan), and both
// ends bound the range so that plan prices it as a small share of the log and reads events_pkey:
// bounded below alone, it would price a third of the log. The receipt tests sit outside the scan,
// whose offset keeps them there: inside it they name the predicate of events_delivery_receipts,
// which the planner then picks for the id range, though id is not its first key.
var movedPostsQuery = `
	select coalesce(array_agg(distinct receipt.post), '{}')
	from (
		select after_bound.type, ` + receiptPost("after_bound") + ` as post
		from events after_bound
		where after_bound.id > $1 and after_bound.id <= (select max(newest.id) from events newest)
		offset 0
	) receipt
	where receipt.type in ('comment.delivery', 'message.delivery') and receipt.post is not null`

// The accept route already checks the thread root. For an unaccepted reply, look up its ancestors
// by message ID before treating it as a direct Send; a broadcast thread is not a direct Send.
const directCommandThread = `exists (
		with recursive ancestors as (
			select p.in_reply_to, p.target, p.broadcast_id
			from messages p where p.id = m.in_reply_to
			union all
			select p.in_reply_to, p.target, p.broadcast_id
			from messages p join ancestors a on p.id = a.in_reply_to
		)
		select from ancestors
		where in_reply_to is null and target = 'session:' || $1 and broadcast_id is null
	)`

func issueOwnerJoin(post string, atCut bool) string {
	key := post + ".issue_key"
	join := "\n\tleft join issues i on i.key = " + key
	if atCut {
		// The issue's project does not change. If no state event supplies an issue at the cut,
		// read only its project from the current row, not the issue's present title.
		join += `
	left join lateral (
		select project_key from public.issues where i.key is null and key = ` + key + ` offset 0
	) current_issue on true`
	}
	return join
}

func postOwnerJoins(post, logins, viewer string, atCut bool) string {
	id := post + ".artifact_id"
	join := issueOwnerJoin(post, atCut) + "\n\tleft join artifacts ar on ar.id = " + id
	if atCut {
		join += `
	left join lateral (
		select project_key, session_id from public.artifacts where ar.id is null and id = ` + id + ` offset 0
	) current_artifact on true`
	}
	project, session := postOwner(atCut)
	return join + outOfSightJoin(project, session, viewer) + loginJoin(logins, project, viewer)
}

func outOfSightJoin(project, session, viewer string) string {
	return `
	left join lateral (
		select true where ` + project + ` is null and case when ` + access.SeesEveryRowClause(viewer) + ` then false
			else ` + access.HiddenSessionClause(session, viewer) + ` end offset 0
	) out_of_sight (hides) on true`
}

// loginJoin is a query of its own, as outOfSightJoin is: where access.LoginClause stands in the condition of the statement,
// the planner reads a whole index of artifacts.
func loginJoin(logins, project, viewer string) string {
	return `
	left join lateral (
		select true where not ` + access.LoginClause(logins, project, viewer) + ` offset 0
	) not_for_login (hides) on true`
}

func postOwner(atCut bool) (project, session string) {
	if atCut {
		return "coalesce(i.project_key, ar.project_key, current_issue.project_key, current_artifact.project_key)",
			"coalesce(ar.session_id, current_artifact.session_id)"
	}
	return "coalesce(i.project_key, ar.project_key)", "ar.session_id"
}

func answeredBy(user string) string {
	return `jsonb_build_object('kind', 'user', 'id', ` + user + `)`
}

const nobodysLogins = `'{}'::text[]`

// askedBy is the logins of the people behind the question of the ask aliased a, but for what the session of viewer wrote
// itself: an agent has its own question already, unless another person changed its words.
func askedBy(viewer string) string {
	return access.OthersLoginsSQL(askrows.AskersSQL("a", "null"), viewer+`::jsonb->>'session'`)
}

// readablePost passes a post of postOwnerJoins where viewer may read its project or its session's file, and where an agent's
// login gets what a limited member wrote (access.LoginClause).
func readablePost(viewer string, atCut bool) string {
	project, session := postOwner(atCut)
	return access.ConversationFilePostClause(project, session, viewer) + ` and out_of_sight.hides is null and not_for_login.hides is null`
}

func messageProject(atCut bool) string {
	if atCut {
		return "coalesce(i.project_key, current_issue.project_key)"
	}
	return "i.project_key"
}

func messageLoginJoin(viewer string, atCut bool) string {
	return loginJoin(access.WriterLoginsSQL("m.author", nobodysLogins), messageProject(atCut), viewer)
}

// readableMessage judges a direct message by its parties of now, also at a cut: who may see an agent is no question of the
// past. A case in place of the two conditions makes the planner read a whole index of issues. It judges a limited member's
// message (messageLoginJoin) as readablePost judges a post.
func readableMessage(viewer string, atCut bool) string {
	return `((m.issue_key is null or ` + access.ProjectClause(messageProject(atCut), viewer) + `)
	  and (m.issue_key is not null or not ` + access.ViewerFlag(viewer, "private") + ` or ` + access.DirectMessageClause("m.id::text", viewer) + `)
	  and not_for_login.hides is null)`
}

// itemRows reads each item that itemSources lists at its current words, an ask's answer as its
// node holds it (askrows.Answer). At a cut the asks shadow names no node, so that read takes
// the answer that the ask's newest state event at the cut carries. A message that only a failed
// receipt names is listed where the session's accepted attempt of the command had failed with an
// outcome or stopped: as of the position's event id bound where bound is not empty
// (failedCommandAt), else as the attempt, or at a cut its shadow, holds it now, and either way with
// its outcome as the attempt holds it. A command that its own write's intent lists (message_ids'
// pending_delivery) has the outcome it has once its newest attempt is taken.
func itemRows(viewer string, atCut bool, bound string) string {
	failedCommand := `accepted.state = 'failed' and (accepted.command_outcome is not null or accepted.stopped)`
	if bound != "" {
		failedCommand = failedCommandAt("m.id::text", "accepted.attempt::text", "accepted.command_outcome_at", bound)
	}
	asked := askedBy(viewer)
	return `
	select 'answer' as kind, a.id::text as id, (a.answer->>'at')::timestamptz as at,
	       null::timestamptz as edited_at, null::timestamptz as deleted_at, null::jsonb as deleted_by,
	       null::jsonb as author, null::text as body, null::text as dispatch_words, a.answer, a.row_answer,
	       (select count(distinct ae.answer->>'at') from answer_events ae
	         where ae.id = x.id and ae.actor->>'kind' = 'user' and ae.actor->>'id' = ae.answer->>'user') > 1 as replaced,
	       a.id::text as ask_id, a.question as ask_question,
	       i.key as issue_key, i.title as issue_title, ar.project_key, ar.slug, ar.name,
	       false as mentioned, false as in_comment_thread, false as on_document,
	       false as replies_to_session,
	       ` + ownsAsk + ` as owns,
	       ''::text as command_outcome,
	       false as targeted
	from answer_ids x
	join ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.Author, askrows.EditedAt, askrows.Question, askrows.Answer, askrows.RowAnswer) + ` a on a.id::text = x.id` +
		postOwnerJoins("a", access.WriterLoginsSQL(answeredBy("a.answer->>'user'"), asked), viewer, atCut) + `
	where a.answer is not null and (a.answer->>'at')::timestamptz >= $2
	  and ` + readablePost(viewer, atCut) + `
	union all
	select 'comment', c.id::text, c.created_at, c.edited_at, c.deleted_at, c.deleted_by, c.author, c.body, null, null, null, false,
	       a.id::text, a.question,
	       i.key, i.title, ar.project_key, ar.slug, ar.name,
	       x.mentioned,
	       c.reply_to is not null,
	       c.artifact_id is not null or c.anchor->>'artifact_id' is not null,
	       false,
	       ` + ownsAsk + `,
	       '',
	       false
	from comment_ids x
	join comments c on c.id::text = x.id
	left join ` + askrows.Judged(askrows.ID, askrows.Author, askrows.EditedAt, askrows.Question) + ` a on a.id = c.ask_id` +
		postOwnerJoins("c", access.WriterLoginsSQL("c.author", asked), viewer, atCut) + `
	where c.author->>'kind' = 'user' and c.created_at >= $2
	  and ` + readablePost(viewer, atCut) + `
	union all
	select 'message', m.id::text, m.created_at, m.edited_at, m.deleted_at, m.deleted_by, m.author, m.body, null, null, null, false,
	       null, null,
	       i.key, i.title, null, null, null,
	       false, false, false,
	       exists (select 1 from messages p where p.id = m.in_reply_to
	               and p.author->>'kind' = 'session' and p.author->>'id' = $1),
	       false,
	       case when accepted.session_id = $1 then
			coalesce(accepted.command_outcome,
				case when accepted.stopped then ` + notSent + ` end,
				legacy.outcome, ` + notKnown + `)
		    when taken.delivery in ('steer', 'aside')
			 and (m.in_reply_to is null or ` + directCommandThread + `)
		    then ` + notKnown + ` else '' end,
	       m.target is not null
	from message_ids x
	full join failed_receipt_ids s on s.id = x.id
	join messages m on m.id::text = coalesce(x.id, s.id)` + issueOwnerJoin("m", atCut) + `
	cross join lateral (
		select case when m.issue_key is null and m.broadcast_id is null
			and m.target = 'session:' || $1 and not (m.author ? 'act')
		    then ` + model.CommandHeadSQL("m.body") + ` end as head
	) cmd
	left join lateral (
		-- The one accepted attempt wins, even if someone later tried a different mode. At a cut
		-- between the accept and the receipt the attempt's shadow names no session. It is $1: a
		-- command (cmd.head) is addressed to $1, and only an attempt's own session accepts it.
		select coalesce(nullif(d.session_id, ''), $1) as session_id, d.attempt, d.state, d.reply_id, d.command_outcome, d.command_outcome_at,
		       d.state = 'failed' and d.error = '` + stoppedBeforeCommand + `' as stopped
		from message_deliveries d
		where d.message_id = m.id and d.accepted_at is not null and cmd.head is not null
		limit 1
	) accepted on true
	left join lateral (
		-- Without an accept, the last taken Send or Aside identifies a command but proves no outcome,
		-- and so does the newest attempt of a message that its own intent still lists. At a cut the
		-- shadow of an attempt with no receipt holds no mode, so its intent's stands in.
		-- Whoever asked for that attempt does not matter, since only the accept route decides a turn.
		-- Keep the attempt walk keyed by message. Pushing the recipient's window into this
		-- subquery lets the planner scan that same window again for every command.
		select coalesce(nullif(d.delivery, ''), x.pending_delivery) as delivery
		from (
			select attempt, delivery, session_id, state, created_at
			from message_deliveries
			where message_id = m.id and accepted.session_id is null and cmd.head is not null
			order by attempt desc offset 0
		) d
		cross join lateral (
			select d.session_id = $1 and d.state in ` + model.DeliveryTakenStatesSQL + `
			   and d.created_at >= ` + deliveredSince + ` as took
		) t
		where t.took or x.pending_delivery is not null
		order by t.took desc, d.attempt desc limit 1
	) taken on true
	-- The explicit fact stands without reading the reply. Older replies are classified in
	-- SQL so even the v1 cap and v2 paging (applied after List) need no output bodies.
	left join messages reply on accepted.session_id = $1
		and accepted.command_outcome is null and accepted.stopped is not true
		and reply.id = accepted.reply_id and reply.in_reply_to = m.id
		and reply.author->>'kind' = 'session' and reply.author->>'id' = $1
	left join lateral (
		select classified.outcome
		from (
			select reply.body, reply.created_at, reply.id
			where reply.id is not null and reply.body <> cmd.head || $$` + commandWaitingSuffix + `$$
			union all
			select r.body, r.created_at, r.id from messages r
			where reply.body = cmd.head || $$` + commandWaitingSuffix + `$$
			  and r.in_reply_to = reply.id
			  and r.author->>'kind' = 'session' and r.author->>'id' = $1
		) r
		cross join lateral (
			select ` + legacyReplyOutcome + ` as outcome offset 0
		) classified
		where classified.outcome is not null
		order by r.created_at desc, r.id desc limit 1
	) legacy on true` + messageLoginJoin(viewer, atCut) + `
	where m.author->>'kind' = 'user' and m.created_at >= $2
	  and (x.id is not null or (accepted.session_id = $1 and ` + failedCommand + `))
	  and ` + readableMessage(viewer, atCut) + `
	union all
	-- A decline has no answer to take a time from, so it sits at the resolution's own time, and
	-- that time, not the event's, is what the window holds it to: the event is written moments
	-- after the resolution it carries.
	select 'declined', a.id::text, (x.resolution->>'at')::timestamptz, null, null, null,
	       x.resolution->'actor', x.resolution->>'reason', x.resolution->>'dispatch_words',
	       null, null, false,
	       a.id::text, a.question,
	       i.key, i.title, ar.project_key, ar.slug, ar.name,
	       false, false, false,
	       false,
	       ` + ownsAsk + `,
	       '',
	       false
	from decline_ids x
	join ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.Author, askrows.EditedAt, askrows.Question) + ` a on a.id::text = x.id` +
		postOwnerJoins("a", access.WriterLoginsSQL("x.resolution->'actor'", asked), viewer, atCut) + `
	where (x.resolution->>'at')::timestamptz >= $2
	  and ` + readablePost(viewer, atCut)
}

const itemOrder = ` order by at desc, id desc`

// Window is the window a full read of a session's answers reads when it names no start (api's
// sessionAnswersWindow). An after read re-reads the session's rows that may have changed below its
// cursor (touchedQuery's rows arm) from no further back than Window before its cursor's event: an
// event whose rows stay unsettled for longer reads as one the session's default list no longer
// holds.
const Window = 72 * time.Hour

var outOfSightQuery = `select ` + access.HiddenSessionClause("$1::text", "$2")

// OutOfSight reports whether session works in a private project that viewer does not see
// (access.HiddenSessionClause). Such a session lists nothing to viewer, as one Dispatch holds nothing
// for.
func OutOfSight(ctx context.Context, q queryRower, viewer model.Viewer, session string) (bool, error) {
	return judgeSession(ctx, q, outOfSightQuery, viewer, session)
}

var unfoundQuery = `select ` + access.UnfoundSessionClause("$1::text", "$2")

// Unfound reports whether session is one that OutOfSight reports, or one that Dispatch has no record of
// (access.UnfoundSessionClause).
func Unfound(ctx context.Context, q queryRower, viewer model.Viewer, session string) (bool, error) {
	return judgeSession(ctx, q, unfoundQuery, viewer, session)
}

func judgeSession(ctx context.Context, q queryRower, query string, viewer model.Viewer, session string) (bool, error) {
	if access.SeesEveryRow(viewer) {
		return false, nil
	}
	defer access.Span(ctx)()
	var passes bool
	if err := q.QueryRow(asof.WithoutCut(ctx), query, session, access.VisibilityArgument(viewer)).Scan(&passes); err != nil {
		return false, fmt.Errorf("read whether the reader finds the session: %w", err)
	}
	return passes, nil
}

// List lists what people wrote that Dispatch addressed to session since since, newest first by
// time, then by id descending: an ask's current answer, a comment or a message at its current
// body with the mark of a delete, or a person's decline of an ask, each (kind, id) once (query).
// At a cut it reads cutQuery.
// Readers that declare commandOutcomes also receive failed accepted commands with a recorded
// outcome or the exact stopped receipt. Other readers omit them unless another source lists them.
// A message that has a target, which reaches a session only through a delivery attempt to it, is
// marked Targeted, whatever its target names and however else it reached the list, at the present
// and at a cut alike (model.SessionAnswer.Targeted).
// A session that a session_projects pair, a session_reached_projects pair, a credential it used
// (agent_sessions) or the listener's stored list places in a private project viewer does not see
// lists nothing, unless viewer is that session; one that none of them places there keeps its list but
// for the messages with no issue that viewer may not read (readableMessage).
// A post on a file of such a session's conversation is left out of every other session's list by
// the same rule. List reads in one repeatable-read snapshot, so the session's place and the items
// are of the same moment.
//
// An item reached several ways carries one relation, the most specific to the session, in this
// order of precedence. A session owns an ask when it wrote the ask or follows it (ownsAsk), and
// only an owner is told that an ask is its own. A comment is replied_on_your_ask when it is in the
// thread of an ask the session owns, else mentioned_you when a mention reached the session (it
// named this session in particular), else replied_in_a_comment_thread when it replies to
// another comment, else commented_on_a_document when it is on a document (anchored on one, or on
// a project document), else commented_on_an_issue. A message is replied_to_your_message when it
// replies to a message the session wrote, else sent_you_a_message. An answer is answered_your_ask
// for an owner and answered_an_ask for any other session. A decline is declined_your_ask for an
// owner, with the words Dispatch wrote for the asking agent, and declined_an_ask, without those
// words, for any other session. The follower route delivers an ask's answer, decline and replies
// to its followers; the session route, the claimant route and a credit on the issue's primary
// document each deliver some of them to sessions that do not own the ask.
// List reads the list the current state decides (query); a read that hands out a cursor reads it as
// of its position instead (ListAsOf).
func List(ctx context.Context, pool *store.Pool, viewer model.Viewer, session string, since time.Time, commandOutcomes bool) ([]model.SessionAnswer, error) {
	var items []model.SessionAnswer
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		items, err = list(ctx, tx, viewer, session, since, nil, commandOutcomes)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read session %q answers: %w", session, err)
	}
	return items, nil
}

// ListAsOf is a full read that hands out a cursor: the position at horizon, an event id at or below
// which every event is final that api proved after the request began (SinceHorizon), and the list
// as of that position with the window's start since, both read in one repeatable-read snapshot, so
// the list is the one the position describes: a write that commits after the horizon is in no
// source the position bounds (itemSources), whether or not the snapshot sees it, and the next after
// read names it from its event. floor is the earliest start an after read renders (PositionAt).
// The position carries no window: the next after read reaches the list as of it whatever since
// gave this list (Changes). The posts that receipts after the position name (movedAfter) and the
// list are read in the same snapshot, under their generic plans (listAsOfPlan). A session out of
// viewer's sight (OutOfSight) lists nothing, and its position is the one any other session gets.
func ListAsOf(ctx context.Context, pool *store.Pool, viewer model.Viewer, session string, horizon int64, since, floor time.Time, commandOutcomes bool) (Position, []model.SessionAnswer, error) {
	var position Position
	var items []model.SessionAnswer
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		if position, err = PositionAt(ctx, tx, viewer, horizon, floor); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, listAsOfPlan); err != nil {
			return err
		}
		moved, err := movedAfter(ctx, tx, position.ID)
		if err != nil {
			return err
		}
		items, err = list(ctx, tx, viewer, session, since, &asOfPosition{id: position.ID, moved: moved}, commandOutcomes)
		return err
	})
	if err != nil {
		return Position{}, nil, fmt.Errorf("read session %q answers: %w", session, err)
	}
	return position, items, nil
}

// listAsOfPlan holds the rest of ListAsOf's transaction, movedAfter and the list, to their generic
// plans (plan_cache_mode force_generic_plan), which a connection then plans once. The list's plan
// reads the moved posts as an array, whatever the log holds above the position, and over a session
// of tens of thousands of deliveries ran in 81 ms against 111 ms for the plan made for the values.
// Under Postgres's default mode the plans for the values stay cheaper while the array is empty, as
// it is at the horizon, so it would plan the list afresh on every run, about 16 ms.
const listAsOfPlan = `set local plan_cache_mode = force_generic_plan`

// asOfPosition is the position a list is read as of (asOfQuery): its event id, and the posts that
// receipts after it name (movedAfter).
type asOfPosition struct {
	id    int64
	moved []string
}

// movedAfter reads the posts that receipts after the event id bound name (movedPostsQuery).
func movedAfter(ctx context.Context, db queryRower, bound int64) ([]string, error) {
	var moved []string
	if err := db.QueryRow(ctx, movedPostsQuery, bound).Scan(&moved); err != nil {
		return nil, fmt.Errorf("read the posts moved after event %d: %w", bound, err)
	}
	return moved, nil
}

// list reads the list at a cut as of the cut (cutQuery), else as of the position asOf (asOfQuery),
// or as the current state decides it where asOf is nil (query). A session out of viewer's sight
// (OutOfSight) lists nothing.
func list(ctx context.Context, q store.Queryer, viewer model.Viewer, session string, since time.Time, asOf *asOfPosition, commandOutcomes bool) ([]model.SessionAnswer, error) {
	hidden, err := OutOfSight(ctx, q, viewer, session)
	if err != nil {
		return nil, err
	}
	if hidden {
		return []model.SessionAnswer{}, nil
	}
	seen := access.VisibilityArgument(viewer)
	statement, arguments := query, []any{session, since, seen}
	if commandOutcomes {
		statement = commandQuery
	}
	if cut, atCut := asof.CutFrom(ctx); atCut {
		statement = cutQuery
		if commandOutcomes {
			statement = commandCutQuery
		}
		arguments = []any{session, since, cut.Time(), seen}
	} else if asOf != nil {
		statement, arguments = asOfQuery, append(arguments, asOf.id, asOf.moved)
		if commandOutcomes {
			statement = commandAsOfQuery
		}
	}
	rows, err := q.Query(ctx, statement, arguments...)
	if err != nil {
		return nil, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.SessionAnswer, error) {
		return scan(row, session)
	})
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []model.SessionAnswer{}
	}
	return items, nil
}

// scan decodes one query row into the item it is to session.
func scan(row pgx.Row, session string) (model.SessionAnswer, error) {
	var (
		item                                               model.SessionAnswer
		author, answer, rowAnswer, deletedBy               []byte
		deletedAt                                          *time.Time
		body, dispatchWords, askID, askQuestion            *string
		issueKey, issueTitle, docProject, docSlug, docName *string
		mentioned, inCommentThread, onDocument             bool
		repliesToSession, owns                             bool
	)
	if err := row.Scan(
		&item.Kind, &item.ID, &item.At, &item.EditedAt, &deletedAt, &deletedBy,
		&author, &body, &dispatchWords, &answer, &rowAnswer, &item.Replaced,
		&askID, &askQuestion, &issueKey, &issueTitle, &docProject, &docSlug, &docName,
		&mentioned, &inCommentThread, &onDocument, &repliesToSession, &owns,
		&item.CommandOutcome, &item.Targeted,
	); err != nil {
		return model.SessionAnswer{}, err
	}
	// The mark of a deleted post, as every other read of one carries it: the time in UTC and
	// the actor that deleted it, from the one decode that stands behind them all.
	var err error
	if item.DeletedAt, item.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
		return model.SessionAnswer{}, fmt.Errorf("%s %s: %w", item.Kind, item.ID, err)
	}
	switch item.Kind {
	case model.SessionAnswerKindAnswer:
		var current model.AskAnswer
		if err := json.Unmarshal(answer, &current); err != nil {
			return model.SessionAnswer{}, fmt.Errorf("decode ask %s answer: %w", item.ID, err)
		}
		// The node holds no act: the answer carries the row's where the node holds the row's answer
		// (asks.NodeAnswer.Gave), the one test asks.NodeAnswer.ApplyTo lays the act by.
		if current.Act == nil && len(rowAnswer) > 0 {
			var row model.AskAnswer
			if err := json.Unmarshal(rowAnswer, &row); err != nil {
				return model.SessionAnswer{}, fmt.Errorf("decode ask %s row answer: %w", item.ID, err)
			}
			if (asks.NodeAnswer{AnsweredAt: &current.At, AnsweredBy: current.User}).Gave(row) {
				current.Act = row.Act
			}
		}
		item.Relation = model.SessionAnswerRelationAnsweredAnAsk
		if owns {
			item.Relation = model.SessionAnswerRelationAnsweredYourAsk
		}
		item.At = current.At
		// The answer's own act, which a comment's or a message's author carries in its stored
		// JSON: the person answered, and the agent that answered for them is named beside them.
		item.Author = model.Actor{Kind: "user", ID: current.User, Act: current.Act}
		if current.Text != nil {
			item.Text = *current.Text
		}
		item.Selected = current.Selected
	case model.SessionAnswerKindDeclined:
		// The person who declined, with the agent that acted for them beside them where the
		// resolution's actor carries one, as an answer's author carries its act.
		if err := json.Unmarshal(author, &item.Author); err != nil {
			return model.SessionAnswer{}, fmt.Errorf("decode ask %s resolution actor: %w", item.ID, err)
		}
		// The person's own note, which they need not write. Nobody chose an option, so the item
		// draws none.
		if body != nil {
			item.Text = *body
		}
		item.Relation = model.SessionAnswerRelationDeclinedAnAsk
		// The words Dispatch wrote for the asking agent go to the ask's owners alone: they tell
		// the asker to decide its next step, which is no other session's to decide.
		if owns {
			item.Relation = model.SessionAnswerRelationDeclinedYourAsk
			if dispatchWords != nil {
				item.DispatchWords = *dispatchWords
			}
		}
	case model.SessionAnswerKindComment, model.SessionAnswerKindMessage:
		if err := json.Unmarshal(author, &item.Author); err != nil {
			return model.SessionAnswer{}, fmt.Errorf("decode %s %s author: %w", item.Kind, item.ID, err)
		}
		item.Text = *body
		switch {
		case item.Kind == model.SessionAnswerKindMessage && repliesToSession:
			item.Relation = model.SessionAnswerRelationRepliedToYourMessage
		case item.Kind == model.SessionAnswerKindMessage:
			item.Relation = model.SessionAnswerRelationSentYouMessage
		// A reply in the thread of an ask the session owns outranks a mention: it is a reply on
		// the session's own ask however it arrived. owns is false for a comment outside an ask's
		// thread, whose ask the comment arm's left join leaves null (ownsAsk), so owns alone says
		// the comment is in such a thread. Any other session reads the reason that delivered it.
		case owns:
			item.Relation = model.SessionAnswerRelationRepliedOnYourAsk
		case mentioned:
			item.Relation = model.SessionAnswerRelationMentionedYou
		case inCommentThread:
			item.Relation = model.SessionAnswerRelationRepliedInCommentThread
		case onDocument:
			item.Relation = model.SessionAnswerRelationCommentedOnDocument
		default:
			item.Relation = model.SessionAnswerRelationCommentedOnIssue
		}
	default:
		return model.SessionAnswer{}, fmt.Errorf("session answer %s has kind %q", item.ID, item.Kind)
	}
	item.At = item.At.UTC()
	if item.EditedAt != nil {
		edited := item.EditedAt.UTC()
		item.EditedAt = &edited
	}
	if askID != nil {
		item.Ask = &model.SessionAnswerAsk{ID: *askID, Question: *askQuestion}
	}
	item.Owner, item.Ref, item.Href = place(item.Kind, item.ID, session, issueKey, issueTitle, docProject, docSlug, docName)
	return item, nil
}

// place is where an item lives: its owner, its dispatch:// address and its relative deep link, in
// the shapes DISPATCH_HREF_REFERENCES (packages/contracts/src/dispatch-href.ts) lists - under its
// issue, or under the project document holding it. A message on no issue is a direct message to
// the session: it has no owner and no address, and links to the session's conversation.
func place(kind, id, session string, issueKey, issueTitle, docProject, docSlug, docName *string) (*model.OpenAskOwner, *string, string) {
	var segment string
	switch kind {
	// A decline is about an ask, as an answer is, so it lives at that ask's address.
	case model.SessionAnswerKindAnswer, model.SessionAnswerKindDeclined:
		segment = "ask"
	case model.SessionAnswerKindComment:
		segment = "comment"
	case model.SessionAnswerKindMessage:
		segment = "message"
	}
	switch {
	case issueKey != nil:
		ref := "dispatch://" + *issueKey + "/" + segment + "/" + id
		return &model.OpenAskOwner{Issue: &model.OpenAskIssue{Key: *issueKey, Title: *issueTitle}},
			&ref, "/issues/" + *issueKey + "/" + segment + "s/" + id
	case docProject != nil:
		ref := "dispatch://" + *docProject + "/artifact/" + *docSlug + "/" + segment + "/" + id
		return &model.OpenAskOwner{Document: &model.OpenAskDocument{Project: *docProject, Slug: *docSlug, Name: *docName}},
			&ref, "/projects/" + *docProject + "/documents/" + *docSlug + "?" + segment + "=" + id
	default:
		return nil, nil, "/agents/" + url.PathEscape(session) + "/live"
	}
}
