package sessionanswers

import (
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// recipientsArm is the select of S1 (reached_by_destination): the event of each row of
// event_recipients that addresses the session $1 as a session, of a person's event of the five
// types created since an hour before the window's start $2, by its type, the id its payload names
// and the resolution an ask.resolved carries. An event's created_at is its transaction's now(),
// which precedes the clock_timestamp() of the comment it names, so itemRows holds each item to the
// window by the item's own time. Its tests of the row repeat the predicate of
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
		  and r.addressee = $1 and r.event_at >= ` + deliveredSince
	if atCut {
		return arm + ` and r.event_at <= $3::timestamptz
		  and (r.at_commit or (select d.published_at from event_delivery_state d where d.id = e.id) <= $3::timestamptz)`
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

<<<<<<< HEAD
// query reads, in one statement, every item a person wrote that Dispatch addressed to the session
// $1 since $2, of those the viewer $3 may read (access.VisibilityArgument), as the current state
// decides it: each attempt and each ask by its state now, at no position in the log (itemSources).
// Its three sources:
//
//   - S1 (reached_by_destination, recipientsArm): events a person wrote of a type that carries a
//     person's words to a session - ask.answered, comment.created, message.created,
//     message.answered (a reply to a message) and ask.resolved, of which the list takes the
//     declines alone (an ask a person chose not to answer) - created since an hour before the
//     window's start, of which event_recipients holds a row that addresses the session: the route,
//     claimant, credit, author, follower and answer-party rows the write records at the event's
//     commit, and the rows the outbox's lookup path records for an event with no mark, and for an issue's architect of any event, once the
//     session's copy reached the session and those the catch-up pass records for an event an older
//     build wrote or published, each of which records a copy that reached the session. A role's
//     row names no session, so the list never holds what an issue's role: route delivered. A row
//     is listed from its write, whatever then becomes of the event's copies: an item whose copy
//     the outbox could not send after the write's commit is still the session's to read. The arm
//     reads the session's rows in the window through event_recipients_session,
//     partial on a session's rows of a person's words and keyed by (addressee, event_at), and each
//     row's event through events_pkey, so it reads no row of another session and none before that
//     hour.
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
// The created_at of an event, of a delivery row and of an intent is its transaction's now(), which
// for a post's own event or first attempt can precede the comment's or message's own
// clock_timestamp() created_at by as long as that transaction ran, so the window is applied to the
// comment or message and not to its event or its delivery. Each arm still reads only the session's
// rows created since an hour before the window, a range of its index on (addressee, event_at), on
// (session_id, created_at desc) or on (target, created_at), so a long-lived session's earlier
// deliveries - a session that receives every broadcast copy holds tens of thousands - are not read
// on every request: a delivery of an item in the window was created in or after the transaction
// that wrote the item, and no such transaction runs for an hour.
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
=======
// asOfFilter holds asOfQueries' moved attempts to the posts $5 (movedAttempts), and narrows nothing
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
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
	with ` + access.LimitedPeopleCTE + `, reached_by_destination as (` + recipientsArm(false, bound) + `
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
	with ` + access.LimitedPeopleCTE + `, reached_by_destination as (` + recipientsArm(true, "") + `
	), ` + itemSources(cutAnswerEvents, reader.commandOutcomes, true, cutSources, "") + itemRows("$4", true, reader, "") + itemOrder
}

var cutSources = sourceFilter{taken: onAttemptedPosts("cd"), failed: onAttemptedPosts("failed")}

func onAttemptedPosts(attempt string) string {
	return ` and ` + attempt + `.comment_id = any(array(` + asof.PostsAttemptedTo("$1", deliveredSince, "$3::timestamptz") + `))`
}

// presentAnswerEvents is the from item and the where clause of answer_events at the present: the
// ask.answered events of the asks answer_ids lists, read by their type and their payload id
// through events_ask_payload_id.
const presentAnswerEvents = `events e
		where e.type = 'ask.answered' and e.payload->>'id' in (select id from answer_ids)`

// cutAnswerEvents is the from item and the where clause of answer_events at the cut $3 (cutQueries):
// the events of the asks answer_ids lists from asof.AskEventsAtCut, the type tested outside it.
var cutAnswerEvents = asof.AskEventsAtCut(`array(select id from answer_ids)`, `$3::timestamptz`) + `
		where e.type = 'ask.answered'`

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

const itemOrder = ` order by at desc, id desc`
