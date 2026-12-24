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

var askHistoryWording = askWording{
	question: `coalesce(s.question, '')`,
	options:  jsonArray(`s.options`),
	multiple: `coalesce(s.multiple, false)`,
	urgency:  `coalesce(s.urgency, 'med')`,
}

var AskAnchorBlocksNotGivenStatement = anchorBlocksNotGiven("asks", askEvents)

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

var askFollowerTypes = []string{"ask.follower_added", "ask.follower_removed"}

func AskFollowerTypes() []string { return slices.Clone(askFollowerTypes) }

func replyCreatedInHistory(table, columns, comment, cut string) string {
	bound := ""
	if cut != "" {
		bound = ` and ce.created_at <= ` + cut
	}
	return `select ce.event_id, ce.created_at` + columns + ` from public.` + table + ` ce
					where ce.item_id = ` + comment + `.id::text and ce.kind in ` + commentCreatedList + bound + `
					order by ce.event_id limit 1`
}

func commentCreatedEvent(comment, cut string) string {
	bound := ""
	if cut != "" {
		bound = `
					where ce.created_at <= ` + cut
	}
	return `select ce.id, ce.created_at, ce.payload from (` + postEvents(comment+".id", commentCreatedList) + `) ce` + bound + `
					order by ce.id limit 1`
}
