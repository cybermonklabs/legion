// Package sessionanswers is the read model of what people wrote that Dispatch addressed to one
// session: the read of GET /api/v1/agents/{session_id}/answers and of GET
// /api/v2/agents/{session_id}/answers alike (List), which the outbox's tests read back through too.
// It lists an item from the rows of event_recipients: those that a marked event's write records at
// its commit, those that the outbox's lookup path records for an event with no mark once a copy
// reached the session, and those that the catch-up pass records for an event that an older build
// wrote or published. It lists it from the commit of its write by the delivery intents that a post's
// own write commits to the session, until an attempt's receipt decides them, an older message's
// through a Retry in another mode (unsettled). The read finds the session's rows in the window
// through the partial index event_recipients_session, keyed by the addressee and the event's time,
// so it reads no row of another session and no row before the window (queries). List reads the list
// the current state decides; a read that hands out a cursor reads it as of its position (ListAsOf),
// and an after read (Changes) answers what changed in that list since an earlier read's position,
// rendering the items that changed as List renders them.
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
// (target session:<id>), of any post kind, that were created since an hour before the window's start
// $2 by their post's own write (ownWrite) and that still list their post at the position
// (unsettled), read through delivery_intents_session_target (target, created_at), or narrowed by
// filter, a condition appended to its where clause (sourceFilter). As of a position, an event id
// bound that is not empty, an intent counts where its post's event is at or below it (ownWrite), and
// at a cut ($3, atCut) where it was created by the cut.
func pendingIntents(columns string, atCut bool, filter, bound string) string {
	createdByTheCut, own := "", ownWrite(bound)
	if atCut {
		createdByTheCut, own = ` and i.created_at <= $3::timestamptz`, ownWrite("")
	}
	return `select ` + columns + `
		from delivery_intents i
		where i.target = 'session:' || $1
		  and i.created_at >= ` + deliveredSince + createdByTheCut + own + `
		  and ` + unsettled(atCut, bound) + filter
}

// ownWrite holds the delivery intents i to those their post's own write committed, and, where bound
// is not empty, whose event is at or below the event id bound: a comment's create, or the edit that
// adds a mention, and an older build's create of a message or a broadcast copy, each of which
// inserts the intent beside the event it appends, in one transaction, naming that event
// (conversationkit.QueueLatestEventDeliveryIntent), so the intent shares the event's created_at,
// that transaction's now(). A Retry's intent names the post's first event, which an earlier
// transaction wrote, and the outbox adopts an older build's attempt in a transaction of its own, so
// neither passes: their item is listed once their attempt is taken, as every taken attempt is. At a
// cut, events is the events shadow, which holds the event of each intent created by the cut. The
// event's created_at is read by events_pkey in a subquery of its own and compared outside it: with
// both columns tested inside, the planner reads the event through events_created_at instead, and
// with the bound on i.event_id, it reads delivery_intents through delivery_intents_event_id.
func ownWrite(bound string) string {
	condition := `own_write.id = i.event_id`
	if bound != "" {
		condition += ` and own_write.id <= ` + bound
	}
	return `
		  and i.created_at = (select own_write.created_at from events own_write where ` + condition + `)`
}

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

// asOfFilter holds asOfQueries' moved attempts to the posts $5 (movedAttempts), and narrows nothing
// else.
var asOfFilter = sourceFilter{movedPosts: "$5::text[]"}

type readerFlags struct {
	commandOutcomes, targetedComments bool
}

var readers = [...]readerFlags{{}, {commandOutcomes: true}, {targetedComments: true}, {commandOutcomes: true, targetedComments: true}}

type statements [len(readers)]string

func statementsOf(build func(readerFlags) string) (built statements) {
	for index, reader := range readers {
		built[index] = build(reader)
	}
	return built
}

func (s *statements) of(reader readerFlags) string {
	index := 0
	if reader.commandOutcomes {
		index = 1
	}
	if reader.targetedComments {
		index += 2
	}
	return s[index]
}

// presentQuery is the statement of queries for reader, as of the event id bound where bound is not
// empty, its sources narrowed by filter.
func presentQuery(reader readerFlags, bound string, filter sourceFilter) string {
	return `
	with reached_by_destination as (` + recipientsArm(false, bound) + `
	), ` + itemSources(presentAnswerEvents, reader.commandOutcomes, false, filter, bound) + itemRows("$3", false, reader, bound) + itemOrder
}

// cutQueries are queries at the cut $3, of what the viewer $4 may read. The events shadow supplies
// the upper created_at bound of S1's events, and a row of event_recipients counts as recipientsArm
// counts it at a cut: a row the write wrote at the commit dates itself by its event, and every
// other row by its event's publish. The intents count as pendingIntents counts them at a cut, and
// the deliveries the listener took as their shadow gives them. answer_events reads the answered
// asks' events at the cut $3 (cutAnswerEvents), and the arms of the session's attempts build the
// attempts on the session's posts alone (cutSources).
var cutQueries = statementsOf(queryAtCut)

func queryAtCut(reader readerFlags) string {
	return `
	with reached_by_destination as (` + recipientsArm(true, "") + `
	), ` + itemSources(cutAnswerEvents, reader.commandOutcomes, true, cutSources, "") + itemRows("$4", true, reader, "") + itemOrder
}

var cutSources = sourceFilter{taken: onAttemptedPosts("cd"), failed: onAttemptedPosts("failed")}

func onAttemptedPosts(attempt string) string {
	return ` and ` + attempt + `.comment_id = any(array(` + asof.PostsAttemptedTo("$1", deliveredSince, "$3::timestamptz") + `))`
}

const deliveredSince = `$2 - interval '1 hour'`

// presentAnswerEvents is the from item and the where clause of answer_events at the present: the
// ask.answered events of the asks answer_ids lists, read by their type and their payload id
// through events_ask_payload_id.
const presentAnswerEvents = `events e
		where e.type = 'ask.answered' and e.payload->>'id' in (select id from answer_ids)`

// cutAnswerEvents is the from item and the where clause of answer_events at the cut $3 (cutQueries):
// the events of the asks answer_ids lists from asof.AskEventsAtCut, the type tested outside it.
// queries keep presentAnswerEvents, since only a read at a cut may take events_ask_state (migration
// 20261120004316).
var cutAnswerEvents = asof.AskEventsAtCut(`array(select id from answer_ids)`, `$3::timestamptz`) + `
		where e.type = 'ask.answered'`

// itemSources lists the items of each source of queries, asOfQueries and cutQueries, answerEvents
// being the from item and the where clause of answer_events (presentAnswerEvents or cutAnswerEvents),
// atCut whether the sources read at the cut $3, and each delivery and intent arm narrowed by filter
// (sourceFilter). Only readers that can mark commands include failed receipts.
//
// At the present with no bound the list is the one the current state decides (queries): an attempt
// the listener took counts where it is taken for the session now, read through
// comment_deliveries_session, a post's own intent while no attempt has decided it
// (pendingIntents), an answer where the ask's node holds one now (itemRows), and a decline and a
// failed attempt in the window. No arm reads an attempt's receipts or the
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
// read through comment_deliveries_session, and a post one of whose attempts one names counts by each
// attempt's own state at bound (takenAtBound).
// An answer counts where the ask's latest answer or resolution by then is an answer (answer_ids),
// read through events_ask_payload_id, whose time answer_at the after read's reach holds to the
// window; a decline where its event is at or below bound; and a failed attempt where it had failed
// at bound, which itemRows decides of the session's failed attempts and of the posts that receipts
// after bound name (failedPosts), whose state now is not the one they had then. Rows of
// event_recipients never leave the list and count whatever the position (recipientsArm).
func itemSources(answerEvents string, commandOutcomes, atCut bool, filter sourceFilter, bound string) string {
	failedReceipts := `select null::text as id where false`
	if commandOutcomes {
		failedReceipts = failedPosts(filter, bound)
	}
	// A Retry's own intent holds the mode of the attempt it opened, which at a cut nothing else does.
	pendingDelivery := `i.delivery`
	if atCut {
		pendingDelivery = `(select newest.delivery from delivery_intents newest
			where newest.post_kind in ('` + model.IntentPostComment + `', '` + model.IntentPostMessage + `', '` + model.IntentPostBroadcast + `')
			  and newest.post_id = i.post_id and newest.target = i.target
			  and newest.created_at <= $3::timestamptz
			order by newest.attempt desc limit 1)`
	}
	taken := `
		select cd.comment_id::text as id
		from comment_deliveries cd
		where cd.session_id = $1 and cd.state in ` + model.DeliveryTakenStatesSQL + ` and cd.created_at >= ` + deliveredSince + filter.taken
	answers := `answer_ids as (
		select distinct id, null::text as answer_at from reached_by_destination where type = 'ask.answered'
	)`
	moved := ""
	if !atCut && bound != "" {
		taken += `
		  and not exists (select from moved_attempts moved where moved.post = cd.comment_id::text)
		union
		` + takenAtBound(bound)
		// The ask's state events are aggregated rather than ordered and limited: with a limit the
		// planner walks events_pkey down from the bound through every event until one of the ask's.
		answers = `answer_ids as (
		select x.id, latest.answer_at
		from (select distinct id from reached_by_destination where type = 'ask.answered') x
		cross join lateral (
			select (array_agg(state_event.type order by state_event.id desc))[1] as type,
			       (array_agg(state_event.payload->'answer'->>'at' order by state_event.id desc))[1] as answer_at
			from events state_event
			where state_event.type in ('ask.answered', 'ask.resolved') and state_event.payload->>'id' = x.id
			  and state_event.id <= ` + bound + `
		) latest
		where latest.type = 'ask.answered'
	)`
		moved = movedAttempts(filter.movedPosts, bound)
	}
	return moved + `mentioned as (
		select id, null::text as delivery from (` + taken + `
		) taken_posts
		union all
		` + pendingIntents(`i.post_id::text, `+pendingDelivery, atCut, filter.intents, bound) + `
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
		select id, bool_or(m) as mentioned, max(delivery) as pending_delivery
		from (
			select id, false as m, null::text as delivery from reached_by_destination
			where type in ('comment.created', 'message.created', 'message.answered')
			union all
			select id, true, delivery from mentioned
		) s
		group by id
	), failed_receipt_ids as (
		` + failedReceipts + `
	)`
}

func failedPosts(filter sourceFilter, bound string) string {
	if filter.failedPosts != "" {
		return `select failed_post.id from unnest(` + filter.failedPosts + `) failed_post(id)`
	}
	ids := `select distinct failed.comment_id::text as id
		from comment_deliveries failed
		where failed.session_id = $1 and failed.state = '` + model.DeliveryStateFailed + `' and failed.created_at >= ` + deliveredSince + filter.failed
	if bound != "" {
		ids += `
		union
		select moved.post from moved_attempts moved`
	}
	return ids
}

// sourceFilter narrows the delivery and intent arms of itemSources: taken, failed and intents are
// each a condition appended to the where clause of one arm, taken to the session's
// comment_deliveries cd that the listener took, failed to its failed comment_deliveries failed, and
// intents to the pending intents i; movedPosts is a text[] expression of the posts whose attempts
// moved after the position the arms read (movedAttempts), which a read as of a position needs; and
// failedPosts is one of the posts that failed_receipt_ids holds whole, in place of the session's
// failed attempts. queries take the zero value, which narrows nothing; cutQueries narrow the two
// delivery arms to the posts with an attempt to the session (cutSources), so a read at a cut builds
// no attempt on another post; asOfQueries name only the moved posts (asOfFilter); and an after read
// narrows each arm to the items it touched (touchedFilter), so its cost follows them whatever start
// its caller passes.
type sourceFilter struct {
	taken, failed, intents, movedPosts, failedPosts string
}

// movedAttempts is the CTE moved_attempts: each delivery attempt of a post the text[] expression
// posts names that a receipt after the event id bound names, by the post, the target and the
// attempt that attemptReceipts reads. A full read as of a position passes the posts that receipts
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
		select distinct moved_post.id as post, ` + receiptTarget("r") + ` as target, r.payload->>'attempt' as attempt
		from unnest(` + posts + `) moved_post(id)
		cross join lateral (
			select r.payload from events r
			where r.type in ` + receiptTypes + ` and ` + receiptPost("r") + ` is not null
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
	where receipt.type in ` + receiptTypes + ` and receipt.post is not null`

const directCommandThread = `exists (
		select from comments h
		where h.id = c.reply_to and h.direct_session_id = $1 and h.broadcast_id is null
	)`

func issueOwnerJoin(post string, atCut bool) string {
	key := post + ".issue_key"
	if !atCut {
		return ownerOf("issues", "i", "key", key)
	}
	// The issue's project does not change. If no state event supplies an issue at the cut,
	// read only its project from the current row, not the issue's present title.
	return "\n\tleft join issues i on i.key = " + key + `
	left join lateral (
		select project_key from public.issues where i.key is null and key = ` + key + ` offset 0
	) current_issue on true`
}

// ownerOf joins to each post the row of table whose key column holds id, as one lookup for each post by the same offset as
// commentOf, and for its reason.
func ownerOf(table, alias, column, id string) string {
	return `
	left join lateral (select * from ` + table + ` where ` + table + `.` + column + ` = ` + id + ` offset 0) ` + alias + ` on true`
}

func postOwnerJoins(post, viewer string, atCut bool) string {
	id := post + ".artifact_id"
	artifact := ownerOf("artifacts", "ar", "id", id)
	if atCut {
		artifact = "\n\tleft join artifacts ar on ar.id = " + id + `
	left join lateral (
		select project_key, session_id from public.artifacts where ar.id is null and id = ` + id + ` offset 0
	) current_artifact on true`
	}
	project, session := postOwner(atCut)
	return issueOwnerJoin(post, atCut) + artifact + outOfSightJoin(project, session, viewer)
}

func outOfSightJoin(project, session, viewer string) string {
	return `
	left join lateral (
		select true where ` + project + ` is null and ` + access.HiddenSessionClause(session, viewer) + ` offset 0
	) out_of_sight (hides) on true`
}

func postOwner(atCut bool) (project, session string) {
	if atCut {
		return "coalesce(i.project_key, ar.project_key, current_issue.project_key, current_artifact.project_key)",
			"coalesce(ar.session_id, current_artifact.session_id)"
	}
	return "coalesce(i.project_key, ar.project_key)", "ar.session_id"
}

func readablePost(viewer string, atCut bool) string {
	project, session := postOwner(atCut)
	return access.ConversationFilePostClause(project, session, viewer) + ` and out_of_sight.hides is null`
}

// readableComment judges a direct post by its parties of now, also at a cut: who may see an agent is no question of the past. A
// case in place of the two conditions makes the planner read a whole index of issues.
func readableComment(viewer string, atCut bool) string {
	return `((c.issue_key is null and c.artifact_id is null or ` + readablePost(viewer, atCut) + `)
	  and (c.issue_key is not null or c.artifact_id is not null or not ` + access.ViewerFlag(viewer, "private") + ` or ` + access.CommentClause("c", "true", viewer) + `))`
}

// commentOf joins to each item the comment c whose id is the text expression id. The offset makes that one lookup of
// comments_id_text for each item: as a plain join the planner reads the whole index where it prices the table as small or the
// items as many, and every session asks for its answers all the time. At a cut comments is the shadow of that moment, which
// has no index to look an id up in.
func commentOf(id string, atCut bool) string {
	if atCut {
		return `join comments c on c.id::text = ` + id
	}
	return `cross join lateral (select * from comments where comments.id::text = ` + id + ` offset 0) c`
}

func deliveredAsMessage(bound string) string {
	receipts := postReceipts("reached", "c.id::text")
	if bound != "" {
		receipts += ` and reached.id <= ` + bound
	}
	return `coalesce((
		select reached.type = 'message.delivery' or coalesce((reached.payload->>'delivered_as_message')::boolean, false)
		from ` + receipts + `
			  and coalesce(nullif(reached.payload->>'session_id', ''), $1) = $1
			  and (reached.payload->>'state' in ` + model.DeliveryTakenStatesSQL + `
			       or reached.actor->>'kind' = 'session' and reached.actor->>'id' = $1)
		order by reached.payload->'attempt' desc, reached.id limit 1
	), false)`
}

func postKind(reader readerFlags, bound string) string {
	if reader.targetedComments {
		return `'` + model.SessionAnswerKindComment + `'`
	}
	return `case when ` + deliveredAsMessage(bound) + ` then '` + model.SessionAnswerKindMessage + `' else '` + model.SessionAnswerKindComment + `' end`
}

// itemRows reads each item that itemSources lists at its current words, an ask's answer as its node
// holds it (askrows.Answer). At a cut the asks shadow names no node, so that read takes the answer
// that the ask's newest state event at the cut carries. A comment's kind and its targeted mark
// depend on the reader: one that does not declare targetedComments is given a message where the
// newest attempt that reached the session reached it by a message's frame, as the first receipt of
// that attempt at or below bound says (deliveredAsMessage). A later receipt of the attempt, such as
// the one beside its reply, says nothing of the frame. A comment that only a failed attempt names is
// listed where the session's accepted attempt of the command had failed with an outcome or stopped:
// as of the position's event id bound where bound is not empty (failedCommandAt), else as the
// attempt, or at a cut its shadow, holds it now, and either way with its outcome as the attempt
// holds it. A command that its own write's intent lists (comment_ids' pending_delivery) has the
// outcome it has once its newest attempt is taken.
func itemRows(viewer string, atCut bool, reader readerFlags, bound string) string {
	failedCommand := `accepted.state = 'failed' and (accepted.command_outcome is not null or accepted.stopped)`
	if bound != "" {
		failedCommand = failedCommandAt("c.id::text", "accepted.target", "accepted.attempt::text", "accepted.command_outcome_at", bound)
	}
	targeted := `post.kind = '` + model.SessionAnswerKindMessage + `'`
	if reader.targetedComments {
		targeted = `coalesce(x.mentioned, false) or coalesce(s.id is not null and accepted.session_id = $1 and ` + failedCommand + `, false)`
	}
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
	       false as direct,
	       false as targeted
	from answer_ids x
	join ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.Author, askrows.Question, askrows.Answer, askrows.RowAnswer) + ` a on a.id::text = x.id` + postOwnerJoins("a", viewer, atCut) + `
	where a.answer is not null and (a.answer->>'at')::timestamptz >= $2
	  and ` + readablePost(viewer, atCut) + `
	union all
	select post.kind, c.id::text, c.created_at, c.edited_at, c.deleted_at, c.deleted_by, c.author, c.body, null, null, null, false,
	       a.id::text, a.question,
	       i.key, i.title, ar.project_key, ar.slug, ar.name,
	       coalesce(x.mentioned, false),
	       c.reply_to is not null,
	       c.artifact_id is not null or c.anchor->>'artifact_id' is not null,
	       (c.issue_key is null and c.artifact_id is null or post.kind = '` + model.SessionAnswerKindMessage + `')
	       and exists (select 1 from comments p where p.id = c.answers
	               and p.author->>'kind' = 'session' and p.author->>'id' = $1),
	       ` + ownsAsk + `,
	       case when accepted.session_id = $1 then
			coalesce(accepted.command_outcome,
				case when accepted.stopped then ` + notSent + ` end,
				legacy.outcome, ` + notKnown + `)
		    when taken.delivery in ('steer', 'aside')
			 and (c.reply_to is null or ` + directCommandThread + `)
		    then ` + notKnown + ` else '' end,
	       c.issue_key is null and c.artifact_id is null,
	       ` + targeted + `
	from comment_ids x
	full join failed_receipt_ids s on s.id = x.id
	` + commentOf("coalesce(x.id, s.id)", atCut) + `
	left join ` + askrows.Judged(askrows.ID, askrows.Author, askrows.Question) + ` a on a.id = c.ask_id` + postOwnerJoins("c", viewer, atCut) + `
	-- offset 0 keeps the planner from repeating the receipt's read at each use of the kind.
	cross join lateral (select ` + postKind(reader, bound) + ` as kind offset 0) post
	cross join lateral (
		select case when c.direct_session_id = $1 and c.broadcast_id is null
			and not (c.author ? 'act')
		    then ` + model.CommandHeadSQL("c.body") + ` end as head
	) cmd
	left join lateral (
		-- The one accepted attempt wins, even if someone later tried a different mode. At a cut
		-- between the accept and the receipt the attempt's shadow names no session. It is $1: a
		-- command (cmd.head) is addressed to $1, and only an attempt's own session accepts it.
		select coalesce(d.session_id, $1) as session_id, d.target, d.attempt, d.state, d.reply_id, d.command_outcome, d.command_outcome_at,
		       d.state = 'failed' and d.error = '` + stoppedBeforeCommand + `' as stopped
		from comment_deliveries d
		where d.comment_id = c.id and d.accepted_at is not null and cmd.head is not null
		limit 1
	) accepted on true
	left join lateral (
		-- Without an accept, the last taken Send or Aside identifies a command but proves no outcome,
		-- and so does the newest attempt of a post that its own intent still lists. At a cut the
		-- shadow of an attempt with no receipt holds no mode, so its intent's stands in.
		-- Whoever asked for that attempt does not matter, since only the accept route decides a turn.
		-- Keep the attempt walk keyed by post. Pushing the recipient's window into this subquery
		-- lets the planner scan that same window again for every command.
		select coalesce(nullif(d.delivery, ''), x.pending_delivery) as delivery
		from (
			select attempt, delivery, session_id, state, created_at
			from comment_deliveries
			where comment_id = c.id and accepted.session_id is null and cmd.head is not null
			order by attempt desc offset 0
		) d
		cross join lateral (
			select coalesce(d.session_id = $1, false) and d.state in ` + model.DeliveryTakenStatesSQL + `
			   and d.created_at >= ` + deliveredSince + ` as took
		) t
		where t.took or x.pending_delivery is not null
		order by t.took desc, d.attempt desc limit 1
	) taken on true
	-- The explicit fact stands without reading the reply. Older replies are classified in
	-- SQL so even the v1 cap and v2 paging (applied after List) need no output bodies.
	left join comments reply on accepted.session_id = $1
		and accepted.command_outcome is null and accepted.stopped is not true
		and reply.id = accepted.reply_id and reply.answers = c.id
		and reply.author->>'kind' = 'session' and reply.author->>'id' = $1
	left join lateral (
		select classified.outcome
		from (
			select reply.body, reply.created_at, reply.id
			where reply.id is not null and reply.body <> cmd.head || $$` + commandWaitingSuffix + `$$
			union all
			select r.body, r.created_at, r.id from comments r
			where reply.body = cmd.head || $$` + commandWaitingSuffix + `$$
			  and r.answers = reply.id
			  and r.author->>'kind' = 'session' and r.author->>'id' = $1
		) r
		cross join lateral (
			select ` + legacyReplyOutcome + ` as outcome offset 0
		) classified
		where classified.outcome is not null
		order by r.created_at desc, r.id desc limit 1
	) legacy on true
	where c.author->>'kind' = 'user' and c.created_at >= $2
	  and (x.id is not null or (accepted.session_id = $1 and ` + failedCommand + `))
	  and ` + readableComment(viewer, atCut) + `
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
	       false,
	       false
	from decline_ids x
	join ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.Author, askrows.Question) + ` a on a.id::text = x.id` + postOwnerJoins("a", viewer, atCut) + `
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
// time, then by id descending: an ask's current answer, a comment at its current body with the
// mark of a delete, or a person's decline of an ask, each (kind, id) once (queries). A message a
// build before release 1 writes is listed once, as the comment of the same id. At a cut it reads
// cutQueries.
// Readers that declare commandOutcomes also receive failed accepted commands with a recorded
// outcome or the exact stopped receipt. Other readers omit them unless another source lists them.
// A reader that declares targetedComments gets each item that the session's own attempt reached, or
// that its own intent lists, as a comment marked Targeted. Without it, an item that a message frame
// brought to the session comes as a build before release 1 gives it, a message marked Targeted, and
// every other post as a comment with no mark, since the session saw it as a mention or has not seen
// it yet (itemRows).
// A session that a session_projects pair, a session_reached_projects pair, a credential it used
// (agent_sessions) or the listener's stored list places in a private project viewer does not see
// lists nothing, unless viewer is that session; one that none of them places there keeps its list but
// for the direct posts that viewer may not read (readableComment).
// A post on a file of such a session's conversation is left out of every other session's list by
// the same rule. List reads in one repeatable-read snapshot, so the session's place and the items
// are of the same moment.
//
// An item reached several ways carries one relation, the most specific to the session, in this order
// of precedence. A session owns an ask when it wrote the ask or follows it (ownsAsk), and only an
// owner is told that an ask is its own. A comment is replied_on_your_ask when it is in the thread of
// an ask the session owns. Else a message, or a comment with no issue and no document (a post of a
// direct conversation), is replied_to_your_message when it answers a post the session wrote and
// sent_you_a_message otherwise, as a direct message is. Else a comment is mentioned_you when a
// mention delivered it to the session (it named this session in particular), else
// replied_in_a_comment_thread when it replies to another comment, else commented_on_a_document when
// it is on a document (anchored on one, or on a project document), else commented_on_an_issue. An
// answer is answered_your_ask for an owner and answered_an_ask for any other session. A decline is
// declined_your_ask for an owner, with the words Dispatch wrote for the asking agent, and
// declined_an_ask, without those words, for any other session. The follower route delivers an ask's
// answer, decline and replies to its followers; the session route, the claimant route and a credit
// on the issue's primary document each deliver some of them to sessions that do not own the ask.
// List reads the list the current state decides (queries); a read that hands out a cursor reads it
// as of its position instead (ListAsOf).
func List(ctx context.Context, pool *store.Pool, viewer model.Viewer, session string, since time.Time, commandOutcomes, targetedComments bool) ([]model.SessionAnswer, error) {
	var items []model.SessionAnswer
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		items, err = list(ctx, tx, viewer, session, since, nil, readerFlags{commandOutcomes: commandOutcomes, targetedComments: targetedComments})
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
func ListAsOf(ctx context.Context, pool *store.Pool, viewer model.Viewer, session string, horizon int64, since, floor time.Time, commandOutcomes, targetedComments bool) (Position, []model.SessionAnswer, error) {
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
		items, err = list(ctx, tx, viewer, session, since, &asOfPosition{id: position.ID, moved: moved}, readerFlags{commandOutcomes: commandOutcomes, targetedComments: targetedComments})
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

// asOfPosition is the position a list is read as of (asOfQueries): its event id, and the posts that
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

// list reads the list at a cut as of the cut (cutQueries), else as of the position asOf
// (asOfQueries), or as the current state decides it where asOf is nil (queries). A session out of
// viewer's sight (OutOfSight) lists nothing.
func list(ctx context.Context, q store.Queryer, viewer model.Viewer, session string, since time.Time, asOf *asOfPosition, reader readerFlags) ([]model.SessionAnswer, error) {
	hidden, err := OutOfSight(ctx, q, viewer, session)
	if err != nil {
		return nil, err
	}
	if hidden {
		return []model.SessionAnswer{}, nil
	}
	seen := access.VisibilityArgument(viewer)
	statement, arguments := queries.of(reader), []any{session, since, seen}
	if cut, atCut := asof.CutFrom(ctx); atCut {
		statement, arguments = cutQueries.of(reader), []any{session, since, cut.Time(), seen}
	} else if asOf != nil {
		statement, arguments = asOfQueries.of(reader), append(arguments, asOf.id, asOf.moved)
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
		repliesToSession, owns, direct                     bool
	)
	if err := row.Scan(
		&item.Kind, &item.ID, &item.At, &item.EditedAt, &deletedAt, &deletedBy,
		&author, &body, &dispatchWords, &answer, &rowAnswer, &item.Replaced,
		&askID, &askQuestion, &issueKey, &issueTitle, &docProject, &docSlug, &docName,
		&mentioned, &inCommentThread, &onDocument, &repliesToSession, &owns,
		&item.CommandOutcome, &direct, &item.Targeted,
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
		case item.Kind == model.SessionAnswerKindMessage && !repliesToSession:
			item.Relation = model.SessionAnswerRelationSentYouMessage
		// A reply in the thread of an ask the session owns outranks a mention: it is a reply on
		// the session's own ask however it arrived. owns is false for a comment outside an ask's
		// thread, whose ask the comment arm's left join leaves null (ownsAsk), so owns alone says
		// the comment is in such a thread. Any other session reads the reason that delivered it.
		case owns:
			item.Relation = model.SessionAnswerRelationRepliedOnYourAsk
		case repliesToSession:
			item.Relation = model.SessionAnswerRelationRepliedToYourMessage
		case direct:
			item.Relation = model.SessionAnswerRelationSentYouMessage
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
// issue, or under the project document holding it. A comment on no issue and no document is a
// post of the session's direct conversation: it has no owner and no address, and links to the
// session's conversation.
func place(kind, id, session string, issueKey, issueTitle, docProject, docSlug, docName *string) (*model.OpenAskOwner, *string, string) {
	segment := kind
	// A decline is about an ask, as an answer is, so it lives at that ask's address.
	if kind == model.SessionAnswerKindAnswer || kind == model.SessionAnswerKindDeclined {
		segment = "ask"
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
