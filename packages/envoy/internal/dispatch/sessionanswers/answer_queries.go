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

type loginStatements struct {
	withLogin, withoutLogin statements
}

func loginStatementsOf(build func(readerFlags, bool) string) loginStatements {
	return loginStatements{
		withLogin:    statementsOf(func(reader readerFlags) string { return build(reader, true) }),
		withoutLogin: statementsOf(func(reader readerFlags) string { return build(reader, false) }),
	}
}

func (s *loginStatements) of(reader readerFlags) string {
	return s.withLogin.of(reader)
}

func (s *loginStatements) forViewer(reader readerFlags, viewer model.Viewer) string {
	// VisibilityArgument encodes nil as JSON null, for which LoginClause is true.
	if viewer.LoginProjects == nil {
		return s.withoutLogin.of(reader)
	}
	return s.of(reader)
}

func loginCTE(checkLogin bool) string {
	if !checkLogin {
		return ""
	}
	return access.LimitedPeopleCTE + ", "
}

// presentQuery is the statement of queries for reader, as of the event id bound where bound is not
// empty, its sources narrowed by filter.
func presentQuery(reader readerFlags, bound string, filter sourceFilter, checkLogin bool) string {
	return `
	with ` + loginCTE(checkLogin) + `reached_by_destination as (` + recipientsArm(false, bound) + `
	), ` + itemSources(presentAnswerEvents, reader.commandOutcomes, false, filter, bound) + itemRows("$3", false, reader, bound, checkLogin) + itemOrder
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
	), ` + itemSources(cutAnswerEvents, reader.commandOutcomes, true, cutSources, "") + itemRows("$4", true, reader, "", true) + itemOrder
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
// queries keep presentAnswerEvents, since only a read at a cut may take events_ask_state (migration
// 20261120004316).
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
