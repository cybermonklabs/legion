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

// OpenAskCandidates selects, by the rows as they are now, the id of each ask of scope that can be
// open at the cut. A read at the cut joins it to build those asks and no other, and tests what it
// built, since the select can hold an ask too many and never one too few: the write that closes an
// open ask stamps the row's answer or resolution with the current time, so no ask was open later
// than its closed row's stamp. The margin is for a time from a server whose clock runs behind the
// database's, which dates the events. A closed row with no stamp is a candidate at every cut after
// its creation. scope is a condition on the ask a, its issue i and its document ar that names of
// the last two only i.project_key, ar.project_key and ar.session_id, and of the ask its keys and
// its author, each of which the shadows take from the row, so it answers of the row what it answers
// at the cut. The issue and the document are looked up by key for each ask (offset 0 keeps the
// planner from joining the tables): a hash of a whole table grows with every document and issue,
// asked about or not, and past the memory a hash may take it is written to disk.
func OpenAskCandidates(cut, scope string) string {
	return askCandidates(cut, scope) + `
			and (` + model.AskRowOpenOf(`a`) + `
				or coalesce(greatest((a.answer->>'at')::timestamptz, (a.resolution->>'at')::timestamptz), 'infinity') >= ` + cut + ` - ` + rowClockMargin + `)`
}

// OpenThen is a CTE of every ask that can be open at the cut (OpenAskCandidates), and AnyOpenThen the
// value to compare an ask's id with in a statement that holds it. A list of the open asks of every
// project tests it beside its own conditions, so that it builds no ask that was closed by then: from
// an array PostgreSQL looks each ask up by its key before it reads the events of one.
func OpenThen(cut string) string {
	return `open_then as materialized (` + OpenAskCandidates(cut, `true`) + `)`
}

const AnyOpenThen = `any(array(select id from open_then))`

// ListedThen are the asks of OpenThen and every issue as they stood at the cut, as the WITH list of a select that
// chooses and orders open asks inside a statement that holds OpenThen. They give the columns such a select reads and no
// other. An ask whose newest state event is not after the cut gives them from its row, and so does an issue that no write
// has touched since (IssueUnchangedAfter), so the select reads the payload of an event for the others alone: most open asks
// have not changed for days. Each write of these columns of an ask's row records an event of it in the same transaction.
// The newest event is the first that events_ask_state gives, so its read stops there and needs no fence (ownEvents).
// An ask's wording and its anchor can change with no such event, so they are not here. An issue's closed_at says here only
// whether it was closed, as IssueRowsAtCut's row does.
func ListedThen(cut string) string {
	column := func(row, event string) string {
		return `case when newest.unchanged then ` + row + ` else ` + event + ` end`
	}
	return `asks as not materialized (
			select a.id, a.issue_key, a.artifact_id, a.author, a.kind, a.created_at, a.turn, a.project_key,
				null::text as node_kind, null::text as node_address,
				` + column(`a.state`, `coalesce(earlier.payload->>'state', 'open')`) + ` as state,
				` + column(`a.approval`, jsonValue(`earlier.payload->'approval'`)) + ` as approval,
				` + column(`a.asked_of`, `earlier.payload->>'asked_of'`) + ` as asked_of,
				` + column(`a.block_id`, `earlier.payload->>'block_id'`) + ` as block_id,
				` + column(`a.block_artifact_id`, `coalesce((earlier.payload->'block_artifact'->>'id')::uuid, a.block_artifact_id)`) + ` as block_artifact_id,
				` + column(`a.handed_back_reply_id`, handedBackReplyAt(cut)) + ` as handed_back_reply_id
			from public.asks a
			cross join lateral (
				select e.created_at <= ` + cut + ` or true as unchanged from public.events e
				where e.payload->>'id' = a.id::text and e.type in ` + askStateList + ` and e.created_at > '-infinity'
				order by e.id desc limit 1
			) newest
			left join lateral (
				select ev.payload from (` + askEvents("a.id") + `) ev
				where not newest.unchanged and ev.created_at <= ` + cut + `
				order by ev.id desc limit 1
			) earlier on true
			where a.id = ` + AnyOpenThen + ` and (newest.unchanged or earlier.payload is not null)
		), issues as not materialized (
			select r.key, r.project_key, r.title, r.status::text as status, r.assignee, r.priority, r.closed_at
			from public.issues r
			where ` + IssueUnchangedAfter("r", cut) + `
			union all
			select x.key, x.project_key, x.title, x.status, x.assignee, x.priority, x.closed_at
			from public.issues r
			join issues x on x.key = r.key
			where not ` + IssueUnchangedAfter("r", cut) + `
		)`
}

// AskCandidatesSince selects the id of each ask of scope (OpenAskCandidates) whose row is dated from
// since to an hour after the cut (rowClockMargin), and none where since is null. It is for a read
// that asks if there is one: the first that existed at the cut answers it, so such a read builds one
// ask and not each of them.
func AskCandidatesSince(cut, since, scope string) string {
	return askCandidates(cut, scope) + `
			and a.created_at >= ` + since
}

const rowClockMargin = `interval '1 hour'`

func askCandidates(cut, scope string) string {
	return `select a.id from public.asks a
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
		` + handedBackReplyAt(cut) + ` as handed_back_reply_id,
		a.written_version as written_version,
		s.payload->>'asked_of' as asked_of,
		s.payload->>'asked_of_by' as asked_of_by,
		(s.payload->>'asked_of_at')::timestamptz as asked_of_at,
		null::text as node_kind,
		null::text as node_address,
		a.project_key,
		a.turn as turn
	from public.asks a
	cross join lateral (
		select ev.payload from (` + askEvents("a.id") + `) ev
		where ev.created_at <= ` + cut + `
		order by ev.id desc limit 1
	) s`
}

func handedBackReplyAt(cut string) string {
	return `case when a.kind = 'approval' then (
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
		) end`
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
	left join public.ask_followers current_keys on current_keys.ask_id = a.id and current_keys.session_id = f.session_id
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
