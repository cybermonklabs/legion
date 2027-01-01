package sessionanswers

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// declinedResolution is the SQL predicate, on a resolution the events carry, that holds for an
// ask a person declined to answer (model.AskResolutionDeclined).
const declinedResolution = `resolution->>'kind' = '` + model.AskResolutionDeclined + `'`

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

const deliveredSince = `$2::timestamptz - interval '1 hour'`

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
		select x.id, latest.answer->>'at' as answer_at, latest.answer->>'user' as answer_by, latest.answer as event_answer
		from (select distinct id from reached_by_destination where type = 'ask.answered') x
		cross join lateral (
			select case (array_agg(state_event.type order by state_event.id desc))[1]
				when 'ask.answered' then (array_agg(state_event.payload->'answer' order by state_event.id desc))[1]
				else (array_agg(case when state_event.type = 'ask.opened' then ` + withdrawnAnswerWithTime("state_event") + ` end
					order by state_event.id desc)
					filter (where state_event.type = 'ask.answered' or (state_event.type = 'ask.opened' and state_event.payload ? 'withdrawn_answer')))[1]
			end as answer
			from events state_event
			where state_event.type in ('ask.opened', 'ask.answered', 'ask.resolved') and state_event.payload->>'id' = x.id
			  and state_event.id <= ` + bound + `
		) latest
		where latest.answer is not null and latest.answer <> 'null'::jsonb
	)`
		answerEvents += ` and e.id <= ` + bound
		moved = movedAttempts(filter.movedPosts, bound)
	}
	return moved + `mentioned as (` + mentionsTaken + `
		union
		` + pendingIntents(`i.post_id::text`, `i.post_kind = '`+model.IntentPostComment+`'`, mentionAttempts, atCut, filter.mentionIntents, bound) + `
	), ` + answers + `, answer_events as materialized (
		select e.id as event_id, e.payload->>'id' as id, e.actor, e.payload->'answer' as answer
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

func withdrawnAnswerWithTime(event string) string {
	return `(` + event + `.payload->'withdrawn_answer' || jsonb_build_object('withdrawn_at', ` + event + `.created_at))`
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
