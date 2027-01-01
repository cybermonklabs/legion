text_versions as not materialized (select v.kind, v.id, v.issue_key, v.project_key, v.event_id, v.event_seq, v.started_at, v.body,
        v.spec_artifact_id, v.spec_version,
        case when v.kind = 'issue'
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
  where v.started_at <= {cut}
    and not exists (select from public.search_text_versions l
                     where l.kind = v.kind and l.id = v.id and l.event_seq > v.event_seq
                       and l.started_at <= {cut})),
status_comment_versions as materialized (
  select 'comment'::text as kind, c.id::text as id, c.issue_key, v.project_key,
         public.search_vector('', public.search_text((select coalesce(string_agg(case
    when starts_with(line.text, 'Dispatch''s parent status rule (R24): ') then case when b.key is not null and not /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (split_part(b.key, '-', 1))), false)
      then 'Dispatch changed this issue because of an issue.' else line.text end
    when b.key is not null and not /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (split_part(b.key, '-', 1))), false) then case
      when starts_with(substr(line.text, 4 + char_length(b.key)), 'moved from `') then '- an issue moved (`include_children`)'
      when starts_with(substr(line.text, 4 + char_length(b.key)), 'removed from ') then '- an issue was removed (`unlink_children`)'
      else '- an issue' end
    when starts_with(line.text, 'Dispatch ') then
      (with intro0 as materialized (select line.text),
    intro1 as materialized (
      select case when m.name is not null and not /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (split_part(m.name, '-', 1))), false)
        then overlay(i.text placing 'an issue' from key.at for char_length(m.name))
        else i.text end as text
      from intro0 i
      cross join lateral (select strpos(i.text, '''s status change of ') as at) p
      cross join lateral (select case when p.at > 0 then p.at + 20 end as at) key
      cross join lateral (select substring(substr(i.text, key.at) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)') as name) m
    ),
    intro2 as materialized (
      select case when m.name is not null and not /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (split_part(m.name, '-', 1))), false)
        then overlay(i.text placing 'an issue' from key.at for char_length(m.name))
        else i.text end as text
      from intro1 i
      cross join lateral (select strpos(i.text, ' with ') as at) p
      cross join lateral (select case when p.at > 0 then p.at + 6 end as at) key
      cross join lateral (select substring(substr(i.text, key.at) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)') as name) m
    ),
    intro3 as materialized (
      select case when m.name is not null and not /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (split_part(m.name, '-', 1))), false)
        then overlay(i.text placing 'an issue' from key.at for char_length(m.name))
        else i.text end as text
      from intro2 i
      cross join lateral (select strpos(i.text, 'Dispatch removed this issue from ') as at) p
      cross join lateral (select case when p.at > 0 then p.at + 33 end as at) key
      cross join lateral (select substring(substr(i.text, key.at) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)') as name) m
    ),
    intro4 as materialized (
      select case when m.name is not null and not /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (split_part(m.name, '-', 1))), false)
        then overlay(i.text placing 'an issue' from key.at for char_length(m.name))
        else i.text end as text
      from intro3 i
      cross join lateral (select strpos(i.text, 'reopened ') as at) p
      cross join lateral (select case when p.at > 0 then p.at + 9 end as at) key
      cross join lateral (select substring(substr(i.text, key.at) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)') as name) m
    ),
    intro5 as materialized (
      select case when m.name is not null and not /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (split_part(m.name, '-', 1))), false)
        then overlay(i.text placing 'an issue' from key.at for char_length(m.name))
        else i.text end as text
      from intro4 i
      cross join lateral (select strpos(i.text, 'because ') as at) p
      cross join lateral (select case when p.at > 0 then p.at + 8 end as at) key
      cross join lateral (select substring(substr(i.text, key.at) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)') as name) m
    ) select text from intro5)
    else line.text end, chr(10) order by line.n), v.body)
    from string_to_table(v.body, chr(10)) with ordinality line(text, n)
    cross join lateral (select case
      when starts_with(line.text, 'Dispatch''s parent status rule (R24): ') then substring(substr(line.text, 38) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)')
      when starts_with(line.text, '- ') then substring(substr(line.text, 3) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?: |$)') end as key) b))) as search
    from public.comments c
   cross join lateral (
                  select n.body, n.project_key from public.search_text_versions n
                   where n.kind = 'comment' and n.id = c.id::text and n.started_at <= {cut}
                   order by n.event_seq desc limit 1
                ) v
   where (not (coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))))
     and c.deleted_at is null and ((c.author->>'kind' = 'system' and c.author->>'id' = 'parent-status-rule') is true)
),
text_matched as materialized (
  select v.kind, v.id, ts_rank_cd(v.search, q.tsq, 32) as r
    from (select v.kind, v.id, v.search from text_versions v, q
           where (select querytree(q.tsq) from q) <> 'T' and v.match_search @@ regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery and (v.kind <> 'comment' or v.id not in (select id from status_comment_versions))
          offset 0) v, q
   where v.search @@ q.tsq
  union all
  select v.kind, v.id, ts_rank_cd(v.search, q.tsq, 32) as r
    from (select v.kind, v.id, v.search from text_versions v, q
           where (select querytree(q.tsq) from q) = 'T' and (v.kind <> 'comment' or v.id not in (select id from status_comment_versions))
          offset 0) v, q
   where v.search @@ q.tsq
  union all
  select v.kind, v.id, ts_rank_cd(v.search, q.tsq, 32) as r
    from status_comment_versions v, q where v.search @@ q.tsq
),
text_posts as materialized (
  select 'comment' as kind, c.id, c.issue_key, c.artifact_id, c.author, c.created_at, v.r
    from text_matched v join public.comments c on c.id = (case when v.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (v.id)::uuid end)
   where v.kind = 'comment' and c.deleted_at is null
  union all
  select 'ask', k.id, k.issue_key, k.artifact_id, k.author, k.created_at, v.r
    from text_matched v join (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.artifact_id) as artifact_id,
			(a.author) as author,
			(a.created_at) as created_at
		from public.asks a) k on k.id = (case when v.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (v.id)::uuid end)
   where v.kind = 'ask'
  union all
  select 'message', m.id, m.issue_key, null::uuid, m.author, m.created_at, v.r
    from text_matched v join public.messages m on m.id = (case when v.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (v.id)::uuid end)
   where v.kind = 'message' and m.deleted_at is null
),
text_issues as materialized (
  select i.key, i.project_key, i.title, i.status, i.updated_at
    from issues i
   where i.key in (select p.issue_key from text_posts p)
),
