package asof

import "slices"

var askStateTypes = []string{
	"ask.opened", "ask.answered", "ask.edited", "ask.resolved",
	"ask.handed_back", "ask.asked_of", "ask.anchor_refreshed",
}

func AskStateTypes() []string { return slices.Clone(askStateTypes) }

func askEvents(ids string) string {
	return ownEvents("dispatch_ask_state_event_keys", ids, askStateList)
}

func AskEventsAtCut(ids, cut string) string {
	return `(select ev.id, ev.type, ev.created_at, ev.payload, ev.actor
		from (` + askEvents(ids) + `) ev
		where ev.created_at <= ` + cut + `) e`
}

func ApprovalAsksNamingDocuments(ids string) string {
	return `select e.payload->>'id' as candidate_id from events e
		where e.id = any(array(select found.id from public.dispatch_approval_document_event_keys(` + ids + `) found))`
}

var AsksWordingUnknownStatement = AsksWordingUnknownSQL("$1::text[]", "$2::timestamptz")

func AsksWordingUnknownSQL(ids, cut string) string {
	return `with ` + stateAroundTheCut(askEvents(ids), cut) + `
	select a.id
	from (select raw.id, (case when pg_input_is_valid(raw.id, 'uuid') then raw.id::uuid end) as ask_uuid from unnest(` + ids + `) as raw(id) offset 0) a
	left join s on s.item = a.id
	left join n on n.item = a.id
	left join public.asks r on n.type is null and s.payload is not null
		and r.id = a.ask_uuid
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

const commentsOfAsk = `array(select c.id::text from public.comments c where c.ask_id = a.id)`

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
			from (
				select ev.id from (` + askEvents(itemID("a.id")) + `) ev
				where ev.type = 'ask.handed_back' and ev.created_at <= ` + cut + `
				order by ev.id desc limit 1
			) h
			cross join lateral (
				select ce.payload from (` + commentCreations(commentsOfAsk, "") + `) ce
				where ce.id < h.id
				order by ce.id desc limit 1
			) r
		) end as handed_back_reply_id,
		a.written_version as written_version,
		s.payload->>'asked_of' as asked_of,
		s.payload->>'asked_of_by' as asked_of_by,
		(s.payload->>'asked_of_at')::timestamptz as asked_of_at,
		null::text as node_kind,
		null::text as node_address,
<<<<<<< 05a4f6ee
		a.project_key, a.owner, a.parties, a.reader_person,
		a.writer_project, a.writer_person, a.writer_recorded, a.writer_decides,
		a.writer_project_known, a.writer_origin, a.recipient_project,
		a.copied_reader_people,
		a.previous_project_key, a.previous_parties
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		a.previous_project_key, a.previous_parties,
		a.project_key, a.owner, a.parties, a.reader_person,
		a.writer_project, a.writer_person, a.writer_recorded, a.writer_decides,
		a.writer_project_known, a.writer_origin, a.recipient_project,
		a.copied_reader_people
=======
		a.project_key
>>>>>>> origin/legion/i19-e812
	from public.asks a
	cross join lateral (
		select ev.payload from (` + askEvents(itemID("a.id")) + `) ev
		where ev.created_at <= ` + cut + `
		order by ev.id desc limit 1
	) s`
}

func askFollowersShadow(cut string) string {
	return `select a.id as ask_id, f.session_id as session_id, f.since as since,
		null::text as node_kind, null::text as node_address,
		current_keys.project_key
	from public.asks a
	cross join lateral (
		select v.session_id, min(v.created_at) filter (where v.follows and v.id > v.left_at) as since
		from (
			select w.session_id, w.follows, w.id, w.created_at,
				coalesce(max(w.id) filter (where not w.follows) over (partition by w.session_id), 0) as left_at
			from (
				select case when ev.type = 'ask.opened' then ev.payload->'author'->>'id' else ev.actor->>'id' end as session_id,
					true as follows, ev.id, ev.created_at
				from (` + askEvents(itemID("a.id")) + `) ev
				where ev.created_at <= ` + cut + `
					and (ev.type = 'ask.opened' and ev.payload->'author'->>'kind' = 'session'
						or ev.type = 'ask.handed_back' and ev.actor->>'kind' = 'session')
				union all
				select e.payload->'author'->>'id', true, e.id, e.created_at
				from (` + commentCreations(commentsOfAsk, cut) + `) e
				where e.payload->'author'->>'kind' = 'session'
				union all
				select ev.payload->>'session_id', ev.type = 'ask.follower_added', ev.id, ev.created_at
				from (` + ownEvents("dispatch_ask_follower_event_keys", itemID("a.id"), askFollowerList) + `) ev
				where ev.created_at <= ` + cut + `
			) w
			where coalesce(w.session_id, '') <> ''
		) v
		group by v.session_id
	) f
	left join public.ask_followers current_keys on current_keys.ask_id = a.id and current_keys.session_id = f.session_id
	where f.since is not null`
}

var askFollowerTypes = []string{"ask.follower_added", "ask.follower_removed"}

func AskFollowerTypes() []string { return slices.Clone(askFollowerTypes) }

func commentCreations(ids, cut string) string {
	bound := ""
	if cut != "" {
		bound = `
					where ce.created_at <= ` + cut
	}
	return `select distinct on (ce.payload->>'id') ce.id, ce.created_at, ce.payload
					from (` + ownEvents(commentStates.keys, ids, commentCreatedList) + `) ce` + bound + `
					order by ce.payload->>'id', ce.id`
}

func FollowerActorSQL(follower string) string {
	return FollowerActorAtSQL(follower, "9223372036854775807")
}

<<<<<<< 05a4f6ee
// FollowerActorAtSQL stops at the event through names, so a session that joined or left after
// that event does not change who added a recipient the event already copied.
||||||| d853902591c6066fe414bd7f2036c97f2a665487
// FollowerActorAtSQL bounds membership provenance to the event whose copy is being read.
=======
// FollowerActorAtSQL bounds membership provenance to the event whose copy is being read. It finds the events of the
// ask, of its follows and of its comments by the functions that search their indexes for a request, each in one call
// for the follower's ask.
>>>>>>> origin/legion/i19-e812
func FollowerActorAtSQL(follower, through string) string {
	followed := `events e
			where e.id = any(array(select found.id from public.dispatch_ask_follower_event_keys(` + itemID(follower+".ask_id") + `) found))
			  and e.id <= ` + through
	return `coalesce((select (
		select joined.actor
		from (
			select e.id, e.actor, case e.type when 'ask.opened' then e.payload->'author'->>'id' else e.actor->>'id' end as session_id
			from events e
			where e.id = any(array(select found.id from public.dispatch_ask_state_event_keys(` + itemID(follower+".ask_id") + `) found))
			  and e.id <= ` + through + `
			  and (e.type = 'ask.opened' and e.payload->'author'->>'kind' = 'session'
			       or e.type = 'ask.handed_back' and e.actor->>'kind' = 'session')
			union all
			select e.id, e.actor, e.payload->>'session_id'
			from ` + followed + ` and e.type = 'ask.follower_added'
			union all
			select created.id, created.actor, created.payload->'author'->>'id'
			from (
				select distinct on (e.payload->>'id') e.id, e.actor, e.payload
				from events e
				where e.id = any(array(select found.id from public.dispatch_comment_state_event_keys(
					array(select c.id::text from comments c where c.ask_id = ` + follower + `.ask_id)) found))
				  and e.id <= ` + through + ` and e.type in ` + commentCreatedList + `
				order by e.payload->>'id', e.id
			) created
			where created.payload->'author'->>'kind' = 'session'
		) joined
		where joined.session_id = ` + follower + `.session_id
		  and joined.id > (
			select coalesce(max(e.id), 0) from ` + followed + ` and e.type = 'ask.follower_removed'
			  and e.payload->>'session_id' = ` + follower + `.session_id
		  )
		order by joined.id limit 1
	) where exists (select 1 from asks a where a.id = ` + follower + `.ask_id and a.kind = 'approval')), '{}'::jsonb)`
}

func ApprovalFollowerActorsSQL(event string) string {
	return `coalesce((
		select jsonb_object_agg(f.session_id,
			case when a.author->>'kind' = 'session' and a.author->>'id' = f.session_id then a.author
			     else ` + FollowerActorAtSQL("f", "f.event_id") + ` end)
		from (select case when ` + event + `.payload->>'ask_id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (` + event + `.payload->>'ask_id')::uuid end as ask_id offset 0) target
		join asks a on a.id = target.ask_id and a.kind = 'approval'
		cross join lateral (
			select a.id as ask_id, recipient.session_id, ` + event + `.id as event_id
			from jsonb_array_elements_text(` + event + `.payload->'ask_sessions') recipient(session_id)
		) f
	), '{}'::jsonb)`
}
