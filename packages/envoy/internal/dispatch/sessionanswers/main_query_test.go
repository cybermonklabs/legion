package sessionanswers

import (
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const mainProjectKeysQuery = `select key from public.projects order by key`

const mainFormsProbeQuery = `select distinct case f.type when 'ask.answered' then 'answer' when 'ask.resolved' then 'declined'
		when 'comment.created' then 'comment' else 'message' end, f.id from (
			select e.id as event, e.type, e.payload->>'id' as id, e.payload->'resolution' as resolution, e.published_at
			from events e
			where e.actor->>'kind' = 'user'
		  and e.type in ('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved')
			  and e.published_destinations && (select $1::text[])
			  and e.created_at >= (select $2::timestamptz)
		) f
		where f.id is not null and (f.type <> 'ask.resolved' or resolution->>'kind' = 'declined')`

func mainFormsProbed(session string, projects []string) []string {
	var forms []string
	add := func(form string) {
		if named, ok := subjectnames.AgentSession(form); ok && named == session {
			forms = append(forms, form)
		}
	}
	for _, project := range append([]string{contracts.NoProject}, projects...) {
		add(contracts.AgentSubject(project, session))
		if form, err := native.DispatchAgentSubject(project, session); err == nil {
			add(form)
		}
	}
	return forms
}

const mainQuery = `
	with reached_by_destination as (
		select e.type, e.payload->>'id' as id, e.payload->'resolution' as resolution
		from events e
		where e.actor->>'kind' = 'user'
		  and e.type in ('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved')
		  and e.created_at >= $2
		  and e.published_destinations @> array[$3::text]
	), mentioned as (
		select cd.comment_id::text as id
		from comment_deliveries cd
		where cd.session_id = $1 and cd.state in ('sent', 'queued') and cd.created_at >= $2 - interval '1 hour'
	), answer_ids as (
		select distinct id from reached_by_destination where type = 'ask.answered'
	), answer_events as materialized (
		select e.payload->>'id' as id, e.actor, e.payload->'answer' as answer
		from events e
		where e.type = 'ask.answered' and e.payload->>'id' in (select id from answer_ids)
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
		where type = 'ask.resolved' and resolution->>'kind' = 'declined'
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
		select id from reached_by_destination where type in ('message.created', 'message.answered')
		union
		select md.message_id::text
		from message_deliveries md
		where md.session_id = $1 and md.state in ('sent', 'queued')
		  and md.created_at >= $2 - interval '1 hour'
	), failed_receipt_ids as (
		select null::text as id where false
	)
	select 'answer' as kind, a.id::text as id, (a.answer->>'at')::timestamptz as at,
	       null::timestamptz as edited_at, null::timestamptz as deleted_at, null::jsonb as deleted_by,
	       null::jsonb as author, null::text as body, null::text as dispatch_words, a.answer, a.row_answer,
	       (select count(distinct ae.answer->>'at') from answer_events ae
	         where ae.id = x.id and ae.actor->>'kind' = 'user' and ae.actor->>'id' = ae.answer->>'user') > 1 as replaced,
	       a.id::text as ask_id, a.question as ask_question,
	       i.key as issue_key, i.title as issue_title, ar.project_key, ar.slug, ar.name,
	       false as mentioned, false as in_comment_thread, false as on_document,
	       false as replies_to_session,
	       ((a.author->>'kind' = 'session' and a.author->>'id' = $1) is true
	       or exists (select 1 from (select ask_id, session_id, since from ask_followers) f where f.ask_id = a.id and f.session_id = $1)) as owns,
	       ''::text as command_outcome,
	       false as targeted
	from answer_ids x
	join (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.artifact_id) as artifact_id,
			(a.author) as author,
			(a.question) as question,
			(case when a.node_kind is null then a.answer when (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = a.id::text and t.kind = 'answer_state' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0) = 'answered' then jsonb_build_object(
			'user', (select f.to_id from (select distinct on (t.to_kind, t.to_id) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = a.id::text and t.kind = 'answered_by' and t.to_kind <> 'value'
			order by t.to_kind, t.to_id, t.seq desc) f where f.asserted limit 1 offset 0),
			'selected', coalesce(((select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = a.id::text and t.kind = 'selected' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0))::jsonb, '[]'::jsonb),
			'text', (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = a.id::text and t.kind = 'answer' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0),
			'at', (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = a.id::text and t.kind = 'answered_at' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0)) end) as answer,
			(a.answer) as row_answer
		from asks a) a on a.id::text = x.id
	left join issues i on i.key = a.issue_key
	left join artifacts ar on ar.id = a.artifact_id
	left join lateral (
		select true where coalesce(i.project_key, ar.project_key) is null and /* project access: HiddenSessionClause */ coalesce(((ar.session_id) is distinct from ($4::jsonb->>'session') and (exists (
		select from session_projects placed
		where placed.session_id = (ar.session_id) and /* project access: HiddenPrivateProjectClause */ coalesce((not /* project access: ProjectClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or ($4::jsonb->'sees') ? (placed.project_key)), false) and exists (
		select from public.projects hiding where hiding.key = (placed.project_key) and hiding.visibility = 'private'
		offset 0)), false)
		offset 0
	) or exists (
		select from session_reached_projects reached
		where reached.session_id = (ar.session_id) and /* project access: HiddenPrivateProjectClause */ coalesce((not /* project access: ProjectClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or ($4::jsonb->'sees') ? (reached.project_key)), false) and exists (
		select from public.projects hiding where hiding.key = (reached.project_key) and hiding.visibility = 'private'
		offset 0)), false)
		offset 0
	) or exists (
		select from route_roster_session_projects listener
		cross join lateral jsonb_array_elements_text(listener.projects -> (ar.session_id)) listed (project_key)
		where listener.id and /* project access: HiddenPrivateProjectClause */ coalesce((not /* project access: ProjectClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or ($4::jsonb->'sees') ? (listed.project_key)), false) and exists (
		select from public.projects hiding where hiding.key = (listed.project_key) and hiding.visibility = 'private'
		offset 0)), false)
		offset 0
	) or exists (
		select from agent_sessions used
		cross join lateral unnest(used.target_project_keys || used.project_key) held (project_key)
		where used.id = (ar.session_id) and /* project access: HiddenPrivateProjectClause */ coalesce((not /* project access: ProjectClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or ($4::jsonb->'sees') ? (held.project_key)), false) and exists (
		select from public.projects hiding where hiding.key = (held.project_key) and hiding.visibility = 'private'
		offset 0)), false)
		offset 0
	))), false) offset 0
	) out_of_sight (hides) on true
	where a.answer is not null and (a.answer->>'at')::timestamptz >= $2
	  and /* project access: ConversationFilePostClause */ coalesce((case when coalesce(i.project_key, ar.project_key) is null then ar.session_id is not null
		else /* project access: ProjectClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or ($4::jsonb->'sees') ? (coalesce(i.project_key, ar.project_key))), false) end), false) and out_of_sight.hides is null
	union all
	select 'comment', c.id::text, c.created_at, c.edited_at, c.deleted_at, c.deleted_by, c.author, c.body, null, null, null, false,
	       a.id::text, a.question,
	       i.key, i.title, ar.project_key, ar.slug, ar.name,
	       x.mentioned,
	       c.reply_to is not null,
	       c.artifact_id is not null or c.anchor->>'artifact_id' is not null,
	       false,
	       ((a.author->>'kind' = 'session' and a.author->>'id' = $1) is true
	       or exists (select 1 from (select ask_id, session_id, since from ask_followers) f where f.ask_id = a.id and f.session_id = $1)),
	       '',
	       false
	from comment_ids x
	join comments c on c.id::text = x.id
	left join (
		select (a.id) as id,
			(a.author) as author,
			(a.question) as question
		from asks a) a on a.id = c.ask_id
	left join issues i on i.key = c.issue_key
	left join artifacts ar on ar.id = c.artifact_id
	left join lateral (
		select true where coalesce(i.project_key, ar.project_key) is null and /* project access: HiddenSessionClause */ coalesce(((ar.session_id) is distinct from ($4::jsonb->>'session') and (exists (
		select from session_projects placed
		where placed.session_id = (ar.session_id) and /* project access: HiddenPrivateProjectClause */ coalesce((not /* project access: ProjectClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or ($4::jsonb->'sees') ? (placed.project_key)), false) and exists (
		select from public.projects hiding where hiding.key = (placed.project_key) and hiding.visibility = 'private'
		offset 0)), false)
		offset 0
	) or exists (
		select from session_reached_projects reached
		where reached.session_id = (ar.session_id) and /* project access: HiddenPrivateProjectClause */ coalesce((not /* project access: ProjectClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or ($4::jsonb->'sees') ? (reached.project_key)), false) and exists (
		select from public.projects hiding where hiding.key = (reached.project_key) and hiding.visibility = 'private'
		offset 0)), false)
		offset 0
	) or exists (
		select from route_roster_session_projects listener
		cross join lateral jsonb_array_elements_text(listener.projects -> (ar.session_id)) listed (project_key)
		where listener.id and /* project access: HiddenPrivateProjectClause */ coalesce((not /* project access: ProjectClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or ($4::jsonb->'sees') ? (listed.project_key)), false) and exists (
		select from public.projects hiding where hiding.key = (listed.project_key) and hiding.visibility = 'private'
		offset 0)), false)
		offset 0
	) or exists (
		select from agent_sessions used
		cross join lateral unnest(used.target_project_keys || used.project_key) held (project_key)
		where used.id = (ar.session_id) and /* project access: HiddenPrivateProjectClause */ coalesce((not /* project access: ProjectClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or ($4::jsonb->'sees') ? (held.project_key)), false) and exists (
		select from public.projects hiding where hiding.key = (held.project_key) and hiding.visibility = 'private'
		offset 0)), false)
		offset 0
	))), false) offset 0
	) out_of_sight (hides) on true
	where c.author->>'kind' = 'user' and c.created_at >= $2
	  and /* project access: ConversationFilePostClause */ coalesce((case when coalesce(i.project_key, ar.project_key) is null then ar.session_id is not null
		else /* project access: ProjectClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or ($4::jsonb->'sees') ? (coalesce(i.project_key, ar.project_key))), false) end), false) and out_of_sight.hides is null
	union all
	select 'message', m.id::text, m.created_at, m.edited_at, m.deleted_at, m.deleted_by, m.author, m.body, null, null, null, false,
	       null, null,
	       i.key, i.title, null, null, null,
	       false, false, false,
	       exists (select 1 from messages p where p.id = m.in_reply_to
	               and p.author->>'kind' = 'session' and p.author->>'id' = $1),
	       false,
	       case when accepted.session_id = $1 then
			coalesce(accepted.command_outcome,
				case when accepted.stopped then 'not_sent' end,
				legacy.outcome, 'not_known')
		    when taken.delivery in ('steer', 'aside')
			 and (m.in_reply_to is null or exists (
		with recursive ancestors as (
			select p.in_reply_to, p.target, p.broadcast_id
			from messages p where p.id = m.in_reply_to
			union all
			select p.in_reply_to, p.target, p.broadcast_id
			from messages p join ancestors a on p.id = a.in_reply_to
		)
		select from ancestors
		where in_reply_to is null and target = 'session:' || $1 and broadcast_id is null
	))
		    then 'not_known' else '' end,
	       m.target is not null
	from message_ids x
	full join failed_receipt_ids s on s.id = x.id
	join messages m on m.id::text = coalesce(x.id, s.id)
	left join issues i on i.key = m.issue_key
	cross join lateral (
		select case when m.issue_key is null and m.broadcast_id is null
			and m.target = 'session:' || $1 and not (m.author ? 'act')
		    then case when left(m.body, 1) in ('/', '!')
		then substring(m.body from U&'^(/[^\0009-\000D\0020\00A0\1680\2000-\200A\2028\2029\202F\205F\3000\FEFF]*|!)') end end as head
	) cmd
	left join lateral (
		-- The one accepted attempt wins, even if someone later tried a different mode.
		select d.session_id, d.state, d.reply_id, d.command_outcome,
		       d.state = 'failed' and d.error = 'The message was not sent: this session closed before the command ran.' as stopped
		from message_deliveries d
		where d.message_id = m.id and d.accepted_at is not null and cmd.head is not null
		limit 1
	) accepted on true
	left join lateral (
		-- Without an accept, the last taken Send or Aside identifies a command but proves no outcome.
		-- Whoever asked for that attempt does not matter, since only the accept route decides a turn.
		-- Keep the attempt walk keyed by message. Pushing the recipient's window into this
		-- subquery lets the planner scan that same window again for every command.
		select d.delivery
		from (
			select attempt, delivery, session_id, state, created_at
			from message_deliveries
			where message_id = m.id and accepted.session_id is null and cmd.head is not null
			order by attempt desc offset 0
		) d
		where d.session_id = $1 and d.state in ('sent', 'queued')
		  and d.created_at >= $2 - interval '1 hour'
		order by d.attempt desc limit 1
	) taken on true
	-- The explicit fact stands without reading the reply. Older replies are classified in
	-- SQL so even the v1 cap and v2 paging (applied after List) need no output bodies.
	left join messages reply on accepted.session_id = $1
		and accepted.command_outcome is null and accepted.stopped is not true
		and reply.id = accepted.reply_id and reply.in_reply_to = m.id
		and reply.author->>'kind' = 'session' and reply.author->>'id' = $1
	left join lateral (
		select classified.outcome
		from (
			select reply.body, reply.created_at, reply.id
			where reply.id is not null and reply.body <> cmd.head || $$ is still running: it waits for the turn this session is in, or for an answer at the session's own terminal. Its output follows in another reply.$$
			union all
			select r.body, r.created_at, r.id from messages r
			where reply.body = cmd.head || $$ is still running: it waits for the turn this session is in, or for an answer at the session's own terminal. Its output follows in another reply.$$
			  and r.in_reply_to = reply.id
			  and r.author->>'kind' = 'session' and r.author->>'id' = $1
		) r
		cross join lateral (
			select case
	when r.body in ('The message was not sent: this session closed before the command ran.', 'The message was not sent: this session is no longer the one open here.') then 'not_sent'
	when r.body like 'Your command ran, and Dispatch refused its output: _%' then 'ran'
	when cmd.head = '!' then (
	select case
		when report like 'The command was not run: _%' then 'refused'
		when report = 'The command printed nothing.' then 'ran'
		when starts_with(report, E'The command printed nothing.\n\n') then case
			when report like E'The command printed nothing.\n\nThe command could not start: _%' then 'refused'
			else 'ran' end
		when closing > 1 and substr(output, closing - 1, 1) = E'\n' and
			(length(output) = closing + length(fence) - 1 or substr(output, closing + length(fence), 2) = E'\n\n') then 'ran'
		end
	from (select substr(r.body, length(m.body) + 3) as report
		where starts_with(r.body, m.body || E'\n\n')) shell
	cross join lateral (select substring(report from '^(\x60{3,})\n') as fence offset 0) f
	cross join lateral (select substr(report, length(fence) + 2) as output offset 0) o
	cross join lateral (select strpos(output, fence) as closing offset 0) c)
	when cmd.head = '/' and r.body = 'This message was not run: the mod could not command.run: claude-envoy: $.command.run takes { command, args? } (the command''s name without the slash)' then 'refused'
	when r.body in (cmd.head || ' was not run: the mod link is closed',
			cmd.head || ' was not run: the mod link closed before the request was sent')
		or (starts_with(r.body, cmd.head || ' was not run: the mod request ')
			and substr(r.body, length(cmd.head || ' was not run: the mod request ') + 1)
				~ '^[a-z.-]+ was not sent before its [0-9]+ ms timeout$') then 'not_sent'
	when starts_with(r.body, cmd.head || ' was not run: the mod did not answer ')
		or r.body = cmd.head || ' was not run: the mod link closed before the mod answered' then null
	when r.body = cmd.head || ' runs only in the session''s own terminal; nothing was sent.'
		or (starts_with(r.body, cmd.head || ' was not run: ') and r.body <> cmd.head || ' was not run: ') then 'refused'
	when r.body = cmd.head || ' ran in this session and printed nothing.' then 'ran'
	when split_part(cmd.head, ':', 1) in ('/model', '/models') then case
		when starts_with(r.body, 'Failed to set model: ') or starts_with(r.body, 'Unknown model: ') then 'refused'
		when r.body like 'The session''s model is now _%.' or r.body like 'Model set to _%.'
			or (m.body ~ U&'^/models?:?[\0009-\000D\0020\00A0\1680\2000-\200A\2028\2029\202F\205F\3000\FEFF]*$' and starts_with(r.body, 'Current model: ')) then 'ran' end
	when split_part(cmd.head, ':', 1) = '/effort' then case
		when starts_with(r.body, 'Unknown thinking level: ') then 'refused'
		when cmd.head = '/effort' and r.body ~ E'^Invalid argument: [^\\r\\n]+\\. Valid options are: [^\\r\\n]+$' then 'refused'
		when r.body like 'The session''s thinking level is now _%.' or r.body like 'Thinking set to _%.'
			or (m.body ~ U&'^/effort:?[\0009-\000D\0020\00A0\1680\2000-\200A\2028\2029\202F\205F\3000\FEFF]*$' and (r.body ~ E'^Thinking: [^\\r\\n]+\\nAvailable: [^\\r\\n]+$'
				or (cmd.head = '/effort' and r.body = 'Usage: /effort <low|medium|high|xhigh|max|auto>'))) then 'ran' end
	when cmd.head = '/session' and split_part(r.body, E'\n', 1) = 'Session: ' || $1 then 'ran'
	when cmd.head = '/compact' and starts_with(r.body, 'Compaction complete') then 'ran'
	end as outcome offset 0
		) classified
		where classified.outcome is not null
		order by r.created_at desc, r.id desc limit 1
	) legacy on true
	where m.author->>'kind' = 'user' and m.created_at >= $2
	  and (x.id is not null or (accepted.session_id = $1
		and accepted.state = 'failed' and (accepted.command_outcome is not null or accepted.stopped)))
	  and ((m.issue_key is null or /* project access: ProjectClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or ($4::jsonb->'sees') ? (i.project_key)), false))
	  and (m.issue_key is not null or not coalesce(($4::jsonb->>'private')::boolean, false) or (select /* project access: PartyClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false)
		or ((('person:' || ($4::jsonb->>'person')) = any(stated.parties)
				or ('session:' || ($4::jsonb->>'session')) = any(stated.parties)
				or (coalesce(($4::jsonb->>'open')::boolean, false) and (not coalesce(($4::jsonb->>'private')::boolean, false) or coalesce(cardinality(stated.parties), 0) > 0))
				or (not coalesce(($4::jsonb->>'open')::boolean, false) and coalesce(cardinality(stated.parties), 0) > 0 and not exists (
					select 1 from unnest(stated.parties) party
					where party not like 'session:%' and party not like 'reader:%'
					offset 0)))
			and not exists (
				select 1 from unnest(stated.parties) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($4::jsonb->>'session')) and ('reader:session:' || ($4::jsonb->>'session')) = any(stated.parties), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $4::jsonb->>'session'
		or (coalesce(($4::jsonb->>'open')::boolean, false) and not coalesce(($4::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $4::jsonb)), false) and (coalesce(($4::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $4::jsonb->>'session'
		or (coalesce(($4::jsonb->>'open')::boolean, false) and not coalesce(($4::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $4::jsonb,
			case when coalesce(($4::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
				offset 0))), false) from (select (select case when coalesce(cardinality(post_node.parties), 0) = 0
				or not (select exists (select 1 from public.projects where visibility = 'private'))
			then post_node.parties
			else post_node.parties || array(
				with recursive above as (
					select post.in_reply_to as answers, post.author, case when post.target like 'session:_%' then substr(post.target, 9) end as addressed from messages post
					where post.id = (case when pg_input_is_valid(post_node.id, 'uuid') then (post_node.id)::uuid end)
					union all
					select post.in_reply_to as answers, post.author, case when post.target like 'session:_%' then substr(post.target, 9) end as addressed from above join messages post on post.id = above.answers
				), named as (
					select coalesce(nullif(post_node.made_by->'act'->>'session', ''), case when post_node.made_by->>'kind' = 'session' then nullif(post_node.made_by->>'id', '') end) as session, true as wrote, true as reads
					union all
					select coalesce(nullif(author->'act'->>'session', ''), case when author->>'kind' = 'session' then nullif(author->>'id', '') end), true, false from above where answers is null
					union all
					select addressed, false, true from above where answers is null
				)
				select distinct stands.party from named
				cross join lateral (values ('session:' || named.session, named.wrote), ('reader:session:' || named.session, named.reads)) stands(party, holds)
				where named.session is not null and stands.holds and stands.party <> all(post_node.parties)
				order by stands.party) end
		from graph_nodes post_node
		where post_node.kind = 'message' and post_node.id = m.id::text)::text[] as parties offset 0) stated)))
	union all
	-- A decline has no answer to take a time from, so it sits at the resolution's own time, and
	-- that time, not the event's, is what the window holds it to: the event is written moments
	-- after the resolution it carries.
	select 'declined', a.id::text, (x.resolution->>'at')::timestamptz, null, null, null,
	       x.resolution->'actor', x.resolution->>'reason', x.resolution->>'dispatch_words',
	       null, null, false,
	       a.id::text, a.question,
	       i.key, i.title, ar.project_key, ar.slug, ar.name,
	       false, false, false,
	       false,
	       ((a.author->>'kind' = 'session' and a.author->>'id' = $1) is true
	       or exists (select 1 from (select ask_id, session_id, since from ask_followers) f where f.ask_id = a.id and f.session_id = $1)),
	       '',
	       false
	from decline_ids x
	join (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.artifact_id) as artifact_id,
			(a.author) as author,
			(a.question) as question
		from asks a) a on a.id::text = x.id
	left join issues i on i.key = a.issue_key
	left join artifacts ar on ar.id = a.artifact_id
	left join lateral (
		select true where coalesce(i.project_key, ar.project_key) is null and /* project access: HiddenSessionClause */ coalesce(((ar.session_id) is distinct from ($4::jsonb->>'session') and (exists (
		select from session_projects placed
		where placed.session_id = (ar.session_id) and /* project access: HiddenPrivateProjectClause */ coalesce((not /* project access: ProjectClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or ($4::jsonb->'sees') ? (placed.project_key)), false) and exists (
		select from public.projects hiding where hiding.key = (placed.project_key) and hiding.visibility = 'private'
		offset 0)), false)
		offset 0
	) or exists (
		select from session_reached_projects reached
		where reached.session_id = (ar.session_id) and /* project access: HiddenPrivateProjectClause */ coalesce((not /* project access: ProjectClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or ($4::jsonb->'sees') ? (reached.project_key)), false) and exists (
		select from public.projects hiding where hiding.key = (reached.project_key) and hiding.visibility = 'private'
		offset 0)), false)
		offset 0
	) or exists (
		select from route_roster_session_projects listener
		cross join lateral jsonb_array_elements_text(listener.projects -> (ar.session_id)) listed (project_key)
		where listener.id and /* project access: HiddenPrivateProjectClause */ coalesce((not /* project access: ProjectClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or ($4::jsonb->'sees') ? (listed.project_key)), false) and exists (
		select from public.projects hiding where hiding.key = (listed.project_key) and hiding.visibility = 'private'
		offset 0)), false)
		offset 0
	) or exists (
		select from agent_sessions used
		cross join lateral unnest(used.target_project_keys || used.project_key) held (project_key)
		where used.id = (ar.session_id) and /* project access: HiddenPrivateProjectClause */ coalesce((not /* project access: ProjectClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or ($4::jsonb->'sees') ? (held.project_key)), false) and exists (
		select from public.projects hiding where hiding.key = (held.project_key) and hiding.visibility = 'private'
		offset 0)), false)
		offset 0
	))), false) offset 0
	) out_of_sight (hides) on true
	where (x.resolution->>'at')::timestamptz >= $2
	  and /* project access: ConversationFilePostClause */ coalesce((case when coalesce(i.project_key, ar.project_key) is null then ar.session_id is not null
		else /* project access: ProjectClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or ($4::jsonb->'sees') ? (coalesce(i.project_key, ar.project_key))), false) end), false) and out_of_sight.hides is null order by at desc, id desc`

const mainCutQuery = `
	with reached_by_destination as (
		select e.type, e.payload->>'id' as id, e.payload->'resolution' as resolution
		from events e
		where e.actor->>'kind' = 'user'
		  and e.type in ('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved')
		  and e.created_at >= $2
		  and e.published_destinations @> array[$3::text]
		  and e.published_at <= $4::timestamptz
	), mentioned as (
		select cd.comment_id::text as id
		from comment_deliveries cd
		where cd.session_id = $1 and cd.state in ('sent', 'queued') and cd.created_at >= $2 - interval '1 hour'
	), answer_ids as (
		select distinct id from reached_by_destination where type = 'ask.answered'
	), answer_events as materialized (
		select e.payload->>'id' as id, e.actor, e.payload->'answer' as answer
		from (select ev.id, ev.type, ev.created_at, ev.payload, ev.actor
		from (select distinct u.id from unnest(array(select id from answer_ids)) as u(id)) u
		cross join lateral (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = u.id::text and e.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed') and e.created_at > '-infinity'
			offset 0) ev
		where ev.created_at <= $4::timestamptz) e
		where e.type = 'ask.answered'
	), decline_ids as (
		-- A decline carries its own words, so the arm keeps the resolution the event recorded.
		-- An ask holds at most one decline: a resolved ask is not resolved again (api's
		-- transitionAskTx), and the only resolutions anything takes back are the retraction a
		-- document's settlement wrote when the block left (docs.settlementRetraction) and the
		-- withdrawal an issue's close wrote, which its reopen undoes - never a decline. The
		-- distinct on is what holds the list to one item per ask, the latest decline of it,
		-- whatever the events hold.
		select distinct on (id) id, resolution
		from reached_by_destination
		where type = 'ask.resolved' and resolution->>'kind' = 'declined'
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
		select id from reached_by_destination where type in ('message.created', 'message.answered')
		union
		select md.message_id::text
		from message_deliveries md
		where md.session_id = $1 and md.state in ('sent', 'queued')
		  and md.created_at >= $2 - interval '1 hour'
	), failed_receipt_ids as (
		select null::text as id where false
	)
	select 'answer' as kind, a.id::text as id, (n.answer->>'at')::timestamptz as at,
	       null::timestamptz as edited_at, null::timestamptz as deleted_at, null::jsonb as deleted_by,
	       null::jsonb as author, null::text as body, null::text as dispatch_words, n.answer, a.answer as row_answer,
	       (select count(distinct ae.answer->>'at') from answer_events ae
	         where ae.id = x.id and ae.actor->>'kind' = 'user' and ae.actor->>'id' = ae.answer->>'user') > 1 as replaced,
	       a.id::text as ask_id, a.question as ask_question,
	       i.key as issue_key, i.title as issue_title, ar.project_key, ar.slug, ar.name,
	       false as mentioned, false as in_comment_thread, false as on_document,
	       false as replies_to_session,
	       ((a.author->>'kind' = 'session' and a.author->>'id' = $1) is true
	       or exists (select 1 from ask_followers f where f.ask_id = a.id and f.session_id = $1)) as owns,
	       ''::text as command_outcome,
	       false as targeted
	from answer_ids x
	join asks a on a.id::text = x.id
	cross join lateral (select case when a.node_kind is null then a.answer when (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = a.id::text and t.kind = 'answer_state' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0) = 'answered' then jsonb_build_object(
			'user', (select f.to_id from (select distinct on (t.to_kind, t.to_id) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = a.id::text and t.kind = 'answered_by' and t.to_kind <> 'value'
			order by t.to_kind, t.to_id, t.seq desc) f where f.asserted limit 1 offset 0),
			'selected', coalesce(((select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = a.id::text and t.kind = 'selected' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0))::jsonb, '[]'::jsonb),
			'text', (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = a.id::text and t.kind = 'answer' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0),
			'at', (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = a.id::text and t.kind = 'answered_at' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0)) end as answer) n
	left join issues i on i.key = a.issue_key
	left join lateral (
		select project_key from public.issues where i.key is null and key = a.issue_key offset 0
	) current_issue on true
	left join artifacts ar on ar.id = a.artifact_id
	left join lateral (
		select project_key, session_id from public.artifacts where ar.id is null and id = a.artifact_id offset 0
	) current_artifact on true
	where n.answer is not null and (n.answer->>'at')::timestamptz >= $2
	  and (case when coalesce(i.project_key, ar.project_key, current_issue.project_key, current_artifact.project_key) is null then coalesce(ar.session_id, current_artifact.session_id) is not null
		else /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (coalesce(i.project_key, ar.project_key, current_issue.project_key, current_artifact.project_key))), false) end)
	union all
	select 'comment', c.id::text, c.created_at, c.edited_at, c.deleted_at, c.deleted_by, c.author, c.body, null, null, null, false,
	       a.id::text, a.question,
	       i.key, i.title, ar.project_key, ar.slug, ar.name,
	       x.mentioned,
	       c.reply_to is not null,
	       c.artifact_id is not null or c.anchor->>'artifact_id' is not null,
	       false,
	       ((a.author->>'kind' = 'session' and a.author->>'id' = $1) is true
	       or exists (select 1 from ask_followers f where f.ask_id = a.id and f.session_id = $1)),
	       '',
	       false
	from comment_ids x
	join comments c on c.id::text = x.id
	left join asks a on a.id = c.ask_id
	left join issues i on i.key = c.issue_key
	left join lateral (
		select project_key from public.issues where i.key is null and key = c.issue_key offset 0
	) current_issue on true
	left join artifacts ar on ar.id = c.artifact_id
	left join lateral (
		select project_key, session_id from public.artifacts where ar.id is null and id = c.artifact_id offset 0
	) current_artifact on true
	where c.author->>'kind' = 'user' and c.created_at >= $2
	  and (case when coalesce(i.project_key, ar.project_key, current_issue.project_key, current_artifact.project_key) is null then coalesce(ar.session_id, current_artifact.session_id) is not null
		else /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (coalesce(i.project_key, ar.project_key, current_issue.project_key, current_artifact.project_key))), false) end)
	union all
	select 'message', m.id::text, m.created_at, m.edited_at, m.deleted_at, m.deleted_by, m.author, m.body, null, null, null, false,
	       null, null,
	       i.key, i.title, null, null, null,
	       false, false, false,
	       exists (select 1 from messages p where p.id = m.in_reply_to
	               and p.author->>'kind' = 'session' and p.author->>'id' = $1),
	       false,
	       case when accepted.session_id = $1 then
			coalesce(accepted.command_outcome,
				case when accepted.stopped then 'not_sent' end,
				legacy.outcome, 'not_known')
		    when taken.delivery in ('steer', 'aside')
			 and (m.in_reply_to is null or exists (
		with recursive ancestors as (
			select p.in_reply_to, p.target, p.broadcast_id
			from messages p where p.id = m.in_reply_to
			union all
			select p.in_reply_to, p.target, p.broadcast_id
			from messages p join ancestors a on p.id = a.in_reply_to
		)
		select from ancestors
		where in_reply_to is null and target = 'session:' || $1 and broadcast_id is null
	))
		    then 'not_known' else '' end,
	       m.target is not null
	from message_ids x
	full join failed_receipt_ids s on s.id = x.id
	join messages m on m.id::text = coalesce(x.id, s.id)
	left join issues i on i.key = m.issue_key
	left join lateral (
		select project_key from public.issues where i.key is null and key = m.issue_key offset 0
	) current_issue on true
	cross join lateral (
		select case when m.issue_key is null and m.broadcast_id is null
			and m.target = 'session:' || $1 and not (m.author ? 'act')
		    then case when left(m.body, 1) in ('/', '!')
		then substring(m.body from U&'^(/[^\0009-\000D\0020\00A0\1680\2000-\200A\2028\2029\202F\205F\3000\FEFF]*|!)') end end as head
	) cmd
	left join lateral (
		-- The one accepted attempt wins, even if someone later tried a different mode.
		select d.session_id, d.state, d.reply_id, d.command_outcome,
		       d.state = 'failed' and d.error = 'The message was not sent: this session closed before the command ran.' as stopped
		from message_deliveries d
		where d.message_id = m.id and d.accepted_at is not null and cmd.head is not null
		limit 1
	) accepted on true
	left join lateral (
		-- Without an accept, the last taken Send or Aside identifies a command but proves no outcome.
		-- Whoever asked for that attempt does not matter, since only the accept route decides a turn.
		-- Keep the attempt walk keyed by message. Pushing the recipient's window into this
		-- subquery lets the planner scan that same window again for every command.
		select d.delivery
		from (
			select attempt, delivery, session_id, state, created_at
			from message_deliveries
			where message_id = m.id and accepted.session_id is null and cmd.head is not null
			order by attempt desc offset 0
		) d
		where d.session_id = $1 and d.state in ('sent', 'queued')
		  and d.created_at >= $2 - interval '1 hour'
		order by d.attempt desc limit 1
	) taken on true
	-- The explicit fact stands without reading the reply. Older replies are classified in
	-- SQL so even the v1 cap and v2 paging (applied after List) need no output bodies.
	left join messages reply on accepted.session_id = $1
		and accepted.command_outcome is null and accepted.stopped is not true
		and reply.id = accepted.reply_id and reply.in_reply_to = m.id
		and reply.author->>'kind' = 'session' and reply.author->>'id' = $1
	left join lateral (
		select classified.outcome
		from (
			select reply.body, reply.created_at, reply.id
			where reply.id is not null and reply.body <> cmd.head || $$ is still running: it waits for the turn this session is in, or for an answer at the session's own terminal. Its output follows in another reply.$$
			union all
			select r.body, r.created_at, r.id from messages r
			where reply.body = cmd.head || $$ is still running: it waits for the turn this session is in, or for an answer at the session's own terminal. Its output follows in another reply.$$
			  and r.in_reply_to = reply.id
			  and r.author->>'kind' = 'session' and r.author->>'id' = $1
		) r
		cross join lateral (
			select case
	when r.body in ('The message was not sent: this session closed before the command ran.', 'The message was not sent: this session is no longer the one open here.') then 'not_sent'
	when r.body like 'Your command ran, and Dispatch refused its output: _%' then 'ran'
	when cmd.head = '!' then (
	select case
		when report like 'The command was not run: _%' then 'refused'
		when report = 'The command printed nothing.' then 'ran'
		when starts_with(report, E'The command printed nothing.\n\n') then case
			when report like E'The command printed nothing.\n\nThe command could not start: _%' then 'refused'
			else 'ran' end
		when closing > 1 and substr(output, closing - 1, 1) = E'\n' and
			(length(output) = closing + length(fence) - 1 or substr(output, closing + length(fence), 2) = E'\n\n') then 'ran'
		end
	from (select substr(r.body, length(m.body) + 3) as report
		where starts_with(r.body, m.body || E'\n\n')) shell
	cross join lateral (select substring(report from '^(\x60{3,})\n') as fence offset 0) f
	cross join lateral (select substr(report, length(fence) + 2) as output offset 0) o
	cross join lateral (select strpos(output, fence) as closing offset 0) c)
	when cmd.head = '/' and r.body = 'This message was not run: the mod could not command.run: claude-envoy: $.command.run takes { command, args? } (the command''s name without the slash)' then 'refused'
	when r.body in (cmd.head || ' was not run: the mod link is closed',
			cmd.head || ' was not run: the mod link closed before the request was sent')
		or (starts_with(r.body, cmd.head || ' was not run: the mod request ')
			and substr(r.body, length(cmd.head || ' was not run: the mod request ') + 1)
				~ '^[a-z.-]+ was not sent before its [0-9]+ ms timeout$') then 'not_sent'
	when starts_with(r.body, cmd.head || ' was not run: the mod did not answer ')
		or r.body = cmd.head || ' was not run: the mod link closed before the mod answered' then null
	when r.body = cmd.head || ' runs only in the session''s own terminal; nothing was sent.'
		or (starts_with(r.body, cmd.head || ' was not run: ') and r.body <> cmd.head || ' was not run: ') then 'refused'
	when r.body = cmd.head || ' ran in this session and printed nothing.' then 'ran'
	when split_part(cmd.head, ':', 1) in ('/model', '/models') then case
		when starts_with(r.body, 'Failed to set model: ') or starts_with(r.body, 'Unknown model: ') then 'refused'
		when r.body like 'The session''s model is now _%.' or r.body like 'Model set to _%.'
			or (m.body ~ U&'^/models?:?[\0009-\000D\0020\00A0\1680\2000-\200A\2028\2029\202F\205F\3000\FEFF]*$' and starts_with(r.body, 'Current model: ')) then 'ran' end
	when split_part(cmd.head, ':', 1) = '/effort' then case
		when starts_with(r.body, 'Unknown thinking level: ') then 'refused'
		when cmd.head = '/effort' and r.body ~ E'^Invalid argument: [^\\r\\n]+\\. Valid options are: [^\\r\\n]+$' then 'refused'
		when r.body like 'The session''s thinking level is now _%.' or r.body like 'Thinking set to _%.'
			or (m.body ~ U&'^/effort:?[\0009-\000D\0020\00A0\1680\2000-\200A\2028\2029\202F\205F\3000\FEFF]*$' and (r.body ~ E'^Thinking: [^\\r\\n]+\\nAvailable: [^\\r\\n]+$'
				or (cmd.head = '/effort' and r.body = 'Usage: /effort <low|medium|high|xhigh|max|auto>'))) then 'ran' end
	when cmd.head = '/session' and split_part(r.body, E'\n', 1) = 'Session: ' || $1 then 'ran'
	when cmd.head = '/compact' and starts_with(r.body, 'Compaction complete') then 'ran'
	end as outcome offset 0
		) classified
		where classified.outcome is not null
		order by r.created_at desc, r.id desc limit 1
	) legacy on true
	where m.author->>'kind' = 'user' and m.created_at >= $2
	  and (x.id is not null or (accepted.session_id = $1
		and accepted.state = 'failed' and (accepted.command_outcome is not null or accepted.stopped)))
	  and (m.issue_key is null or /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (coalesce(i.project_key, current_issue.project_key))), false))
	union all
	-- A decline has no answer to take a time from, so it sits at the resolution's own time, and
	-- that time, not the event's, is what the window holds it to: the event is written moments
	-- after the resolution it carries.
	select 'declined', a.id::text, (x.resolution->>'at')::timestamptz, null, null, null,
	       x.resolution->'actor', x.resolution->>'reason', x.resolution->>'dispatch_words',
	       null, null, false,
	       a.id::text, a.question,
	       i.key, i.title, ar.project_key, ar.slug, ar.name,
	       false, false, false,
	       false,
	       ((a.author->>'kind' = 'session' and a.author->>'id' = $1) is true
	       or exists (select 1 from ask_followers f where f.ask_id = a.id and f.session_id = $1)),
	       '',
	       false
	from decline_ids x
	join asks a on a.id::text = x.id
	left join issues i on i.key = a.issue_key
	left join lateral (
		select project_key from public.issues where i.key is null and key = a.issue_key offset 0
	) current_issue on true
	left join artifacts ar on ar.id = a.artifact_id
	left join lateral (
		select project_key, session_id from public.artifacts where ar.id is null and id = a.artifact_id offset 0
	) current_artifact on true
	where (x.resolution->>'at')::timestamptz >= $2
	  and (case when coalesce(i.project_key, ar.project_key, current_issue.project_key, current_artifact.project_key) is null then coalesce(ar.session_id, current_artifact.session_id) is not null
		else /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (coalesce(i.project_key, ar.project_key, current_issue.project_key, current_artifact.project_key))), false) end) order by at desc, id desc`
