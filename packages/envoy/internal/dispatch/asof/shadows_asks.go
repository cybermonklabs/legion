package asof

import "slices"

// askStateTypes are the events whose payload is the whole ask (model.AskEventPayload, flat, and
// the edit's and the answer's payloads that embed it). The follower events carry no ask and are
// not among them.
var askStateTypes = []string{
	"ask.opened", "ask.answered", "ask.edited", "ask.resolved",
	"ask.handed_back", "ask.asked_of", "ask.anchor_refreshed",
}

// AskStateTypes are the event types the asks shadow reads an ask's state from. The predicate of
// the partial index events_ask_state (migration 20261120004316) names exactly these types, in
// this order, and so do the owner lookups that read it (dispatch_ask_state_at,
// dispatch_ask_state_after, dispatch_ask_handed_back_at, dispatch_ask_opened_by_session_at,
// dispatch_ask_events_at, dispatch_ask_unchanged_after, migrations 20261129182417 and
// 20261203222830), so that the planner can prove that the index serves those reads: a change here
// needs a new index and new lookups. That predicate also holds created_at is not null, so each
// read of the index compares created_at, as those lookups do.
func AskStateTypes() []string { return slices.Clone(askStateTypes) }

// AskEventsAtCut is a from item for a read at a cut of the events of each ask whose id the text[]
// expression ids holds, at the cut cut (a timestamptz literal or parameter): the ask's state
// events (askStateTypes) at or before the cut, aliased e, with their id, type, created_at, payload
// and actor. A read of some of the types, such as an ask's edits, its answers or its opening
// event, tests the types outside it, with its other tests, its order, its grouping and any
// distinct on. Each id is read once, as a test of payload->>'id' = any(ids) reads each event once
// however many times ids holds its ask.
//
// It reads the row of each ask by its id under the viewer's row security (asks_pkey), so an id
// that is no uuid, or that names no ask the viewer reads, names no event, and that row's events
// through dispatch_ask_events_at, an owner-run function given the row's id alone (plan D6, form
// F2): the payload's ->> is not leakproof, so row security would leave the request role no index
// for it, and the function reads events_ask_state as the owner, keyed by the ask's id at every
// cut. The id is cast in a lateral subquery of its own, which `offset 0` keeps a column, so the
// join of asks on it is a uuid_eq over a value already computed, which is leakproof and keeps
// asks_pkey (plan D6, form F1). The function reads the ask's state events in a subquery of its own
// that names the ask's id and its state types alone, and tests the cut outside that subquery:
// beside the ask's id, a test of the time can be planned near the start of the log through
// events_created_at, every event before the cut, or through another index by created_at. The from
// item names public.asks by its schema, so that the binding at a cut (Bind) reads no shadow in its
// place. It serves a read at a cut alone (api's askEventsSource says why).
func AskEventsAtCut(ids, cut string) string {
	return `(select ev.id, ev.type, ev.created_at, ev.payload, ev.actor
		from (select distinct u.id from unnest(` + ids + `) as u(id)) u
		cross join lateral (select case when pg_input_is_valid(u.id, 'uuid') then u.id::uuid end as uuid offset 0) u_id
		join public.asks k on k.id = u_id.uuid
		cross join lateral public.dispatch_ask_events_at(k.id::text, ` + cut + `) ev) e`
}

// AsksWordingUnknownStatement reads which asks hold a wording at a cut that no record gives. Of
// the asks whose ids $1 holds (text[]), it answers the id of each ask whose wording at the cut $2
// (timestamptz) is unknown: a write with no event changed that wording, and that write can be
// later than the cut. A past-time answer leaves out the wording of each such ask (api's
// askFieldsAtTheCut, sessionAnswersAtTheCut and searchAsksAtTheCut).
//
// The wording is the question, the options, multiple and the urgency. The restore of a decided
// ask's wording (docs' decidedWordingRestore, at boot and at a document's settlement) writes them
// back to the wording before the ask's first edit after its decision, and no event carries the
// change. So at each cut after the restore and before the ask's next event, the asks shadow gives
// the wording that the restore undid. Let w be the wording of the ask's newest state event at the
// cut, which the shadow gives. The wording just after the cut, by the record, is:
//   - that of n, the ask's first state event after the cut, when n is an ask.edited whose
//     previous wording records a question: the previous wording, where each of options, multiple
//     and urgency that it does not record counts as w's;
//   - that of any other n, its own: no other state event changes the wording;
//   - with no n, that of the present row.
//
// Where that wording is not w, a write with no event changed the wording after w's event, at a
// time the records do not give. The wording at the cut is then unknown, and the answer leaves out
// the four members (reason E). The options are compared with no part id: a payload's options
// carry each option's part id, and the row's options and an edit's previous options do not.
//
// It reads each ask's row by its id under the viewer's row security (asks_pkey), and that row's
// events through owner-run functions given the row's id alone (plan D6, form F2):
// dispatch_ask_state_at and dispatch_ask_state_after read events_ask_state as the owner, since the
// payload's ->> is not leakproof and row security would leave the request role no index for it. An
// id that is no uuid, or names no ask the viewer reads, names no row. It names public.asks by its
// schema, so that the store's binding at a cut does not read a shadow in its place (Bind).
var AsksWordingUnknownStatement = `select a.id
	from unnest($1::text[]) as a(id)
	join public.asks r on r.id = (case when pg_input_is_valid(a.id, 'uuid') then a.id::uuid end)
	left join lateral public.dispatch_ask_state_at(r.id::text, $2::timestamptz) s on true
	left join lateral public.dispatch_ask_state_after(r.id::text, $2::timestamptz) n on true
	where case
		when s.payload is null then false
		when n.type is null then ` + askWordingDiffers(askWordingAt, askWordingOfTheRow) + `
		when n.type = 'ask.edited' and n.payload->'previous' ? 'question' then ` + askWordingDiffers(askWordingAt, askWordingBeforeTheEdit) + `
		else ` + askWordingDiffers(askWordingAt, askWordingOf(`n.payload`)) + `
	end`

// askWording is the wording of an ask as four SQL expressions: its question, its options (a JSON
// array), whether it takes several options, and its urgency.
type askWording struct{ question, options, multiple, urgency string }

// askWordingOf is the wording that the JSON object payload holds, as the asks shadow gives it:
// each key that a payload of an older shape lacks reads as the column's default.
func askWordingOf(payload string) askWording {
	return askWording{
		question: `coalesce(` + payload + `->>'question', '')`,
		options:  jsonArray(payload + `->'options'`),
		multiple: `coalesce((` + payload + `->>'multiple')::boolean, false)`,
		urgency:  `coalesce(` + payload + `->>'urgency', 'med')`,
	}
}

// The wordings that AsksWordingUnknownStatement compares: the ask's at the cut, of its newest
// state event at the cut (s), which the asks shadow gives too; its row's (r); and the previous
// wording of its first edit after the cut (n), where each part that the edit does not record is
// the wording at the cut's.
var (
	askWordingAt            = askWordingOf(`s.payload`)
	askWordingOfTheRow      = askWording{question: `r.question`, options: `r.options`, multiple: `r.multiple`, urgency: `r.urgency`}
	askWordingBeforeTheEdit = askWording{
		question: `(n.payload->'previous'->>'question')`,
		options:  `(case when jsonb_typeof(n.payload->'previous'->'options') = 'array' then n.payload->'previous'->'options' else ` + askWordingAt.options + ` end)`,
		multiple: `coalesce((n.payload->'previous'->>'multiple')::boolean, ` + askWordingAt.multiple + `)`,
		urgency:  `coalesce(n.payload->'previous'->>'urgency', ` + askWordingAt.urgency + `)`,
	}
)

// askWordingDiffers is the SQL test that wording a is not wording b, the options of each read
// with no part id (optionsWithoutIDs).
func askWordingDiffers(a, b askWording) string {
	return `((` + a.question + `, ` + optionsWithoutIDs(a.options) + `, ` + a.multiple + `, ` + a.urgency + `) is distinct from (` +
		b.question + `, ` + optionsWithoutIDs(b.options) + `, ` + b.multiple + `, ` + b.urgency + `))`
}

// optionsWithoutIDs is the JSON array of options options with no id in any option, in their
// order.
func optionsWithoutIDs(options string) string {
	return `(select coalesce(jsonb_agg(o.value - 'id' order by o.ordinality), '[]'::jsonb)
		from jsonb_array_elements(` + options + `) with ordinality o)`
}

// AskAnchorBlocksNotGivenStatement reads, of the asks whose ids $1 holds (uuid[]), the id of each
// ask whose anchor's block id at the cut $2 (timestamptz) no record gives (reason E), by the rule
// of CommentAnchorBlocksNotGivenStatement: the backfill of anchor blocks writes an ask's row as it
// writes a comment's. It reads each ask's row through asks_pkey under the viewer's row security,
// and its events through dispatch_ask_state_at and dispatch_ask_state_after, which read
// events_ask_state as the owner. The backfill writes no wording of an ask, so the statement is
// apart from AsksWordingUnknownStatement: a block id that the backfill wrote leaves the ask's
// wording known.
var AskAnchorBlocksNotGivenStatement = anchorBlocksNotGiven("asks", "dispatch_ask_state_at", "dispatch_ask_state_after")

// asksShadow is decision 2's asks: the newest ask.* payload of each ask at the cut, by event id,
// the follower events excepted. An ask none of whose events is at the cut did not exist then.
// Columns no write changes after the insert (id, issue_key, author, created_at, artifact_id, kind,
// written_version, which its insert trigger sets) are the row's. Every other column is the
// payload's, a key a payload of an older shape lacks reading as the column's default (asked_of,
// asked_of_by and asked_of_at before event 438,269), with these exceptions:
//   - block_artifact_id: the payload's block_artifact.id where the payload carries one; the
//     payload carries the field only where its writer hydrated it, so elsewhere the row's.
//   - search: what the asks_search trigger computes, from the question, options and answer at
//     the cut.
//   - handed_back_reply_id: no payload carries it. A hand-back records the thread's newest reply
//     as it runs, under the owner lock every reply takes (handBackApprovalAsk, api/reviews.go), so
//     at the cut it is the reply whose creating event is the last of the ask's thread before the
//     newest ask.handed_back at the cut (one owner's events commit in id order); null when no
//     hand-back is at the cut.
//   - approval: the payload's as written. An approval written before event 186,599 holds no
//     documents, which migration 20261102110100 filled in the row with no event: the field is
//     absent at such a cut (reason B).
//   - node_kind and node_address: none. A read of the present takes the answer state of an ask
//     whose row names its node from that node (api's askNodeAnswerColumn, asks.NodeAnswer), and a
//     read at a cut takes it from this shadow: the node's tuples give no answer state that the
//     boot step's backfill folded into one fact, and every write of an answer state appends the
//     ask's state event with the row that the node projects into (asks.Settle). So the shadow
//     names no node, every read at a cut reads the answer off the row, and no read at a cut reads
//     a tuple (graphTuplesShadow, which holds none).
//   - answer and resolution: the payload's, laid as a read of the present lays the node's over the
//     row (asks.NodeAnswer.ApplyTo) where the present row names its node: the answer only on an
//     ask answered at the cut, and the resolution only on one resolved then. The row keeps an
//     answer when its ask is reopened, handed back or resolved, and its node does not. A row that
//     names no node, one past the store's bound (graphstore.AskFacts) among them, is read as its
//     row holds it at the present, and so the payload's are given whole.
//
// It reads the ask's row, and its replies' rows for the hand-back, under the viewer's row
// security, and their events through owner-run functions given those rows' ids alone (plan D6,
// form F2): the ask's newest state event (dispatch_ask_state_at), its newest hand-back
// (dispatch_ask_handed_back_at) and each reply's creating event (dispatch_comment_created_at).
func asksShadow(cut string) string {
	question, options := askWordingAt.question, askWordingAt.options
	answer := jsonValue(`s.payload->'answer'`)
	state := `coalesce(s.payload->>'state', 'open')`
	return `select a.id as id,
		a.issue_key as issue_key,
		a.author as author,
		` + question + ` as question,
		` + options + ` as options,
		` + askWordingAt.multiple + ` as multiple,
		` + askWordingAt.urgency + ` as urgency,
		` + jsonValue(`s.payload->'anchor'`) + ` as anchor,
		` + state + ` as state,
		case when a.node_kind is null or ` + state + ` = 'answered' then ` + answer + ` end as answer,
		a.created_at as created_at,
		case when a.node_kind is null or ` + state + ` = 'resolved' then ` + jsonValue(`s.payload->'resolution'`) + ` end as resolution,
		a.artifact_id as artifact_id,
		(s.payload->>'edited_at')::timestamptz as edited_at,
		a.kind as kind,
		` + jsonValue(`s.payload->'approval'`) + ` as approval,
		s.payload->>'block_id' as block_id,
		coalesce((s.payload->'block_artifact'->>'id')::uuid, a.block_artifact_id) as block_artifact_id,
		public.search_vector('', public.search_text(` + question + ` || ' ' || public.ask_search_suffix(` + options + `, ` + answer + `))) as search,
		case when a.kind = 'approval' then (
			select (r.payload->>'id')::uuid
			from public.dispatch_ask_handed_back_at(a.id::text, ` + cut + `) h
			cross join lateral (
				select ce.payload from public.comments c
				cross join lateral ` + commentCreatedEvent("c.id", "'infinity'::timestamptz") + ` ce
				where c.ask_id = a.id and ce.id < h.id
				order by ce.id desc limit 1
			) r
		) end as handed_back_reply_id,
		a.written_version as written_version,
		s.payload->>'asked_of' as asked_of,
		s.payload->>'asked_of_by' as asked_of_by,
		(s.payload->>'asked_of_at')::timestamptz as asked_of_at,
		null::text as node_kind,
		null::text as node_address,
		null::text as rule_project
	from public.asks a
	cross join lateral public.dispatch_ask_state_at(a.id::text, ` + cut + `) s`
}

// AskUnchangedAfter is the SQL test that the newest state event (askStateTypes) of the ask whose
// present row the alias ask names is the same at the cut cut (a timestamptz literal) as now: the
// ask has a state event at or before the cut, which the asks shadow requires of an ask at the
// cut, and none after it. It is false for an ask with no state event, which the shadow holds at no
// cut. Where it holds, the newest state event at the cut (s) is the ask's newest of all, so each
// column the shadow takes from a payload is that event's, and each other column the row's own,
// but handed_back_reply_id, which the shadow reads from the ask's thread as its newest hand-back
// recorded it.
//
// It does not make the whole present row the ask at the cut: the row keeps an answer that the
// shadow lays aside with the node's state (answer and resolution), the restore of a decided
// wording writes the question and the options with no event (AsksWordingUnknownStatement), and a
// migration filled in approvals with no event. A reader that takes columns of the present row in
// place of the shadow's where this holds says why each column it takes is the newest payload's
// (api's searchAsOfRowThen).
//
// The present row is read under the viewer's row security, and its state events through
// dispatch_ask_unchanged_after, an owner-run function given the row's id alone (plan D6, form F2),
// which reads events_ask_state as the owner, one probe of the ask's id, and tests their times with
// bool_and (CommentUnchangedAfter says why). Its condition holds `e.created_at > '-infinity'`, true
// of every event: a comparison of created_at in the where clause is what proves the index's
// predicate `created_at is not null` to the planner (migration 20261120004316). With
// `created_at is not null` written in its place, PostgreSQL 18.7 dropped that test of a column that
// is not null and read all of events for each ask; and a probe that compared created_at with the
// cut itself, for an event after it, was read through events_created_at, every event after the
// cut for each ask.
func AskUnchangedAfter(ask, cut string) string {
	return `coalesce((select u.unchanged from public.dispatch_ask_unchanged_after(` + ask + `.id::text, ` + cut + `) u), false)`
}

// askFollowersShadow is decision 2's ask_followers: of each ask, the sessions that followed it at
// the cut. Every follow is one of three writes, each in a transaction that appends the event
// read here: a session that opens the ask (ask.opened, its author), a session that writes in its
// thread (the reply's comment.created or comment.answered, its author), and a follow or an
// unfollow (ask.follower_added, ask.follower_removed; a renewed approval request appends
// ask.follower_added for its session). The insert keeps the first follow's time (on conflict do
// nothing, asks/followers.go), so since is the earliest follow after the session's last unfollow
// at the cut, and a session whose last word at the cut is an unfollow follows not. It names no
// follower node (node_kind and node_address), as the asks shadow names no ask node: no read at a
// cut reads a tuple.
//
// It reads the ask's row and its replies' rows under the viewer's row security, and their events
// through owner-run functions given those rows' ids alone (plan D6, form F2): the ask's opening
// by a session (dispatch_ask_opened_by_session_at), each reply's creating event
// (dispatch_comment_created_at) and the ask's follows and unfollows (dispatch_ask_follows_at).
func askFollowersShadow(cut string) string {
	return `select a.id as ask_id, f.session_id as session_id, f.since as since,
		null::text as node_kind, null::text as node_address, null::text as rule_project
	from public.asks a
	cross join lateral (
		select v.session_id, min(v.created_at) filter (where v.follows and v.id > v.left_at) as since
		from (
			select w.session_id, w.follows, w.id, w.created_at,
				coalesce(max(w.id) filter (where not w.follows) over (partition by w.session_id), 0) as left_at
			from (
				select o.session_id, true as follows, o.id, o.created_at
				from public.dispatch_ask_opened_by_session_at(a.id::text, ` + cut + `) o
				union all
				select e.payload->'author'->>'id', true, e.id, e.created_at
				from public.comments c
				cross join lateral ` + commentCreatedEvent("c.id", cut) + ` e
				where c.ask_id = a.id and e.payload->'author'->>'kind' = 'session'
				union all
				select x.session_id, x.follows, x.id, x.created_at
				from public.dispatch_ask_follows_at(a.id::text, ` + cut + `) x
			) w
			where coalesce(w.session_id, '') <> ''
		) v
		group by v.session_id
	) f
	where f.since is not null`
}

// askFollowerTypes are the events of a follow and an unfollow, which name the ask as ask_id in
// their payload. The predicate of the partial index events_ask_follower names exactly these
// types, in this order, and so does the owner lookup that reads it (dispatch_ask_follows_at), so
// that the planner can prove that the index serves askFollowersShadow's read of them: a change
// here needs a new index and a new lookup.
var askFollowerTypes = []string{"ask.follower_added", "ask.follower_removed"}

// AskFollowerTypes are the event types the ask followers shadow reads a follow and an unfollow
// from, in the order of the predicate of events_ask_follower.
func AskFollowerTypes() []string { return slices.Clone(askFollowerTypes) }

// commentCreatedEvent is the event that created the comment whose id the uuid expression id
// answers (comment.created, or the comment.answered of a delivery callback's reply), at or before
// cut: its id, its created_at and its payload, which dispatch_comment_created_at reads by the
// comment's id in their payload through events_comment_state, as the owner. It is a function of
// one row, for a lateral join: PostgreSQL keeps no statistics of payload->>'id', and a plain join
// of the comments to their events it planned as a hash of every comment.created.
func commentCreatedEvent(id, cut string) string {
	return `public.dispatch_comment_created_at(` + id + `::text, ` + cut + `)`
}
