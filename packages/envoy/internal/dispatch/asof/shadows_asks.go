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

func askStateAtCut(cut string) string {
	return `jsonb_build_array(
			max(ev.id) filter (where ev.created_at <= ` + cut + `),
			max(ev.id) filter (where ev.type = 'ask.handed_back' and ev.created_at <= ` + cut + `))`
}

func asksShadow(cut string) string {
	return asksShadowOf(`(
				select ev.id from (`+askEvents(itemID("a.id"))+`) ev
				where ev.type = 'ask.handed_back' and ev.created_at <= `+cut+`
				order by ev.id desc limit 1
			)`, `cross join lateral (
		select ev.payload from (`+askEvents(itemID("a.id"))+`) ev
		where ev.created_at <= `+cut+`
		order by ev.id desc limit 1
	) s`)
}

func listedAsksShadow(cut string) string {
	return asksShadowOf(`(select known.handed_back as id where known.handed_back is not null)`,
		`cross join lateral (
		select (held.state->>0)::bigint as newest, (held.state->>1)::bigint as handed_back
		from (select `+listedAsks.stateOf("a.id", cut)+` as state offset 0) held offset 0
	) known
	cross join lateral (select e.payload from public.events e where e.id = known.newest limit 1) s`)
}

func asksShadowOf(handedBack, stateOfEach string) string {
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
			from ` + handedBack + ` h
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
		a.project_key, a.target_project_keys, a.target_owner_required, a.target_parties,
		a.copied_project_keys, a.copied_owner_required, a.copied_parties
	from public.asks a
	` + stateOfEach
}

func askFollowersShadow(cut string) string {
	return `select a.id as ask_id, f.session_id as session_id, f.since as since,
		null::text as node_kind, null::text as node_address,
		current_keys.project_key, current_keys.target_project_keys,
		current_keys.target_owner_required, current_keys.target_parties,
		current_keys.copied_project_keys, current_keys.copied_owner_required, current_keys.copied_parties
	from public.asks a
	cross join lateral (` + followsAt(itemID("a.id"), `c.ask_id = a.id`, cut) + `) f
	left join public.ask_followers current_keys on current_keys.ask_id = a.id and current_keys.session_id = f.session_id
	where f.since is not null`
}

// AskFollowersAt is the select of the id of an ask, a session that follows it at the cut and the start of its follow, for
// the asks that the uuid array ids names. It answers as the ask_followers shadow does, in one call of each function for
// all of the asks.
func AskFollowersAt(ids, cut string) string {
	return `select f.ask_id, f.session_id, f.since from (` + followsAt(ids+`::text[]`, `c.ask_id = any(`+ids+`)`, cut) + `) f
		where f.since is not null`
}

func followsAt(ids, commentOfThem, cut string) string {
	return `
		select v.ask_id, v.session_id, min(v.created_at) filter (where v.follows and v.id > v.left_at) as since
		from (
			select w.ask_id, w.session_id, w.follows, w.id, w.created_at,
				coalesce(max(w.id) filter (where not w.follows) over (partition by w.ask_id, w.session_id), 0) as left_at
			from (
				select ev.payload->>'id' as ask_id,
					case when ev.type = 'ask.opened' then ev.payload->'author'->>'id' else ev.actor->>'id' end as session_id,
					true as follows, ev.id, ev.created_at
				from (` + askEvents(ids) + `) ev
				where ev.created_at <= ` + cut + `
					and (ev.type = 'ask.opened' and ev.payload->'author'->>'kind' = 'session'
						or ev.type = 'ask.handed_back' and ev.actor->>'kind' = 'session')
				union all
				select c.ask_id::text, e.payload->'author'->>'id', true, e.id, e.created_at
				from (select c.id::text as id, c.ask_id from public.comments c where ` + commentOfThem + ` offset 0) c
				join (` + commentCreations(`array(select c.id::text from public.comments c where `+commentOfThem+`)`, cut) + `) e on e.payload->>'id' = c.id
				where e.payload->'author'->>'kind' = 'session'
				union all
				select ev.payload->>'ask_id', ev.payload->>'session_id', ev.type = 'ask.follower_added', ev.id, ev.created_at
				from (` + ownEvents("dispatch_ask_follower_event_keys", ids, askFollowerList) + `) ev
				where ev.created_at <= ` + cut + `
			) w
			where coalesce(w.session_id, '') <> ''
		) v
		group by v.ask_id, v.session_id
	`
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

// FollowerActorSQL reads the actor that began the follower's active membership interval.
func FollowerActorSQL(follower string) string {
	return FollowerActorAtSQL(follower, "9223372036854775807")
}

// FollowerActorAtSQL stops at the event through names, so a session that joined or left after that event does not
// change who added a recipient the event already copied. It finds the events of the ask, of its follows and of its
// comments by the functions that search their indexes for a request, each in one call for the follower's ask.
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

// ApprovalFollowerActorsSQL reads the original requester and event-bounded follower actors of copied recipients.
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
