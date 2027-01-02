
with events as not materialized (select * from public.events where created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz),
issues as not materialized (select i.key as key,
		i.project_key as project_key,
		i.number as number,
		coalesce(s.payload->>'title', '') as title,
		coalesce(s.payload->>'status', 'triage') as status,
		array(select jsonb_array_elements_text((case jsonb_typeof(s.payload->'labels') when 'array' then s.payload->'labels' else '[]'::jsonb end))) as labels,
		s.payload->>'parent' as parent_key,
		s.payload->>'route' as route,
		i.created_by as created_by,
		i.created_at as created_at,
		greatest(
			(select max(e.created_at) from public.events e
				where e.issue_key = i.key and e.type not in ('issue.created', 'issue.updated', 'issue.closed') and e.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz),
			(select max(e.created_at) from public.events e
				where e.issue_key = i.key and e.type in ('issue.created', 'issue.updated', 'issue.closed') and e.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz),
			(s.payload->>'updated_at')::timestamptz) as updated_at,
		(s.payload->>'closed_at')::timestamptz as closed_at,
		greatest(s.seq, (select max(e.seq) from public.events e
				where e.issue_key = i.key and e.type not in ('issue.created', 'issue.updated', 'issue.closed') and e.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz)) as last_seq,
		public.issue_search_vector(i.key, coalesce(s.payload->>'title', ''), (
			select case when v.markdown is not null then v.markdown else artifact_version_text(v.artifact_id, v.number) end from public.artifacts a join public.artifact_versions v on v.artifact_id = a.id
			where a.issue_key = i.key and a.is_primary and v.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
			order by v.number desc limit 1)) as search,
		(coalesce(s.payload->>'rank', '') collate "C") as rank,
		(s.payload->>'priority')::smallint as priority,
		s.payload->>'assignee' as assignee,
		(select nullif(x.claim, 'null'::jsonb) from (
			select s.seq, s.payload->'claim' as claim
			union all
			(select e.seq, e.payload->'claim' from public.events e
				where e.issue_key = i.key and e.type in ('issue.claimed', 'issue.released')
					and e.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
				order by e.seq desc limit 1)
		) x order by x.seq desc limit 1)->'actor' as claimed_by,
		((select nullif(x.claim, 'null'::jsonb) from (
			select s.seq, s.payload->'claim' as claim
			union all
			(select e.seq, e.payload->'claim' from public.events e
				where e.issue_key = i.key and e.type in ('issue.claimed', 'issue.released')
					and e.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
				order by e.seq desc limit 1)
		) x order by x.seq desc limit 1)->>'at')::timestamptz as claimed_at,
		i.tasks_done as tasks_done,
		i.tasks_total as tasks_total,
		i.tasks_version as tasks_version,
		public.title_lexemes(coalesce(s.payload->>'title', '')) as title_lexemes,
		s.payload->>'repo' as repo,
		null::timestamptz as last_event_at,
		null::bigint as last_event_at_seq,
		(s.payload->>'due_date')::date as due_date
	from public.issues i
	cross join lateral (select e.seq, e.created_at, e.payload from public.events e
			where e.issue_key = i.key and e.type in ('issue.created', 'issue.updated', 'issue.closed')
				and e.seq = (
					select sx.seq from public.events sx
					where sx.issue_key = i.key and sx.type in ('issue.created', 'issue.updated', 'issue.closed')
						and sx.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
					order by sx.seq desc limit 1)
			limit 1) s),
projects as not materialized (select p.key as key,
		p.name as name,
		p.next_number - (
			select count(*) from public.events e
			where e.type = 'issue.created' and e.created_at > '2026-11-15T07:01:28.123456Z'::timestamptz and e.payload->>'project' = p.key
		)::integer as next_number,
		p.created_at as created_at,
		coalesce((select e.seq from public.events e where e.project_key = p.key and e.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
			order by e.seq desc limit 1), 0) as last_seq,
		coalesce(
			(select e.payload->>'assignee' from public.events e
				where e.project_key = p.key and e.type in ('settings.project_default_assignee.updated') and e.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
				order by e.seq desc limit 1),
			case when '2026-11-15T07:01:28.123456Z'::timestamptz >= '2026-11-15T07:01:28Z'::timestamptz and not exists (
				select from public.events e
				where e.project_key = p.key and e.type in ('settings.project_default_assignee.updated') and e.created_at > '2026-11-15T07:01:28.123456Z'::timestamptz)
			then p.default_assignee end) as default_assignee,
		coalesce(
			(select array(select jsonb_array_elements_text((case jsonb_typeof(e.payload->'gated_steps') when 'array' then e.payload->'gated_steps' else '[]'::jsonb end))) from public.events e
				where e.project_key = p.key and e.type in ('project.created', 'project.updated') and e.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
				order by e.seq desc limit 1),
			case when not exists (
				select from public.events e
				where e.project_key = p.key and e.type in ('project.created', 'project.updated') and e.created_at > '2026-11-15T07:01:28.123456Z'::timestamptz)
			then p.gated_steps else '{}'::text[] end) as gated_steps,
		p.owner as owner,
		p.visibility as visibility,
		p.slack_channels as slack_channels,
		p.slack_channels_changed_at as slack_channels_changed_at,
		case
			when exists (
				select from public.events e
				where e.project_key = p.key and e.type in ('project.created', 'project.updated') and e.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
					and e.created_at >= (select m.applied_at from public.schema_migrations m where m.version = 20261119000230))
			then (select e.payload->>'default_repo' from public.events e
				where e.project_key = p.key and e.type in ('project.created', 'project.updated') and e.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
					and e.created_at >= (select m.applied_at from public.schema_migrations m where m.version = 20261119000230)
				order by e.seq desc limit 1)
			when '2026-11-15T07:01:28.123456Z'::timestamptz >= (select m.applied_at from public.schema_migrations m where m.version = 20261119000230) and not exists (
				select from public.events e
				where e.project_key = p.key and e.type in ('project.created', 'project.updated') and e.created_at > '2026-11-15T07:01:28.123456Z'::timestamptz)
			then p.default_repo
			else null::text
		end as default_repo,
		coalesce(
			(select coalesce((e.payload->>'proven_sessions')::boolean, false) from public.events e
				where e.project_key = p.key and e.type in ('project.created', 'project.updated') and e.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
				order by e.seq desc limit 1),
			case when not exists (
				select from public.events e
				where e.project_key = p.key and e.type in ('project.created', 'project.updated') and e.created_at > '2026-11-15T07:01:28.123456Z'::timestamptz)
			then p.proven_sessions else false end) as proven_sessions
	from public.projects p
	where p.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz),
asks as not materialized (select a.id as id,
		a.issue_key as issue_key,
		a.author as author,
		coalesce(s.payload->>'question', '') as question,
		(case jsonb_typeof(s.payload->'options') when 'array' then s.payload->'options' else '[]'::jsonb end) as options,
		coalesce((s.payload->>'multiple')::boolean, false) as multiple,
		coalesce(s.payload->>'urgency', 'med') as urgency,
		nullif(s.payload->'anchor', 'null'::jsonb) as anchor,
		coalesce(s.payload->>'state', 'open') as state,
		case when a.node_kind is null or coalesce(s.payload->>'state', 'open') = 'answered' then nullif(s.payload->'answer', 'null'::jsonb) end as answer,
		a.created_at as created_at,
		case when a.node_kind is null or coalesce(s.payload->>'state', 'open') = 'resolved' then nullif(s.payload->'resolution', 'null'::jsonb) end as resolution,
		a.artifact_id as artifact_id,
		(s.payload->>'edited_at')::timestamptz as edited_at,
		a.kind as kind,
		nullif(s.payload->'approval', 'null'::jsonb) as approval,
		s.payload->>'block_id' as block_id,
		coalesce((s.payload->'block_artifact'->>'id')::uuid, a.block_artifact_id) as block_artifact_id,
		public.search_vector('', public.search_text(coalesce(s.payload->>'question', '') || ' ' || public.ask_search_suffix((case jsonb_typeof(s.payload->'options') when 'array' then s.payload->'options' else '[]'::jsonb end), nullif(s.payload->'answer', 'null'::jsonb)))) as search,
		case when a.kind = 'approval' then (
			select (r.payload->>'id')::uuid
			from (
				select ev.id from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = a.id::text and e.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed') and e.created_at > '-infinity'
			offset 0) ev
				where ev.type = 'ask.handed_back' and ev.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
				order by ev.id desc limit 1
			) h
			cross join lateral (
				select ce.payload from public.comments c
				cross join lateral (select ce.id, ce.created_at, ce.payload from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = c.id::text and e.type in ('comment.created', 'comment.answered')
			offset 0) ce
					order by ce.id limit 1) ce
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
	from public.asks a
	cross join lateral (
		select ev.payload from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = a.id::text and e.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed') and e.created_at > '-infinity'
			offset 0) ev
		where ev.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
		order by ev.id desc limit 1
	) s),
comments as not materialized (select c.id as id,
		c.issue_key as issue_key,
		c.author as author,
		b.body as body,
		nullif(p.payload->'anchor', 'null'::jsonb) as anchor,
		c.reply_to as reply_to,
		coalesce((p.payload->>'resolved')::boolean, false) as resolved,
		case when c.deleted_at is null then nullif(p.payload->'suggestion', 'null'::jsonb) end as suggestion,
		c.created_at as created_at,
		c.ask_id as ask_id,
		c.artifact_id as artifact_id,
		public.search_vector('', public.search_text(b.body)) as search,
		nullif(p.payload->'resolved_by', 'null'::jsonb) as resolved_by,
		(p.payload->>'resolved_at')::timestamptz as resolved_at,
		(p.payload->>'edited_at')::timestamptz as edited_at,
		c.turn as turn,
		c.written_version as written_version,
		c.replies_to_block as replies_to_block,
		c.answers as answers,
		c.node_kind as node_kind,
		c.node_address as node_address,
		c.deleted_at as deleted_at,
		c.deleted_by as deleted_by,
		c.replies_to_quote as replies_to_quote,
		c.replies_to_occurrence as replies_to_occurrence,
		c.project_key,
		c.direct_session_id as direct_session_id,
		c.broadcast_id as broadcast_id,
		c.broadcast_position as broadcast_position,
		c.owner, c.parties, c.target_project_keys, c.target_owner_required, c.target_parties,
		c.copied_project_keys, c.copied_owner_required, c.copied_parties,
		c.writer_project, c.writer_person, c.writer_recorded, c.writer_decides, c.writer_project_known, c.writer_origin,
		c.recipient_project, c.recipient_person, c.recipient_decided
	from public.comments c
	cross join lateral (
		select from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = c.id::text and e.type in ('comment.created', 'comment.answered')
			offset 0) r
		where r.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
		limit 1
	) created
	cross join lateral (
		select r.id, r.payload from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = c.id::text and e.type in ('comment.created', 'comment.answered', 'comment.edited', 'comment.deleted', 'comment.resolved', 'comment.reopened', 'comment.anchor_refreshed', 'suggestion.accepted', 'suggestion.rejected')
			offset 0) r
		where r.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
		order by r.id desc limit 1
	) p
	left join lateral (select r.id, r.created_at from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = c.id::text and e.type in ('comment.created', 'comment.answered', 'comment.edited', 'comment.deleted', 'comment.resolved', 'comment.reopened', 'comment.anchor_refreshed', 'suggestion.accepted', 'suggestion.rejected')
			offset 0) r
		where r.type in ('comment.edited', 'comment.deleted') and r.created_at > '2026-11-15T07:01:28.123456Z'::timestamptz
		order by r.id limit 1) f on true
	cross join lateral (select case
			when c.deleted_at is not null then ''
			when f.id is null then c.body
			when f.created_at >= (select m.applied_at from public.schema_migrations m where m.version = 20261110224508) then coalesce((
				select h.body from public.post_body_history h
				where h.comment_id = c.id
				order by h.edited_at, h.id
				offset (select count(*) from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = c.id::text and e.type in ('comment.created', 'comment.answered', 'comment.edited', 'comment.deleted', 'comment.resolved', 'comment.reopened', 'comment.anchor_refreshed', 'suggestion.accepted', 'suggestion.rejected')
			offset 0) r
		where r.type in ('comment.edited', 'comment.deleted') and r.created_at >= (select m.applied_at from public.schema_migrations m where m.version = 20261110224508) and r.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz) limit 1), '')
			when coalesce((p.payload->>'body_truncated')::boolean, false) then ''
			else coalesce(p.payload->>'body', '')
		end as body) b),
messages as not materialized (select m.id as id,
		m.issue_key as issue_key,
		m.author as author,
		b.body as body,
		m.created_at as created_at,
		public.search_vector('', public.search_text(b.body)) as search,
		m.in_reply_to as in_reply_to,
		m.target as target,
		m.broadcast_id as broadcast_id,
		m.broadcast_position as broadcast_position,
		m.replies_to_block as replies_to_block,
		(p.payload->>'edited_at')::timestamptz as edited_at,
		m.deleted_at as deleted_at,
		m.deleted_by as deleted_by,
		m.replies_to_quote as replies_to_quote,
		m.replies_to_occurrence as replies_to_occurrence,
		m.project_key, m.owner, m.parties, m.target_project_keys,
		m.target_owner_required, m.target_parties,
		m.copied_project_keys, m.copied_owner_required, m.copied_parties,
		m.writer_project, m.writer_person, m.writer_recorded, m.writer_decides,
		m.writer_project_known, m.writer_origin, m.recipient_project,
		m.recipient_person, m.recipient_decided
	from public.messages m
	left join lateral (
		select r.id, r.payload from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = m.id::text and e.type in ('message.created', 'message.answered', 'message.edited', 'message.deleted')
			offset 0) r
		where r.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
		order by r.id desc limit 1
	) p on true
	left join lateral (select r.id, r.created_at from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = m.id::text and e.type in ('message.created', 'message.answered', 'message.edited', 'message.deleted')
			offset 0) r
		where r.type in ('message.edited', 'message.deleted') and r.created_at > '2026-11-15T07:01:28.123456Z'::timestamptz
		order by r.id limit 1) f on true
	cross join lateral (select case
			when m.deleted_at is not null then ''
			when f.id is null then m.body
			when f.created_at >= (select m.applied_at from public.schema_migrations m where m.version = 20261110224508) then coalesce((
				select h.body from public.post_body_history h
				where h.message_id = m.id
				order by h.edited_at, h.id
				offset (select count(*) from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = m.id::text and e.type in ('message.created', 'message.answered', 'message.edited', 'message.deleted')
			offset 0) r
		where r.type in ('message.edited', 'message.deleted') and r.created_at >= (select m.applied_at from public.schema_migrations m where m.version = 20261110224508) and r.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz) limit 1), '')
			when coalesce((p.payload->>'body_truncated')::boolean, false) then ''
			else coalesce(p.payload->>'body', '')
		end as body) b
	where m.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz),
artifacts as not materialized (select a.id as id,
		a.issue_key as issue_key,
		a.slug as slug,
		coalesce((
			select r.payload->>'previous_name' from public.events r
			where r.type = 'artifact.renamed' and r.payload->'artifact'->>'id' = a.id::text
				and r.created_at > '2026-11-15T07:01:28.123456Z'::timestamptz
			order by r.id limit 1), a.name) as name,
		a.kind as kind,
		a.is_primary as is_primary,
		a.created_by as created_by,
		a.created_at as created_at,
		a.project_key as project_key,
		a.ref_key as ref_key,
		coalesce((select e.seq from public.events e where e.artifact_id = a.id and e.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
			order by e.seq desc limit 1), 0) as last_seq,
		a.session_id as session_id,
		case
			when retirement.artifact_id is null then a.role
			when retirement.retired_at <= '2026-11-15T07:01:28.123456Z'::timestamptz then null
			else (select nullif(e.payload->>'role', '') from ((select * from public.events
				where issue_key = a.issue_key and type = 'document.retired' and payload->>'artifact_id' = a.id::text
				order by seq limit 1)
			union all
			(select * from public.events
				where a.issue_key is null and artifact_id = a.id and type = 'document.retired' and payload->>'artifact_id' = a.id::text
				order by seq limit 1)) e
				order by e.seq limit 1) end as role,
		a.subject_project, a.owner, a.parties,
		a.writer_project, a.writer_person, a.writer_recorded, a.writer_decides,
		a.writer_project_known, a.writer_origin, a.recipient_project
	from public.artifacts a
	left join public.artifact_retirements retirement on retirement.artifact_id = a.id
	where a.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
		or (a.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz + interval '1 hour'
			and (select v.created_at from public.artifact_versions v where v.artifact_id = a.id and v.number = 1) <= '2026-11-15T07:01:28.123456Z'::timestamptz)),
artifact_versions as not materialized (select * from public.artifact_versions where created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz), q as not materialized (select websearch_to_tsquery('english', regexp_replace(regexp_replace(regexp_replace($1, '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v(!&|<])(--[-]*[!&|()<]*[^- \t\n\r\f\v"!&|()<](?:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<])?)([()!&|<]*)(?=[ \t\n\r\f\v"]|$)', '\1"\2"\3', 'g'), '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v])([-(!&|<]*)([^ \t\n\r\f\v"]*:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<:])([)!&|<:]*)(?=[ \t\n\r\f\v"]|$)', '\1\2"\3"\4', 'g'), '(^|[ \t\n\r\f\v!&|()<"])(?<=^[^"]*(?:"[^"]*"[^"]*)*)((?:or|oR|Or)(?:[^-_[:alnum:] \t\n\r\f\v!&|()<"][^ \t\n\r\f\v!&|()<"]*)?)(?=[ \t\n\r\f\v!&|()<"]|$)', '\1"\2"', 'g')) as tsq,
         $4::text as term, $12::text[] as own_keys,
         $13::text as status_filter, $14::text as author_filter, $15::timestamptz as updated_since,
         $17::jsonb as viewer, $2::text as projects),
text_versions as not materialized (select v.kind, v.id, v.issue_key, v.project_key, v.event_id, v.event_seq, v.started_at, v.body,
        v.spec_artifact_id, v.spec_version,
        case when v.kind = 'issue' and v.spec_version is not null and v.ended_at < 'infinity'
                  and (select s.spec_vector from public.search_text_versions_spec s
                        where s.id = v.id and s.event_seq = v.event_seq
                          and s.fill_token = (select f.token from public.search_text_versions_fill f where f.id = 1)) = 'version'
             then coalesce(ts_filter(v.search, '{a}') || setweight((select artifact_version_search(a.search) from public.artifact_versions a
                                            where a.artifact_id = v.spec_artifact_id and a.number = v.spec_version), 'C'), v.search)
             else v.search
        end as search,
        case v.kind
          when 'comment' then (select c.deleted_at from public.comments c
                                where c.id = case when pg_input_is_valid(v.id, 'uuid') then v.id::uuid end)
          when 'message' then (select m.deleted_at from public.messages m
                                where m.id = case when pg_input_is_valid(v.id, 'uuid') then v.id::uuid end)
        end as deleted_at,
        v.search as match_search
   from public.search_text_versions v
  where v.started_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
    and v.ended_at > '2026-11-15T07:01:28.123456Z'::timestamptz),
meaning_issue_candidates as (
  select w.item as issue_key, w.item as id, w.kept->>'title' as issue_title, w.kept->>'status' as issue_status,
         (w.kept->>'updated_at')::timestamptz as updated_at, w.distance
    from (
      with copies as materialized (
        select public.meaning_vectors_kind_filled('issue') and public.vector_norm($9::vector) between 0.1 and 1000 as ready,
               1 - $10::float8 as floor
      ),
      first as materialized (
        select n.id, n.covers, n.distance, row_number() over () as place
          from public.search_texts_copied('issue', $11, '2026-11-15T07:01:28.123456Z'::timestamptz, null, $9::vector, 1500) n
         where (select copies.ready from copies)
      ),
      rest as materialized (
        select n.id, n.covers, n.distance, row_number() over () as place
          from public.search_texts_copied('issue', $11, '2026-11-15T07:01:28.123456Z'::timestamptz, null, $9::vector, null) n
         where (select f.distance from first f where f.place = 1500) <= (select copies.floor + 0.00137 from copies)
        offset 1500
      ),
      texts as materialized (
        select t.* from (
          select * from first
          union all
          select * from rest
          union all
          select n.id, n.covers, n.distance, row_number() over ()
            from public.search_texts_nearest('issue', $11, '2026-11-15T07:01:28.123456Z'::timestamptz, null, $9::vector) n
           where not (select copies.ready from copies)
        ) t
         where t.distance <= (select copies.floor + 0.00137 from copies)
      ),
      -- One look at each text, in the order of the copies, and no look past the last that is asked for.
      tested as materialized (
        select e.id as window_id, e.covers, e.id as item, e.distance,
               case when e.id not in (
                   select item_node.id from graph_nodes item_node
                    where item_node.kind = 'issue' and /* visibility predicate: issue */item_node.visibility <> 'project'
                      and not /* visibility predicate: issue */((item_node.visibility <> 'author' or coalesce(case
		when coalesce(item_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(item_node.made_by->>'owner') else item_node.made_by->>'owner' end)
		when item_node.made_by->>'kind' = 'user' and coalesce(item_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(item_node.made_by->>'id') else item_node.made_by->>'id' end)
		when coalesce(item_node.made_by->>'id', '') <> ''
		     and (coalesce(item_node.made_by->>'kind', '') <> 'session' or item_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(item_node.made_by->>'kind', ''), 'id', case when coalesce(item_node.made_by->>'kind', '') = 'person' then user_threads_login(item_node.made_by->>'id') else item_node.made_by->>'id' end)
		when coalesce(item_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(item_node.made_by->>'service') else item_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false)) and true)) then (select jsonb_build_object('title', i.title, 'status', i.status, 'updated_at', i.updated_at)
                from (
                  with issue_row as materialized (
                    select i.key, i.title, i.status, i.updated_at, present_issue.title as present_title
                      from public.issues present_issue
		cross join lateral (select (present_issue.updated_at <= '2026-11-15T07:01:28.123456Z'::timestamptz) as unchanged offset 0) i_unchanged
		cross join lateral (
			select present_issue.key, present_issue.project_key, present_issue.title, present_issue.status, present_issue.created_by, present_issue.updated_at where i_unchanged.unchanged
			union all
			select x.key, x.project_key, x.title, x.status, x.created_by, x.updated_at from issues x where x.key = present_issue.key and not i_unchanged.unchanged
		) i, q
                     where present_issue.key = e.id and ($2 = '' or i.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (i.project_key)), false), false) is not null)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or i.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or i.updated_at >= q.updated_since)
                  )
                  select * from issue_row
                ) i
                join lateral (
                  select n.body, n.spec_artifact_id, n.spec_version from public.search_text_versions n
                   where n.kind = 'issue' and n.id = i.key and n.started_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
                   order by n.event_seq desc limit 1
                ) v on v.body = i.present_title
                left join public.artifacts present_spec on present_spec.issue_key = i.key and present_spec.is_primary
               where v.spec_artifact_id is not distinct from present_spec.id
                 and v.spec_version is not distinct from (select max(n.number) from public.artifact_versions n where n.artifact_id = present_spec.id)
                 limit 1) end as kept
          from texts e
      ),
      border as materialized (
        select coalesce((select t.distance from tested t where t.kept is not null offset $7::bigint - 1 limit 1), 'infinity') as distance
      ),
      -- Every text that stands among the nearest by its exact distance is here: a copy is wrong by less than the margin.
      found as materialized (
        select t.* from (
          select * from tested
           limit (select t.place - 1 from texts t where t.distance > (select border.distance + 2 * 0.00137 from border) limit 1)
        ) t
         where t.kept is not null
      ),
      best as materialized (
        select case when count(*) = $7 then max(i.distance) else 'infinity' end as distance
          from (select min(f.distance) as distance from found f group by f.item order by 1 limit $7) i
      )
      -- The exact distance decides which items are the best and in what order, which texts are the last and which pass
      -- the floor. Between these the distance by the copy tells as much.
      select f.window_id, f.covers, f.item, f.kept,
             case when not copies.ready
                    or f.distance > best.distance + 2 * 0.00137
                   and f.distance < least(border.distance - 2 * 0.00137, copies.floor - 0.00137) then f.distance
                  else (select (x.embedding <=> $9::vector) + 0 from public.embeddings x where x.kind = 'issue' and x.id = f.window_id) end as distance
        from found f, copies, border, best
       order by distance, f.window_id
       limit $7
    ) w
),
meaning_issue as (
  select 'issue' as kind, 'meaning' as list, issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         issue_title, issue_status, null::text as owner_project, null::text as owner_slug, null::text as owner_name, updated_at,
         false as own, 1 - distance as r
    from meaning_issue_candidates where 1 - distance >= $10
),
meaning_ask_candidates as (
  with meaning_ask_walk as materialized (
    select w.window_id, w.covers, w.item, w.distance, w.kept
      from (
      with copies as materialized (
        select public.meaning_vectors_kind_filled('ask_part') and public.vector_norm($9::vector) between 0.1 and 1000 as ready,
               1 - $10::float8 as floor
      ),
      first as materialized (
        select n.id, n.covers, n.distance, row_number() over () as place
          from public.search_texts_copied('ask_part', $11, '2026-11-15T07:01:28.123456Z'::timestamptz, null, $9::vector, 6000) n
         where (select copies.ready from copies)
      ),
      rest as materialized (
        select n.id, n.covers, n.distance, row_number() over () as place
          from public.search_texts_copied('ask_part', $11, '2026-11-15T07:01:28.123456Z'::timestamptz, null, $9::vector, null) n
         where (select f.distance from first f where f.place = 6000) <= (select copies.floor + 0.00137 from copies)
        offset 6000
      ),
      texts as materialized (
        select t.* from (
          select * from first
          union all
          select * from rest
          union all
          select n.id, n.covers, n.distance, row_number() over ()
            from public.search_texts_nearest('ask_part', $11, '2026-11-15T07:01:28.123456Z'::timestamptz, null, $9::vector) n
           where not (select copies.ready from copies)
        ) t
         where t.distance <= (select copies.floor + 0.00137 from copies)
      ),
      -- One look at each text, in the order of the copies, and no look past the last that is asked for.
      tested as materialized (
        select e.id as window_id, e.covers, (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end) as item, e.distance,
               case when (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end)::text not in (
                   select item_node.id from graph_nodes item_node
                    where item_node.kind = 'ask' and /* visibility predicate: ask */item_node.visibility <> 'project'
                      and not /* visibility predicate: ask */((item_node.visibility <> 'author' or coalesce(case
		when coalesce(item_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(item_node.made_by->>'owner') else item_node.made_by->>'owner' end)
		when item_node.made_by->>'kind' = 'user' and coalesce(item_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(item_node.made_by->>'id') else item_node.made_by->>'id' end)
		when coalesce(item_node.made_by->>'id', '') <> ''
		     and (coalesce(item_node.made_by->>'kind', '') <> 'session' or item_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(item_node.made_by->>'kind', ''), 'id', case when coalesce(item_node.made_by->>'kind', '') = 'person' then user_threads_login(item_node.made_by->>'id') else item_node.made_by->>'id' end)
		when coalesce(item_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(item_node.made_by->>'service') else item_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false)) and true)) then (select entry.kept
                  from (select (
                select jsonb_build_object('issue_key', k.issue_key, 'created_at', k.created_at)
                from (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.artifact_id) as artifact_id,
			(a.block_artifact_id) as block_artifact_id,
			(a.block_id) as block_id,
			(a.anchor) as anchor,
			(a.author) as author,
			(a.question) as question,
			(a.options) as options,
			(a.answer) as row_answer,
			(a.created_at) as created_at,
			(a.edited_at) as edited_at
		from public.asks a) k
                join lateral (
                  select n.body, n.project_key from public.search_text_versions n
                   where n.kind = 'ask' and n.id = k.id::text and n.started_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
                   order by n.event_seq desc limit 1
                ) v
                  on v.body = k.question || ' ' || ask_search_suffix(k.options, k.row_answer), q
               where k.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end) and ($2 = '' or coalesce((select present_issue.project_key from public.issues present_issue where present_issue.key = k.issue_key), (
           select p.key from artifacts a join projects p on p.key = a.project_key
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from (
		select (a.id) as id,
			(a.block_artifact_id) as block_artifact_id
		from asks a) b where b.id = k.id)))) = $2
                   or case when k.issue_key is not null then (select present_block.project_key from public.artifacts present_block where present_block.id = k.block_artifact_id) = $2 end) and /* access test */ (nullif((case when (k.issue_key is not null or (select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)) is null) then /* access test */ (nullif((case when (select /* project access: EveryProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (select
		public.dispatch_projects_cover_all(array(select jsonb_array_elements_text((select q.viewer from q)::jsonb->'sees'))))), false)) then true else /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (v.project_key)), false), false) is not null) end), false) is not null) else /* project access: OwnedRowClause */ coalesce((case when (null::text) is not null then /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (null::text)), false)
		else /* project access: PartyClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false)
		or ((('person:' || ((select q.viewer from q)::jsonb->>'person')) = any((case when ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))) is not null then array['session:' || ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)))] end)::text[])
				or ('session:' || ((select q.viewer from q)::jsonb->>'session')) = any((case when ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))) is not null then array['session:' || ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)))] end)::text[])
				or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and (not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))) is not null then array['session:' || ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)))] end)::text[]), 0) > 0))
				or (not coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))) is not null then array['session:' || ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)))] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))) is not null then array['session:' || ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)))] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ((select q.viewer from q)::jsonb->>'session')) and ('reader:session:' || ((select q.viewer from q)::jsonb->>'session')) = any((case when ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))) is not null then array['session:' || ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)))] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), (select q.viewer from q)::jsonb)), false) and (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), (select q.viewer from q)::jsonb,
			case when coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ((select q.viewer from q)::jsonb->>'person')) = any((case when ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))) is not null then array['session:' || ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)))] end)::text[]), false) or exists (
						select 1 from unnest((case when ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))) is not null then array['session:' || ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)))] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(own, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), (select q.viewer from q)::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and session_addressed_visible((substr(party, 9)), (select q.viewer from q)::jsonb)), false))
				offset 0))), false) end), false) end), false) is not null)
     and (q.author_filter = '' or k.author->>'id' = q.author_filter)
     and (q.status_filter = '' or (select (case when (present_issue.updated_at <= '2026-11-15T07:01:28.123456Z'::timestamptz) then present_issue.status
                   else (select x.status from issues x where x.key = present_issue.key) end) from public.issues present_issue where present_issue.key = k.issue_key) = q.status_filter)
                 and (case when q.updated_since is null or k.created_at >= q.updated_since then true
                           when k.edited_at >= q.updated_since then (select x.edited_at from (
		select (a.id) as id,
			(a.edited_at) as edited_at
		from asks a) x where x.id = k.id) >= q.updated_since
                           else false end)
                 limit 1) as kept offset 0) entry, q
                 where case when entry.kept is null then false else (case when (entry.kept->>'issue_key') is null or $2 = '' then true
                       when (exists (select 1 from events state_event
                            where state_event.issue_key = (entry.kept->>'issue_key') and state_event.type in ('issue.created', 'issue.updated', 'issue.closed'))
                    or exists (select 1 from public.issues present_issue
                                where present_issue.key = (entry.kept->>'issue_key') and (present_issue.updated_at <= '2026-11-15T07:01:28.123456Z'::timestamptz))) then (select present_issue.project_key from public.issues present_issue where present_issue.key = (entry.kept->>'issue_key')) = $2
                       else (select (
           select p.key from artifacts a join projects p on p.key = a.project_key
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from (
		select (a.id) as id,
			(a.block_artifact_id) as block_artifact_id
		from asks a) b where b.id = k.id))) = $2 from (
		select (a.id) as id,
			(a.artifact_id) as artifact_id
		from public.asks a) k where k.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end))
                  end) end
                 limit 1) end as kept
          from texts e
      ),
      border as materialized (
        select coalesce((select t.distance from tested t where t.kept is not null offset 1000::bigint - 1 limit 1), 'infinity') as distance
      ),
      -- Every text that stands among the nearest by its exact distance is here: a copy is wrong by less than the margin.
      found as materialized (
        select t.* from (
          select * from tested
           limit (select t.place - 1 from texts t where t.distance > (select border.distance + 2 * 0.00137 from border) limit 1)
        ) t
         where t.kept is not null
      ),
      best as materialized (
        select case when count(*) = $7 then max(i.distance) else 'infinity' end as distance
          from (select min(f.distance) as distance from found f group by f.item order by 1 limit $7) i
      )
      -- The exact distance decides which items are the best and in what order, which texts are the last and which pass
      -- the floor. Between these the distance by the copy tells as much.
      select f.window_id, f.covers, f.item, f.kept,
             case when not copies.ready
                    or f.distance > best.distance + 2 * 0.00137
                   and f.distance < least(border.distance - 2 * 0.00137, copies.floor - 0.00137) then f.distance
                  else (select (x.embedding <=> $9::vector) + 0 from public.embeddings x where x.kind = 'ask_part' and x.id = f.window_id) end as distance
        from found f, copies, border, best
       order by distance, f.window_id
       limit 1000
    ) w
  ),
  meaning_ask_issues as materialized (
    select i.key, i.title, i.status, i.updated_at
      from (
        select present_issue.*
          from (select distinct w.kept->>'issue_key' as key from meaning_ask_walk w) keys
          join public.issues present_issue on present_issue.key = keys.key
        offset 0
      ) present_issue
		cross join lateral (select (present_issue.updated_at <= '2026-11-15T07:01:28.123456Z'::timestamptz) as unchanged offset 0) i_unchanged
		cross join lateral (
			select present_issue.key, present_issue.title, present_issue.status, present_issue.updated_at where i_unchanged.unchanged
			union all
			select x.key, x.title, x.status, x.updated_at from issues x where x.key = present_issue.key and not i_unchanged.unchanged
		) i
  )
  select w.kept->>'issue_key' as issue_key, null::uuid as artifact_id, null::uuid as block_artifact_id,
         null::jsonb as anchor, w.item as id, null::text as block_id, w.window_id, w.covers,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.title as issue_title, i.status as issue_status,
         coalesce(i.updated_at, (w.kept->>'created_at')::timestamptz) as updated_at, w.distance
    from meaning_ask_walk w
    left join meaning_ask_issues i on i.key = w.kept->>'issue_key'
),
meaning_ask as (
  select distinct on (meaning_ask_candidates.id) 'ask' as kind, 'meaning' as list, issue_key, case when issue_key is null then coalesce(artifact_id, block_artifact_id) else null::uuid end,
         coalesce(artifact_id, block_artifact_id, (case when pg_input_is_valid(anchor->>'artifact_id', 'uuid') then (anchor->>'artifact_id')::uuid end)), id::text, block_id,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, 1 - distance as r
    from meaning_ask_candidates where 1 - distance >= $10
   order by meaning_ask_candidates.id, r desc, window_id
),
meaning_message_candidates as (
  with meaning_message_walk as materialized (
    select w.window_id, w.covers, w.item, w.distance, w.kept
      from (
      with copies as materialized (
        select public.meaning_vectors_kind_filled('message_block') and public.vector_norm($9::vector) between 0.1 and 1000 as ready,
               1 - $10::float8 as floor
      ),
      first as materialized (
        select n.id, n.covers, n.distance, row_number() over () as place
          from public.search_texts_copied('message_block', $11, '2026-11-15T07:01:28.123456Z'::timestamptz, null, $9::vector, 6000) n
         where (select copies.ready from copies)
      ),
      rest as materialized (
        select n.id, n.covers, n.distance, row_number() over () as place
          from public.search_texts_copied('message_block', $11, '2026-11-15T07:01:28.123456Z'::timestamptz, null, $9::vector, null) n
         where (select f.distance from first f where f.place = 6000) <= (select copies.floor + 0.00137 from copies)
        offset 6000
      ),
      texts as materialized (
        select t.* from (
          select * from first
          union all
          select * from rest
          union all
          select n.id, n.covers, n.distance, row_number() over ()
            from public.search_texts_nearest('message_block', $11, '2026-11-15T07:01:28.123456Z'::timestamptz, null, $9::vector) n
           where not (select copies.ready from copies)
        ) t
         where t.distance <= (select copies.floor + 0.00137 from copies)
      ),
      -- One look at each text, in the order of the copies, and no look past the last that is asked for.
      tested as materialized (
        select e.id as window_id, e.covers, (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end) as item, e.distance,
               case when (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end)::text not in (
                   select item_node.id from graph_nodes item_node
                    where item_node.kind = 'message' and /* visibility predicate: message */item_node.visibility <> 'project'
                      and not /* visibility predicate: message */((item_node.visibility <> 'author' or coalesce(case
		when coalesce(item_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(item_node.made_by->>'owner') else item_node.made_by->>'owner' end)
		when item_node.made_by->>'kind' = 'user' and coalesce(item_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(item_node.made_by->>'id') else item_node.made_by->>'id' end)
		when coalesce(item_node.made_by->>'id', '') <> ''
		     and (coalesce(item_node.made_by->>'kind', '') <> 'session' or item_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(item_node.made_by->>'kind', ''), 'id', case when coalesce(item_node.made_by->>'kind', '') = 'person' then user_threads_login(item_node.made_by->>'id') else item_node.made_by->>'id' end)
		when coalesce(item_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(item_node.made_by->>'service') else item_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false)) and true)) then (select entry.kept
                  from (select (
                select jsonb_build_object('issue_key', m.issue_key, 'created_at', m.created_at)
                from public.messages m, q
               where m.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end) and m.deleted_at is null and m.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
                 and (case when coalesce(m.edited_at, m.created_at) <= '2026-11-15T07:01:28.123456Z'::timestamptz
                            and (select max(n.started_at) from public.search_text_versions n where n.kind = 'message' and n.id = m.id::text) <= '2026-11-15T07:01:28.123456Z'::timestamptz
                           then true
                           else (select v.body = m.body from lateral (
                  select n.body, n.project_key from public.search_text_versions n
                   where n.kind = 'message' and n.id = m.id::text and n.started_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
                   order by n.event_seq desc limit 1
                ) v) end)
                  and ($2 = '' or (select present_issue.project_key from public.issues present_issue where present_issue.key = m.issue_key) = $2) and /* access test */ (nullif((case when (select /* project access: EveryProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (select
		public.dispatch_projects_cover_all(array(select jsonb_array_elements_text((select q.viewer from q)::jsonb->'sees'))))), false)) then true else /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? ((select v.project_key from lateral (
                  select n.body, n.project_key from public.search_text_versions n
                   where n.kind = 'message' and n.id = m.id::text and n.started_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
                   order by n.event_seq desc limit 1
                ) v))), false), false) is not null) end), false) is not null)
     and (q.author_filter = '' or m.author->>'id' = q.author_filter)
     and (q.status_filter = '' or (select (case when (present_issue.updated_at <= '2026-11-15T07:01:28.123456Z'::timestamptz) then present_issue.status
                   else (select x.status from issues x where x.key = present_issue.key) end) from public.issues present_issue where present_issue.key = m.issue_key) = q.status_filter)
                 and (case when q.updated_since is null or m.created_at >= q.updated_since then true
                           when m.edited_at >= q.updated_since then (select x.edited_at from messages x where x.id = m.id) >= q.updated_since
                           else false end)
                 limit 1) as kept offset 0) entry, q
                 where case when entry.kept is null then false else (exists (select 1 from events state_event
                            where state_event.issue_key = (entry.kept->>'issue_key') and state_event.type in ('issue.created', 'issue.updated', 'issue.closed'))
                    or exists (select 1 from public.issues present_issue
                                where present_issue.key = (entry.kept->>'issue_key') and (present_issue.updated_at <= '2026-11-15T07:01:28.123456Z'::timestamptz))) end
                 limit 1) end as kept
          from texts e
      ),
      border as materialized (
        select coalesce((select t.distance from tested t where t.kept is not null offset 1000::bigint - 1 limit 1), 'infinity') as distance
      ),
      -- Every text that stands among the nearest by its exact distance is here: a copy is wrong by less than the margin.
      found as materialized (
        select t.* from (
          select * from tested
           limit (select t.place - 1 from texts t where t.distance > (select border.distance + 2 * 0.00137 from border) limit 1)
        ) t
         where t.kept is not null
      ),
      best as materialized (
        select case when count(*) = $7 then max(i.distance) else 'infinity' end as distance
          from (select min(f.distance) as distance from found f group by f.item order by 1 limit $7) i
      )
      -- The exact distance decides which items are the best and in what order, which texts are the last and which pass
      -- the floor. Between these the distance by the copy tells as much.
      select f.window_id, f.covers, f.item, f.kept,
             case when not copies.ready
                    or f.distance > best.distance + 2 * 0.00137
                   and f.distance < least(border.distance - 2 * 0.00137, copies.floor - 0.00137) then f.distance
                  else (select (x.embedding <=> $9::vector) + 0 from public.embeddings x where x.kind = 'message_block' and x.id = f.window_id) end as distance
        from found f, copies, border, best
       order by distance, f.window_id
       limit 1000
    ) w
  ),
  meaning_message_issues as materialized (
    select i.key, i.title, i.status, i.updated_at
      from (
        select present_issue.*
          from (select distinct w.kept->>'issue_key' as key from meaning_message_walk w) keys
          join public.issues present_issue on present_issue.key = keys.key
        offset 0
      ) present_issue
		cross join lateral (select (present_issue.updated_at <= '2026-11-15T07:01:28.123456Z'::timestamptz) as unchanged offset 0) i_unchanged
		cross join lateral (
			select present_issue.key, present_issue.title, present_issue.status, present_issue.updated_at where i_unchanged.unchanged
			union all
			select x.key, x.title, x.status, x.updated_at from issues x where x.key = present_issue.key and not i_unchanged.unchanged
		) i
  )
  select w.kept->>'issue_key' as issue_key, w.item as id, w.window_id, w.covers, i.title as issue_title, i.status as issue_status,
         coalesce(i.updated_at, (w.kept->>'created_at')::timestamptz) as updated_at, w.distance
    from meaning_message_walk w
    left join meaning_message_issues i on i.key = w.kept->>'issue_key'
),
meaning_message as (
  select distinct on (meaning_message_candidates.id) 'message' as kind, 'meaning' as list, issue_key, null::uuid, null::uuid, id::text, null::text,
         window_id, covers,
         issue_title, issue_status, null::text, null::text, null::text, updated_at,
         false, 1 - distance as r
    from meaning_message_candidates where 1 - distance >= $10
   order by meaning_message_candidates.id, r desc, window_id
),
nearest as not materialized (
  select json_build_object(
         'issue', (select coalesce(json_agg(n), '[]') from (select * from meaning_issue found(kind, list, issue_key, owner_artifact_id, artifact_id, id, block_id, window_id, covers, issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at, own, r)) n),
         'ask', (select coalesce(json_agg(n), '[]') from (select * from meaning_ask found(kind, list, issue_key, owner_artifact_id, artifact_id, id, block_id, window_id, covers, issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at, own, r)) n)) as held
)
select held from nearest where $9 is not null