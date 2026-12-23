package asof

import "slices"

var askStateTypes = []string{
	"ask.opened", "ask.answered", "ask.edited", "ask.resolved",
	"ask.handed_back", "ask.asked_of", "ask.anchor_refreshed",
}

func AskStateTypes() []string { return slices.Clone(askStateTypes) }

func askEvents(id string) string { return ownEvents("id", id, askStateList, true) }

func AskEventsAtCut(ids, cut string) string {
	return `(select ev.id, ev.type, ev.created_at, ev.payload, ev.actor
		from (select distinct u.id from unnest(` + ids + `) as u(id)) u
		cross join lateral (` + askEvents("u.id") + `) ev
		where ev.created_at <= ` + cut + `) e`
}

func ApprovalAsksNamingDocuments(ids string) string {
	return `select e.payload->>'id' as candidate_id from events e
		where e.type in ` + askStateList + `
		  and e.payload ? 'approval'
		  and (jsonb_path_query_array(e.payload, '$.approval.documents[*].artifact_id') ||
		       jsonb_path_query_array(e.payload, '$.approval.artifact_id')) ?| ` + ids
}

var AsksWordingUnknownStatement = AsksWordingUnknownSQL("$1::text[]", "$2::timestamptz")

func AsksWordingUnknownSQL(ids, cut string) string {
	return `select a.id
	from unnest(` + ids + `) as a(id)
	left join lateral (
		select ev.payload from (` + askEvents("a.id") + `) ev
		where ev.created_at <= ` + cut + `
		order by ev.id desc limit 1
	) s on true
	left join lateral (
		select ev.type, ev.payload from (` + askEvents("a.id") + `) ev
		where ev.created_at > ` + cut + `
		order by ev.id limit 1
	) n on true
	left join public.asks r on n.type is null and s.payload is not null
		and r.id = (case when pg_input_is_valid(a.id, 'uuid') then a.id::uuid end)
	where case
		when s.payload is null then false
		when n.type is null then r.id is not null and ` + askWordingDiffers(askWordingAt, askWordingOfTheRow) + `
		when n.type = 'ask.edited' and n.payload->'previous' ? 'question' then ` + askWordingDiffers(askWordingAt, askWordingBeforeTheEdit) + `
		else ` + askWordingDiffers(askWordingAt, askWordingOf(`n.payload`)) + `
	end`
}

type askWording struct{ question, options, multiple, urgency string }

func askWordingOf(payload string) askWording {
	return askWording{
		question: `coalesce(` + payload + `->>'question', '')`,
		options:  jsonArray(payload + `->'options'`),
		multiple: `coalesce((` + payload + `->>'multiple')::boolean, false)`,
		urgency:  `coalesce(` + payload + `->>'urgency', 'med')`,
	}
}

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

func askWordingDiffers(a, b askWording) string {
	return `((` + a.question + `, ` + optionsWithoutIDs(a.options) + `, ` + a.multiple + `, ` + a.urgency + `) is distinct from (` +
		b.question + `, ` + optionsWithoutIDs(b.options) + `, ` + b.multiple + `, ` + b.urgency + `))`
}

func optionsWithoutIDs(options string) string {
	return `(select coalesce(jsonb_agg(o.value - 'id' order by o.ordinality), '[]'::jsonb)
		from jsonb_array_elements(` + options + `) with ordinality o)`
}

var commentCreatedTypes = []string{"comment.created", "comment.answered"}

// CommentCreatedTypes are the event types the asks, ask followers and comment deliveries shadows
// read a reply's creating event from.
func CommentCreatedTypes() []string { return slices.Clone(commentCreatedTypes) }

var (
	askStateList       = sqlList(askStateTypes)
	askFollowerList    = sqlList(askFollowerTypes)
	commentCreatedList = sqlList(commentCreatedTypes)
)

// askHistoryWording is the wording of the asks_history row aliased s, as askWordingOf reads it of
// the payload the row copies.
var askHistoryWording = askWording{
	question: `coalesce(s.question, '')`,
	options:  jsonArray(`s.options`),
	multiple: `coalesce(s.multiple, false)`,
	urgency:  `coalesce(s.urgency, 'med')`,
}

var AskAnchorBlocksNotGivenStatement = anchorBlocksNotGiven("asks", askEvents)

// asksShadow is decision 2's asks: the newest ask.* event of each ask at the cut, by event id, the
// follower events excepted, as asks_history holds it: the typed copy of each state event's payload
// and of each reply's creating event (migration 20261214100006). An ask none of whose events is at
// the cut did not exist then. Columns no write changes after the insert (id, issue_key, author,
// created_at, artifact_id, kind, written_version, which its insert trigger sets) are the row's.
// Every other column is the payload's, a key a payload of an older shape lacks reading as the
// column's default (asked_of, asked_of_by and asked_of_at before event 438,269), with these
// exceptions:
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
//     whose row names its node from that node (asks.NodeAnswerColumn, asks.NodeAnswer), and a
//     read at a cut takes it from this shadow: the node's tuples give no answer state that the
//     boot step's backfill folded into one fact, and every write of an answer state appends the
//     ask's state event with the row that the node projects into (asks.Settle). So the shadow
//     names no node, every read at a cut reads the answer off the row, and no read at a cut reads
//     a tuple (graph_tuples' shadow, noRowAtAnyCut, which holds none).
//   - answer and resolution: the payload's, laid as a read of the present lays the node's over the
//     row (asks.NodeAnswer.ApplyTo) where the present row names its node: the answer only on an
//     ask answered at the cut, and the resolution only on one resolved then. The row keeps an
//     answer when its ask is reopened, handed back or resolved, and its node does not. A row that
//     names no node, one past the store's bound (graphstore.AskFacts) among them, is read as its
//     row holds it at the present, and so the payload's are given whole.
func asksShadow(cut string) string {
	question, options := askHistoryWording.question, askHistoryWording.options
	answer := jsonValue(`s.answer`)
	state := `coalesce(s.state, 'open')`
	return `select a.id as id,
		a.issue_key as issue_key,
		a.author as author,
		` + question + ` as question,
		` + options + ` as options,
		` + askHistoryWording.multiple + ` as multiple,
		` + askHistoryWording.urgency + ` as urgency,
		` + jsonValue(`s.anchor`) + ` as anchor,
		` + state + ` as state,
		case when a.node_kind is null or ` + state + ` = 'answered' then ` + answer + ` end as answer,
		a.created_at as created_at,
		case when a.node_kind is null or ` + state + ` = 'resolved' then ` + jsonValue(`s.resolution`) + ` end as resolution,
		a.artifact_id as artifact_id,
		s.edited_at as edited_at,
		a.kind as kind,
		` + jsonValue(`s.approval`) + ` as approval,
		s.block_id as block_id,
		coalesce(s.block_artifact_id, a.block_artifact_id) as block_artifact_id,
		public.search_vector('', public.search_text(` + question + ` || ' ' || public.ask_search_suffix(` + options + `, ` + answer + `))) as search,
		case when a.kind = 'approval' then (
			select r.item_id::uuid
			from (
				select ev.event_id from public.asks_history ev
				where ev.item_id = a.id::text and ev.kind in ` + askStateList + `
					and ev.kind = 'ask.handed_back' and ev.created_at <= ` + cut + `
				order by ev.event_id desc limit 1
			) h
			cross join lateral (
				select ce.item_id from public.comments c
				cross join lateral (` + replyCreatedInHistory("asks_history", ", ce.item_id", "c", "") + `) ce
				where c.ask_id = a.id and ce.event_id < h.event_id
				order by ce.event_id desc limit 1
			) r
		) end as handed_back_reply_id,
		a.written_version as written_version,
		s.asked_of as asked_of,
		s.asked_of_by as asked_of_by,
		s.asked_of_at as asked_of_at,
		null::text as node_kind,
		null::text as node_address
	from public.asks a
	cross join lateral (
		select h.* from public.asks_history h
		where h.item_id = a.id::text and h.kind in ` + askStateList + ` and h.created_at <= ` + cut + `
		order by h.event_id desc limit 1
	) s`
}

// asksPayloadShadow is asksShadow by the payload derivation, by the same rules: each column that
// asksShadow takes from asks_history it takes from the newest state event's payload at the cut
// itself, read from public.events by the ask's id in their payload through events_ask_state
// (askEvents), and the hand-back's reply from its creating event through events_comment_state
// (commentCreatedEvent).
func asksPayloadShadow(cut string) string {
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
			from (
				select ev.id from (` + askEvents("a.id") + `) ev
				where ev.type = 'ask.handed_back' and ev.created_at <= ` + cut + `
				order by ev.id desc limit 1
			) h
			cross join lateral (
				select ce.payload from public.comments c
				cross join lateral (` + commentCreatedEvent("c", "") + `) ce
				where c.ask_id = a.id and ce.id < h.id
				order by ce.id desc limit 1
			) r
		) end as handed_back_reply_id,
		a.written_version as written_version,
		s.payload->>'asked_of' as asked_of,
		s.payload->>'asked_of_by' as asked_of_by,
		(s.payload->>'asked_of_at')::timestamptz as asked_of_at,
		null::text as node_kind,
		null::text as node_address
	from public.asks a
	cross join lateral (
		select ev.payload from (` + askEvents("a.id") + `) ev
		where ev.created_at <= ` + cut + `
		order by ev.id desc limit 1
	) s`
}

// askFollowersShadow is decision 2's ask_followers: of each ask, the sessions that followed it at
// the cut, read from ask_followers_history, the typed copy of each event below (migration
// 20261214100007). Every follow is one of three writes, each in a transaction that appends the
// event read here: a session that opens the ask (ask.opened, its author), a session that writes in
// its thread (the reply's comment.created or comment.answered, its author), and a follow or an
// unfollow (ask.follower_added, ask.follower_removed; a renewed approval request appends
// ask.follower_added for its session). The insert keeps the first follow's time (on conflict do
// nothing, asks/followers.go), so since is the earliest follow after the session's last unfollow
// at the cut, and a session whose last word at the cut is an unfollow follows not. It names no
// follower node (node_kind and node_address), as the asks shadow names no ask node: no read at a
// cut reads a tuple.
func askFollowersShadow(cut string) string {
	return `select a.id as ask_id, f.session_id as session_id, f.since as since,
		null::text as node_kind, null::text as node_address
	from public.asks a
	cross join lateral (
		select v.session_id, min(v.created_at) filter (where v.follows and v.id > v.left_at) as since
		from (
			select w.session_id, w.follows, w.id, w.created_at,
				coalesce(max(w.id) filter (where not w.follows) over (partition by w.session_id), 0) as left_at
			from (
				select ev.author_id as session_id, true as follows, ev.event_id as id, ev.created_at
				from public.ask_followers_history ev
				where ev.item_id = a.id::text and ev.kind = 'ask.opened' and ev.created_at <= ` + cut + `
					and ev.author_kind = 'session'
				union all
				select e.author_id, true, e.event_id, e.created_at
				from public.comments c
				cross join lateral (` + replyCreatedInHistory("ask_followers_history", ", ce.author_kind, ce.author_id", "c", cut) + `) e
				where c.ask_id = a.id and e.author_kind = 'session'
				union all
				select ev.session_id, ev.kind = 'ask.follower_added', ev.event_id, ev.created_at
				from public.ask_followers_history ev
				where ev.ask_id = a.id::text and ev.kind in ` + askFollowerList + ` and ev.created_at <= ` + cut + `
			) w
			where coalesce(w.session_id, '') <> ''
		) v
		group by v.session_id
	) f
	where f.since is not null`
}

// askFollowersPayloadShadow is askFollowersShadow by the payload derivation, by the same rules,
// which reads the ask's opening and its follows from public.events by the ask's id in their
// payload, through events_ask_state (askEvents) and events_ask_follower, and each reply's creating
// event through events_comment_state (commentCreatedEvent).
func askFollowersPayloadShadow(cut string) string {
	return `select a.id as ask_id, f.session_id as session_id, f.since as since,
		null::text as node_kind, null::text as node_address
	from public.asks a
	cross join lateral (
		select v.session_id, min(v.created_at) filter (where v.follows and v.id > v.left_at) as since
		from (
			select w.session_id, w.follows, w.id, w.created_at,
				coalesce(max(w.id) filter (where not w.follows) over (partition by w.session_id), 0) as left_at
			from (
				select ev.payload->'author'->>'id' as session_id, true as follows, ev.id, ev.created_at
				from (` + askEvents("a.id") + `) ev
				where ev.type = 'ask.opened' and ev.created_at <= ` + cut + `
					and ev.payload->'author'->>'kind' = 'session'
				union all
				select e.payload->'author'->>'id', true, e.id, e.created_at
				from public.comments c
				cross join lateral (` + commentCreatedEvent("c", cut) + `) e
				where c.ask_id = a.id and e.payload->'author'->>'kind' = 'session'
				union all
				select ev.payload->>'session_id', ev.type = 'ask.follower_added', ev.id, ev.created_at
				from (` + ownEvents("ask_id", "a.id", askFollowerList, false) + `) ev
				where ev.created_at <= ` + cut + `
			) w
			where coalesce(w.session_id, '') <> ''
		) v
		group by v.session_id
	) f
	where f.since is not null`
}

// askFollowerTypes are the events of a follow and an unfollow, which name the ask as ask_id in
// their payload. The predicate of the partial index events_ask_follower names exactly these
// types, in this order, so that the planner can prove that the index serves the read of them by
// askFollowersShadow's payload derivation: a change here needs a new index.
var askFollowerTypes = []string{"ask.follower_added", "ask.follower_removed"}

func AskFollowerTypes() []string { return slices.Clone(askFollowerTypes) }

// replyCreatedInHistory is the event that created the comment aliased comment, as the history
// table holds it: its event_id, its created_at and the columns that columns names (each after a
// comma, of the alias ce), read by the comment's id in their payload (item_id), its first creating
// event at or before cut when cut is not empty. It is one row, for a lateral join.
func replyCreatedInHistory(table, columns, comment, cut string) string {
	bound := ""
	if cut != "" {
		bound = ` and ce.created_at <= ` + cut
	}
	return `select ce.event_id, ce.created_at` + columns + ` from public.` + table + ` ce
					where ce.item_id = ` + comment + `.id::text and ce.kind in ` + commentCreatedList + bound + `
					order by ce.event_id limit 1`
}

// commentCreatedEvent is replyCreatedInHistory read from public.events, for the payload
// derivations of the asks and ask_followers shadows: the event that created the comment aliased
// comment, its id, its created_at and its payload, read by the comment's id in their payload
// (postEvents), at or before cut when cut is not empty, the time tested, the order and the limit
// outside that read. It is one row, for a lateral join: PostgreSQL keeps no statistics of
// payload->>'id', and a plain join of the comments to their events it plans as a hash of every
// comment.created.
func commentCreatedEvent(comment, cut string) string {
	bound := ""
	if cut != "" {
		bound = `
					where ce.created_at <= ` + cut
	}
	return `select ce.id, ce.created_at, ce.payload from (` + postEvents(comment+".id", commentCreatedList) + `) ce` + bound + `
					order by ce.id limit 1`
}
