package asof

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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

// OpenAskCandidates selects, by the rows and the facts as they are now, the id of each ask of scope
// that can be open at the cut. A read at the cut joins it to build those asks and no other, and
// tests what it built, since the select can hold an ask too many and never one too few: each write
// that closes an ask states so in a fact answer_state of the current time, so no ask that is closed
// now was open later than its newest such fact. The margin is for a time from a server whose clock
// runs behind the database's, which dates the events.
//
// The facts come from public.graph_tuples: without its schema the name is the shadow, which has no
// row. They are listed once, materialized, and joined. With a.id in (select ...) in the or instead,
// PostgreSQL compares each ask with each fact once the list is longer than a hash may hold.
//
// scope is a condition on the ask a, its issue i and its document ar that names of the last two only
// i.project_key, ar.project_key and ar.session_id, and of the ask its keys and its author, each of
// which the shadows take from the row, so it answers of the row what it answers at the cut. The
// issue and the document are looked up by key for each ask (offset 0 keeps the planner from joining
// the tables): a hash of a whole table grows with every document and issue, asked about or not, and
// past the memory a hash may take it is written to disk.
func OpenAskCandidates(cut, scope string) string {
	return `with stated as materialized (
			select distinct fact.from_id from public.graph_tuples fact
			where fact.from_kind = 'ask' and fact.kind = 'answer_state' and fact.at >= ` + cut + ` - ` + rowClockMargin + `
		)
		` + askCandidates(cut, scope, `
		left join stated on stated.from_id = a.id::text`) + `
			and (` + model.AskRowOpenOf(`a`) + ` or stated.from_id is not null)`
}

// OpenThen is a CTE of every ask that can be open at the cut (OpenAskCandidates), and AnyOpenThen the
// value to compare an ask's id with in a statement that holds it. A list of the open asks of every
// project tests it beside its own conditions, so that it builds no ask that was closed by then: from
// an array PostgreSQL looks each ask up by its key before it reads the events of one.
func OpenThen(cut string) string {
	return `open_then as materialized (` + OpenAskCandidates(cut, `true`) + `)`
}

const AnyOpenThen = `any(array(select id from open_then))`

// AskCandidatesSince selects the id of each ask of scope (OpenAskCandidates) whose row is dated from
// since to an hour after the cut (rowClockMargin), and none where since is null. It is for a read
// that asks if there is one: the first that existed at the cut answers it, so such a read builds one
// ask and not each of them.
func AskCandidatesSince(cut, since, scope string) string {
	return askCandidates(cut, scope, "") + `
			and a.created_at >= ` + since
}

const rowClockMargin = `interval '1 hour'`

func askCandidates(cut, scope, joined string) string {
	return `select a.id from public.asks a` + joined + `
		left join lateral (select one.project_key from public.issues one where one.key = a.issue_key offset 0) i on true
		left join lateral (select one.project_key, one.session_id from public.artifacts one where one.id = a.artifact_id offset 0) ar on true
		where ` + scope + `
			and a.created_at <= ` + cut + ` + ` + rowClockMargin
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

var (
	askStateList       = sqlList(askStateTypes)
	askFollowerList    = sqlList(askFollowerTypes)
	commentCreatedList = sqlList(commentCreatedTypes)
)

var AskAnchorBlocksNotGivenStatement = anchorBlocksNotGiven("asks", askEvents)

var (
	askStateAt      = `coalesce(s.payload->>'state', 'open')`
	askAnswerAt     = askValueAt(`answer`, `answered`)
	askResolutionAt = askValueAt(`resolution`, `resolved`)
)

func askValueAt(value, state string) string {
	return `case when a.node_kind is null or ` + askStateAt + ` = '` + state + `' then ` + jsonValue(`s.payload->'`+value+`'`) + ` end`
}

func newestAskEvent(cut string) string {
	return `
	cross join lateral (
		select ev.payload from (` + askEvents("a.id") + `) ev
		where ev.created_at <= ` + cut + `
		order by ev.id desc limit 1
	) s`
}

func askAnswersShadow(cut string) string {
	return `select a.id as ask_id,
		` + askAnswerAt + ` as answer,
		` + askResolutionAt + ` as resolution
	from public.asks a` + newestAskEvent(cut)
}

func asksShadow(cut string) string {
	question, options := askWordingAt.question, askWordingAt.options
	return `select a.id as id,
		a.issue_key as issue_key,
		a.author as author,
		` + question + ` as question,
		` + options + ` as options,
		` + askWordingAt.multiple + ` as multiple,
		` + askWordingAt.urgency + ` as urgency,
		` + jsonValue(`s.payload->'anchor'`) + ` as anchor,
		` + askStateAt + ` as state,
		` + askAnswerAt + ` as answer,
		a.created_at as created_at,
		` + askResolutionAt + ` as resolution,
		a.artifact_id as artifact_id,
		(s.payload->>'edited_at')::timestamptz as edited_at,
		a.kind as kind,
		` + jsonValue(`s.payload->'approval'`) + ` as approval,
		s.payload->>'block_id' as block_id,
		coalesce((s.payload->'block_artifact'->>'id')::uuid, a.block_artifact_id) as block_artifact_id,
		public.search_vector('', public.search_text(` + question + ` || ' ' || public.ask_search_suffix(` + options + `, ` + jsonValue(`s.payload->'answer'`) + `))) as search,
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
		null::text as node_address,
		a.project_key,
		a.turn as turn
	from public.asks a` + newestAskEvent(cut)
}

func askFollowersShadow(cut string) string {
	return `select follows.ask_id, follows.session_id, follows.since,
		null::text as node_kind, null::text as node_address,
		current_keys.project_key
	from (` + askFollowsShadow(cut) + `) follows
	left join public.ask_followers current_keys on current_keys.ask_id = follows.ask_id and current_keys.session_id = follows.session_id`
}

func askFollowsShadow(cut string) string {
	return `select a.id as ask_id, f.session_id as session_id, f.since as since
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

var askFollowerTypes = []string{"ask.follower_added", "ask.follower_removed"}

func commentCreatedEvent(comment, cut string) string {
	bound := ""
	if cut != "" {
		bound = `
					where ce.created_at <= ` + cut
	}
	return `select ce.id, ce.created_at, ce.payload from (` + postEvents(comment+".id", commentCreatedList) + `) ce` + bound + `
					order by ce.id limit 1`
}
