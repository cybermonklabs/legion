package asof

import (
	"context"
	"slices"
)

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

// OpenAskCandidates selects, by the rows as they are now, the id of each ask of scope that can be
// open at the cut. A read at the cut joins it to build those asks and no other, and tests what it
// built, since the select can hold an ask too many and never one too few: the write that closes an
// open ask stamps the row's answer or resolution with the current time, so no ask was open later
// than its closed row's stamp. The margin is for a time from a server whose clock runs behind the
// database's, which dates the events. A closed row with no stamp is a candidate at every cut after
// its creation. scope is a condition on the ask a, its issue i and its document ar that names only
// their keys, the ask's author, the owner's project and the document's session, each of which the
// shadows take from the row, so it answers of the row what it answers at the cut. The issue and the
// document are looked up by key for each ask (offset 0 keeps the planner from joining the tables): a
// hash of a whole table grows with every document and issue, asked about or not, and past the
// memory a hash may take it is written to disk.
func OpenAskCandidates(cut, scope string) string {
	return askCandidates(cut, scope) + `
			and (a.state = 'open'
				or coalesce(greatest((a.answer->>'at')::timestamptz, (a.resolution->>'at')::timestamptz), 'infinity') >= ` + cut + ` - ` + askCandidateMargin + `)`
}

// AskCandidatesSince selects the id of each ask of scope (OpenAskCandidates) whose row is dated from
// since to an hour after the cut (askCandidateMargin), and none where since is null. It is for a read that asks if there is one: the first that
// existed at the cut answers it, so such a read builds one ask and not each of them.
func AskCandidatesSince(cut, since, scope string) string {
	return askCandidates(cut, scope) + `
			and a.created_at >= ` + since
}

const askCandidateMargin = `interval '1 hour'`

func askCandidates(cut, scope string) string {
	return `select a.id from public.asks a
		left join lateral (select one.project_key from public.issues one where one.key = a.issue_key offset 0) i on true
		left join lateral (select one.project_key, one.session_id from public.artifacts one where one.id = a.artifact_id offset 0) ar on true
		where ` + scope + `
			and a.created_at <= ` + cut + ` + ` + askCandidateMargin
}

// AsksOfDocuments is asks, the table or a select of it, aliased a, for a read of the asks whose blocks
// stand in the documents that documents names, a condition on the document d. issue is the key of
// their issue. A read at a past time builds blockAskCandidates alone.
func AsksOfDocuments(ctx context.Context, asks, documents, issue string) string {
	if _, atCut := CutFrom(ctx); !atCut {
		return asks + ` a`
	}
	return `((` + blockAskCandidates(documents, issue) + `) candidate
			cross join lateral (select one.* from ` + asks + ` one where one.id = candidate.id offset 0) a)`
}

// blockAskCandidates selects, by the rows as they are now, the id of each ask whose block can have
// stood at a past time in one of the documents that documents, a condition on the document d, names.
// A read at the cut joins it to build those asks and no other, and tests what it built. An ask's row
// names the document its block stands in now. A block moves only between documents of one issue, so
// the select holds every ask of issue too, the key of the documents' issue, which matches none for
// documents of no issue.
func blockAskCandidates(documents, issue string) string {
	return `select a.id from public.asks a
		where a.block_artifact_id = any(array(select d.id from public.artifacts d where ` + documents + `)) or a.issue_key = ` + issue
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

func askEventsThrough(ids, cut string) string {
	return askEvents(ids) + ` and e.created_at <= ` + cut
}

func askStateOf(string) string {
	return `jsonb_build_array(max(ev.id), max(ev.id) filter (where ev.type = 'ask.handed_back'))`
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
		a.project_key
	from public.asks a
	` + stateOfEach
}

func askFollowersShadow(cut string) string {
	return `select a.id as ask_id, f.session_id as session_id, f.since as since,
		null::text as node_kind, null::text as node_address,
		current_keys.project_key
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

// AskFollowEntries is the select of every entry that made a session follow one of the asks that the uuid array ids names,
// or, an ask.follower_removed, that ended its follow: the ask, the session, the entry's event, type and time, and by, the
// actor that wrote it. It holds the ask itself, its handing back, the first event of each comment on it, and each change
// of its followers.
func AskFollowEntries(ids string) string {
	return followEntries(ids+`::text[]`, `c.ask_id = any(`+ids+`)`, Through)
}

func followsAt(ids, commentOfThem, cut string) string {
	return `
		select v.ask_id, v.session_id, min(v.created_at) filter (where v.follows and v.id > v.left_at) as since
		from (
			select w.ask_id, w.session_id, w.type <> 'ask.follower_removed' as follows, w.id, w.created_at,
				coalesce(max(w.id) filter (where w.type = 'ask.follower_removed') over (partition by w.ask_id, w.session_id), 0) as left_at
			from (` + followEntries(ids, commentOfThem, cut) + `) w
		) v
		group by v.ask_id, v.session_id
	`
}

func followEntries(ids, commentOfThem, cut string) string {
	return `select w.ask_id, w.session_id, w.id, w.type, w.created_at, w.by
			from (
				select ev.payload->>'id' as ask_id,
					case when ev.type = 'ask.opened' then ev.payload->'author'->>'id' else ev.actor->>'id' end as session_id,
					ev.id, ev.type, ev.created_at,
					case when ev.type = 'ask.opened' then ev.payload->'author' else ev.actor end as by
				from (` + askEvents(ids) + `) ev
				where ev.created_at <= ` + cut + `
					and (ev.type = 'ask.opened' and ev.payload->'author'->>'kind' = 'session'
						or ev.type = 'ask.handed_back' and ev.actor->>'kind' = 'session')
				union all
				select c.ask_id::text, e.payload->'author'->>'id', e.id, 'comment.created', e.created_at, e.payload->'author'
				from (select c.id::text as id, c.ask_id from public.comments c where ` + commentOfThem + ` offset 0) c
				join (` + commentCreations(`array(select c.id::text from public.comments c where `+commentOfThem+`)`, cut) + `) e on e.payload->>'id' = c.id
				where e.payload->'author'->>'kind' = 'session'
				union all
				select ev.payload->>'ask_id', ev.payload->>'session_id', ev.id, ev.type, ev.created_at, ev.actor
				from (` + ownEvents("dispatch_ask_follower_event_keys", ids, askFollowerList) + `) ev
				where ev.created_at <= ` + cut + `
			) w
			where coalesce(w.session_id, '') <> ''`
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
