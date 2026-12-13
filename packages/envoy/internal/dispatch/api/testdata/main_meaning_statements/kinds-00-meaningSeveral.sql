
with q as not materialized (select websearch_to_tsquery('english', $1) as tsq,
         $4::text as term, $12::text[] as own_keys,
         $13::text as status_filter, $14::text as author_filter, $15::timestamptz as updated_since,
         $17::jsonb as viewer),
meaning_issue_walk as materialized (
  select e.id as issue_key, e.embedding <=> $9::vector as distance
    from embeddings e
   where e.kind = 'issue' and e.embedding is not null and e.model = $11 and e.project_key = any($2::text[])
     and (e.project_key is not null and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (e.project_key)), false), false) is not null))
     and /* visibility predicate: issue */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'issue' and visible_node.id = e.id), true) and true)
     and (select q.status_filter = '' and q.author_filter = '' and q.updated_since is null from q)
   order by e.embedding <=> $9::vector
   limit $7
),
meaning_issue_walk_full as materialized (
  select case when n = $7 then true else n = (
    select count(*) from (
  select e.id as issue_key, e.embedding <=> $9::vector as distance
    from embeddings e
   where e.kind = 'issue' and e.embedding is not null and e.model = $11 and e.project_key = any($2::text[])
     and (e.project_key is not null and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (e.project_key)), false), false) is not null))
     and /* visibility predicate: issue */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'issue' and visible_node.id = e.id), true) and true)
     and (select q.status_filter = '' and q.author_filter = '' and q.updated_since is null from q)
     limit walked.n + 1
    ) exact_scope
  ) end as complete
    from (select count(*) as n from meaning_issue_walk) walked
),
meaning_issue_candidates as (
  select * from meaning_issue_walk where (select complete from meaning_issue_walk_full)
  union all
(select scored.* from (
  select e.id as issue_key, e.embedding <=> $9::vector as distance
    from embeddings e
   where e.kind = 'issue' and e.embedding is not null and e.model = $11 and e.project_key = any($2::text[])
     and (e.project_key is not null and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (e.project_key)), false), false) is not null))
     and /* visibility predicate: issue */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'issue' and visible_node.id = e.id), true) and true)
     and (select q.status_filter = '' and q.author_filter = '' and q.updated_since is null from q)
     and not (select complete from meaning_issue_walk_full)
     offset 0
  ) scored
   order by scored.distance + 0
   limit $7)
),
meaning_issue_unlabelled as materialized (
  select e.id as issue_key, e.embedding <=> $9::vector as distance
    from embeddings e
    join issues i on i.key = e.id
   where e.kind = 'issue' and e.project_key is null and e.embedding is not null and e.model = $11 and e.project_key = any($2::text[])
     and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (i.project_key)), false), false) is not null)
     and /* visibility predicate: issue */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'issue' and visible_node.id = e.id), true) and true)
     and (select q.status_filter = '' and q.author_filter = '' and q.updated_since is null from q)
     and (not (select complete from meaning_issue_walk_full) or not (select done from embeddings_project_key_backfill))
   order by (e.embedding <=> $9::vector) + 0
   limit $7
),
meaning_issue_nearest as (
  select issue_key, distance from (
    select issue_key, distance from meaning_issue_candidates
    union all
    select issue_key, distance from meaning_issue_unlabelled
  ) nearest
   order by distance
   limit $7
),
meaning_issue_filtered_walk as materialized (
  select i.key as issue_key, i.title as issue_title, i.status as issue_status, i.updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join issues i on i.key = e.id, q
   where e.kind = 'issue' and e.embedding is not null and e.model = $11 and e.project_key = any($2::text[])
     and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce((q.viewer::jsonb->>'all')::boolean, false) or (q.viewer::jsonb->'sees') ? ((case when e.id is not null then i.project_key end))), false), false) is not null)
     and /* visibility predicate: issue */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'issue' and visible_node.id = i.key), true) and true)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or i.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or i.updated_at >= q.updated_since)
     and (select not (q.status_filter = '' and q.author_filter = '' and q.updated_since is null) from q)
   order by e.embedding <=> $9::vector
   limit $7
),
meaning_issue_filtered_walk_full as materialized (
  select case when n = $7 then true else n = (
    select count(*) from (
  select i.key as issue_key, i.title as issue_title, i.status as issue_status, i.updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join issues i on i.key = e.id, q
   where e.kind = 'issue' and e.embedding is not null and e.model = $11 and e.project_key = any($2::text[])
     and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce((q.viewer::jsonb->>'all')::boolean, false) or (q.viewer::jsonb->'sees') ? ((case when e.id is not null then i.project_key end))), false), false) is not null)
     and /* visibility predicate: issue */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'issue' and visible_node.id = i.key), true) and true)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or i.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or i.updated_at >= q.updated_since)
     and (select not (q.status_filter = '' and q.author_filter = '' and q.updated_since is null) from q)
     limit walked.n + 1
    ) exact_scope
  ) end as complete
    from (select count(*) as n from meaning_issue_filtered_walk) walked
),
meaning_issue_filtered_candidates as (
  select * from meaning_issue_filtered_walk where (select complete from meaning_issue_filtered_walk_full)
  union all
(select scored.* from (
  select i.key as issue_key, i.title as issue_title, i.status as issue_status, i.updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join issues i on i.key = e.id, q
   where e.kind = 'issue' and e.embedding is not null and e.model = $11 and e.project_key = any($2::text[])
     and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce((q.viewer::jsonb->>'all')::boolean, false) or (q.viewer::jsonb->'sees') ? ((case when e.id is not null then i.project_key end))), false), false) is not null)
     and /* visibility predicate: issue */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'issue' and visible_node.id = i.key), true) and true)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or i.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or i.updated_at >= q.updated_since)
     and (select not (q.status_filter = '' and q.author_filter = '' and q.updated_since is null) from q)
     and not (select complete from meaning_issue_filtered_walk_full)
     offset 0
  ) scored
   order by scored.distance + 0
   limit $7)
),
meaning_issue as (
  select 'issue' as kind, 'meaning' as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status, null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, 1 - distance as r
    from meaning_issue_nearest
    join issues i on i.key = meaning_issue_nearest.issue_key
   where 1 - distance >= $10
     and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (i.project_key)), false), false) is not null)
  union all
  select 'issue', 'meaning', issue_key, null::uuid, null::uuid, issue_key, null::text,
         null::text, null::text[],
         issue_title, issue_status, null::text, null::text, null::text, updated_at,
         false, 1 - distance
    from meaning_issue_filtered_candidates where 1 - distance >= $10
),
meaning_ask_walk as materialized (
  select k.issue_key, k.artifact_id, k.block_artifact_id, k.anchor, k.id, case when exists (select 1 from document_blocks d where d.artifact_id = k.block_artifact_id and d.block_id = k.block_id) then k.block_id end as block_id, e.id as window_id, e.covers,
         i.title as issue_title, i.status as issue_status,
         p.key as owner_project, a.slug as owner_slug, a.name as owner_name, coalesce(i.updated_at, k.created_at) as updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join lateral (select * from asks k where k.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end) limit 1) k on true
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key, q
   where e.kind = 'ask_part' and e.embedding is not null and e.model = $11 and e.project_key = any($2::text[])
     and /* access test */ (nullif((coalesce(i.project_key, p.key) is null or /* project access: ProjectClause */ coalesce((coalesce((q.viewer::jsonb->>'all')::boolean, false) or (q.viewer::jsonb->'sees') ? ((case when e.id is not null then coalesce(i.project_key, p.key) end))), false)), false) is not null)
     and /* access test */ (nullif((e.project_key is null or /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (e.project_key)), false)), false) is not null)
     and /* visibility predicate: ask */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'ask' and visible_node.id = k.id::text), true) and true)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or k.author->>'id' = q.author_filter)
     and (q.updated_since is null or coalesce(k.edited_at, k.created_at) >= q.updated_since)
   order by e.embedding <=> $9::vector
   limit 1000
),
meaning_ask_walk_full as materialized (
  select case when n = 1000 then true else n = (
    select count(*) from (
  select k.issue_key, k.artifact_id, k.block_artifact_id, k.anchor, k.id, case when exists (select 1 from document_blocks d where d.artifact_id = k.block_artifact_id and d.block_id = k.block_id) then k.block_id end as block_id, e.id as window_id, e.covers,
         i.title as issue_title, i.status as issue_status,
         p.key as owner_project, a.slug as owner_slug, a.name as owner_name, coalesce(i.updated_at, k.created_at) as updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join lateral (select * from asks k where k.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end) limit 1) k on true
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key, q
   where e.kind = 'ask_part' and e.embedding is not null and e.model = $11 and e.project_key = any($2::text[])
     and /* access test */ (nullif((coalesce(i.project_key, p.key) is null or /* project access: ProjectClause */ coalesce((coalesce((q.viewer::jsonb->>'all')::boolean, false) or (q.viewer::jsonb->'sees') ? ((case when e.id is not null then coalesce(i.project_key, p.key) end))), false)), false) is not null)
     and /* access test */ (nullif((e.project_key is null or /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (e.project_key)), false)), false) is not null)
     and /* visibility predicate: ask */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'ask' and visible_node.id = k.id::text), true) and true)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or k.author->>'id' = q.author_filter)
     and (q.updated_since is null or coalesce(k.edited_at, k.created_at) >= q.updated_since)
     limit walked.n + 1
    ) exact_scope
  ) end as complete
    from (select count(*) as n from meaning_ask_walk) walked
),
meaning_ask_candidates as (
  select * from meaning_ask_walk where (select complete from meaning_ask_walk_full)
  union all
(select scored.* from (
  select k.issue_key, k.artifact_id, k.block_artifact_id, k.anchor, k.id, case when exists (select 1 from document_blocks d where d.artifact_id = k.block_artifact_id and d.block_id = k.block_id) then k.block_id end as block_id, e.id as window_id, e.covers,
         i.title as issue_title, i.status as issue_status,
         p.key as owner_project, a.slug as owner_slug, a.name as owner_name, coalesce(i.updated_at, k.created_at) as updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join lateral (select * from asks k where k.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end) limit 1) k on true
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key, q
   where e.kind = 'ask_part' and e.embedding is not null and e.model = $11 and e.project_key = any($2::text[])
     and /* access test */ (nullif((coalesce(i.project_key, p.key) is null or /* project access: ProjectClause */ coalesce((coalesce((q.viewer::jsonb->>'all')::boolean, false) or (q.viewer::jsonb->'sees') ? ((case when e.id is not null then coalesce(i.project_key, p.key) end))), false)), false) is not null)
     and /* access test */ (nullif((e.project_key is null or /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (e.project_key)), false)), false) is not null)
     and /* visibility predicate: ask */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'ask' and visible_node.id = k.id::text), true) and true)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or k.author->>'id' = q.author_filter)
     and (q.updated_since is null or coalesce(k.edited_at, k.created_at) >= q.updated_since)
     and not (select complete from meaning_ask_walk_full)
     offset 0
  ) scored
   order by scored.distance + 0
   limit 1000)
),
meaning_ask as (
  select distinct on (meaning_ask_candidates.id) 'ask' as kind, 'meaning' as list, issue_key, case when issue_key is null then coalesce(artifact_id, block_artifact_id) else null::uuid end,
         coalesce(artifact_id, block_artifact_id, (case when pg_input_is_valid(anchor->>'artifact_id', 'uuid') then (anchor->>'artifact_id')::uuid end)), id::text, block_id,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, 1 - distance as r
    from meaning_ask_candidates where 1 - distance >= $10
     and (owner_project is not null or issue_key is not null or /* project access: ItemOwnerClause */ coalesce(/* project access: OwnedRowClause */ coalesce((case when (coalesce((select clause_issue.project_key from issues clause_issue where clause_issue.key = issue_key),
		(select item_document.project_key from artifacts item_document where item_document.id = coalesce(artifact_id, block_artifact_id)))) is not null then /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (coalesce((select clause_issue.project_key from issues clause_issue where clause_issue.key = issue_key),
		(select item_document.project_key from artifacts item_document where item_document.id = coalesce(artifact_id, block_artifact_id))))), false)
		else /* project access: PartyClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false)
		or ((('person:' || ((select q.viewer from q)::jsonb->>'person')) = any((case when ((select item_file.session_id from artifacts item_file where item_file.id = coalesce(artifact_id, block_artifact_id))) is not null then array['session:' || ((select item_file.session_id from artifacts item_file where item_file.id = coalesce(artifact_id, block_artifact_id)))] end)::text[])
				or ('session:' || ((select q.viewer from q)::jsonb->>'session')) = any((case when ((select item_file.session_id from artifacts item_file where item_file.id = coalesce(artifact_id, block_artifact_id))) is not null then array['session:' || ((select item_file.session_id from artifacts item_file where item_file.id = coalesce(artifact_id, block_artifact_id)))] end)::text[])
				or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and (not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when ((select item_file.session_id from artifacts item_file where item_file.id = coalesce(artifact_id, block_artifact_id))) is not null then array['session:' || ((select item_file.session_id from artifacts item_file where item_file.id = coalesce(artifact_id, block_artifact_id)))] end)::text[]), 0) > 0))
				or (not coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and coalesce(cardinality((case when ((select item_file.session_id from artifacts item_file where item_file.id = coalesce(artifact_id, block_artifact_id))) is not null then array['session:' || ((select item_file.session_id from artifacts item_file where item_file.id = coalesce(artifact_id, block_artifact_id)))] end)::text[]), 0) > 0 and not exists (
					select 1 from unnest((case when ((select item_file.session_id from artifacts item_file where item_file.id = coalesce(artifact_id, block_artifact_id))) is not null then array['session:' || ((select item_file.session_id from artifacts item_file where item_file.id = coalesce(artifact_id, block_artifact_id)))] end)::text[]) party
					where party not like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when ((select item_file.session_id from artifacts item_file where item_file.id = coalesce(artifact_id, block_artifact_id))) is not null then array['session:' || ((select item_file.session_id from artifacts item_file where item_file.id = coalesce(artifact_id, block_artifact_id)))] end)::text[]) party
				where party like 'session:%' and not (/* project access: SessionClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), (select q.viewer from q)::jsonb,
			case when coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false) and /* project access: SessionContentClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), (select q.viewer from q)::jsonb)), false))
				offset 0))), false) end), false), false))
   order by meaning_ask_candidates.id, r desc, window_id
),
meaning_message_walk as materialized (
  select m.issue_key, m.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, i.updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join lateral (select * from messages m where m.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end) limit 1) m on true
    join issues i on i.key = m.issue_key, q
   where e.kind = 'message_block' and e.embedding is not null and e.model = $11 and e.project_key = any($2::text[])
     and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce((q.viewer::jsonb->>'all')::boolean, false) or (q.viewer::jsonb->'sees') ? ((case when e.id is not null then i.project_key end))), false), false) is not null)
     and /* access test */ (nullif((e.project_key is null or /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (e.project_key)), false)), false) is not null)
     and /* visibility predicate: message */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'message' and visible_node.id = m.id::text), true) and true)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or m.author->>'id' = q.author_filter)
     and (q.updated_since is null or coalesce(m.edited_at, m.created_at) >= q.updated_since)
   order by e.embedding <=> $9::vector
   limit 1000
),
meaning_message_walk_full as materialized (
  select case when n = 1000 then true else n = (
    select count(*) from (
  select m.issue_key, m.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, i.updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join lateral (select * from messages m where m.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end) limit 1) m on true
    join issues i on i.key = m.issue_key, q
   where e.kind = 'message_block' and e.embedding is not null and e.model = $11 and e.project_key = any($2::text[])
     and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce((q.viewer::jsonb->>'all')::boolean, false) or (q.viewer::jsonb->'sees') ? ((case when e.id is not null then i.project_key end))), false), false) is not null)
     and /* access test */ (nullif((e.project_key is null or /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (e.project_key)), false)), false) is not null)
     and /* visibility predicate: message */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'message' and visible_node.id = m.id::text), true) and true)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or m.author->>'id' = q.author_filter)
     and (q.updated_since is null or coalesce(m.edited_at, m.created_at) >= q.updated_since)
     limit walked.n + 1
    ) exact_scope
  ) end as complete
    from (select count(*) as n from meaning_message_walk) walked
),
meaning_message_candidates as (
  select * from meaning_message_walk where (select complete from meaning_message_walk_full)
  union all
(select scored.* from (
  select m.issue_key, m.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, i.updated_at,
         e.embedding <=> $9::vector as distance
    from embeddings e
    join lateral (select * from messages m where m.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end) limit 1) m on true
    join issues i on i.key = m.issue_key, q
   where e.kind = 'message_block' and e.embedding is not null and e.model = $11 and e.project_key = any($2::text[])
     and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce((q.viewer::jsonb->>'all')::boolean, false) or (q.viewer::jsonb->'sees') ? ((case when e.id is not null then i.project_key end))), false), false) is not null)
     and /* access test */ (nullif((e.project_key is null or /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (e.project_key)), false)), false) is not null)
     and /* visibility predicate: message */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'message' and visible_node.id = m.id::text), true) and true)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or m.author->>'id' = q.author_filter)
     and (q.updated_since is null or coalesce(m.edited_at, m.created_at) >= q.updated_since)
     and not (select complete from meaning_message_walk_full)
     offset 0
  ) scored
   order by scored.distance + 0
   limit 1000)
),
meaning_message as (
  select distinct on (meaning_message_candidates.id) 'message' as kind, 'meaning' as list, issue_key, null::uuid, null::uuid, id::text, null::text,
         window_id, covers,
         issue_title, issue_status, null::text, null::text, null::text, updated_at,
         false, 1 - distance as r
    from meaning_message_candidates where 1 - distance >= $10
   order by meaning_message_candidates.id, r desc, window_id
),
keyword_top as (
  select t.list, t.kind, t.id, t.written_at,
         -(row_number() over (partition by t.list order by t.at))::float8 as r
    from unnest($20::text[], $21::text[], $22::text[], $23::timestamptz[]) with ordinality as t(list, kind, id, written_at, at)
),
kinds as (select * from (
  select 'issue' as kind, b.list as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, b.r
    from keyword_top b join issues i on i.key = b.id, q
   where b.kind = 'issue' and not (i.key = any(q.own_keys)) and i.project_key = any($2::text[]) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (i.project_key)), false), false) is not null)
  union all
  select 'issue', 'keyword', i.key, null::uuid, null::uuid, i.key, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         true, coalesce((select b.r from keyword_top b where b.list = 'keyword' and b.kind = 'issue' and b.id = i.key), 0)
    from q, unnest(q.own_keys) as named(key), issues i
   where i.key = named.key and i.project_key = any($2::text[]) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (i.project_key)), false), false) is not null)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or i.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or i.updated_at >= q.updated_since)
  union all

  select 'document' as kind, b.list, a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, b.written_at),
         false, b.r
    from keyword_top b
    join artifacts a on a.id = (case when pg_input_is_valid(b.id, 'uuid') then (b.id)::uuid end)
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key
   where b.kind = 'document' and a.kind = 'doc'
     and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
     and a.project_key = any($2::text[]) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (a.project_key)), false), false) is not null)
  union all
  select 'comment' as kind, b.list, c.issue_key, c.artifact_id, coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid), c.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, b.r
    from keyword_top b
    join comments c on c.id = (case when pg_input_is_valid(b.id, 'uuid') then (b.id)::uuid end)
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key
   where b.kind = 'comment' and c.deleted_at is null and coalesce(i.project_key, p.key) = any($2::text[]) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, p.key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (coalesce(i.project_key, p.key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false)
		or ((('person:' || ((select q.viewer from q)::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ((select q.viewer from q)::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and (not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0 and not exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party not like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%' and not (/* project access: SessionClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), (select q.viewer from q)::jsonb,
			case when coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false) and /* project access: SessionContentClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), (select q.viewer from q)::jsonb)), false))
				offset 0))), false) end), false), false) is not null)
  union all
  select 'ask' as kind, b.list, k.issue_key, case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) else null::uuid end,
         coalesce(k.artifact_id, k.block_artifact_id, (case when pg_input_is_valid(k.anchor->>'artifact_id', 'uuid') then (k.anchor->>'artifact_id')::uuid end)), k.id::text, case when exists (select 1 from document_blocks d where d.artifact_id = k.block_artifact_id and d.block_id = k.block_id) then k.block_id end,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name, coalesce(i.updated_at, k.created_at),
         false, b.r
    from keyword_top b
    join asks k on k.id = (case when pg_input_is_valid(b.id, 'uuid') then (b.id)::uuid end)
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key
   where b.kind = 'ask' and coalesce(i.project_key, p.key) = any($2::text[]) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, p.key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (coalesce(i.project_key, p.key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false)
		or ((('person:' || ((select q.viewer from q)::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ((select q.viewer from q)::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and (not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0 and not exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party not like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%' and not (/* project access: SessionClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), (select q.viewer from q)::jsonb,
			case when coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false) and /* project access: SessionContentClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), (select q.viewer from q)::jsonb)), false))
				offset 0))), false) end), false), false) is not null)
  union all
  select 'message' as kind, b.list, m.issue_key, null::uuid, null::uuid, m.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         false, b.r
    from keyword_top b
    join messages m on m.id = (case when pg_input_is_valid(b.id, 'uuid') then (b.id)::uuid end)
    join issues i on i.key = m.issue_key
   where b.kind = 'message' and m.deleted_at is null and i.project_key = any($2::text[]) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (i.project_key)), false), false) is not null)
  union all select * from meaning_issue
  union all select * from meaning_ask
  union all select * from meaning_message
) arms where /* visibility predicate: every kind */(coalesce((select visible_node.visibility <> 'author' or (case when (case when visible_node.kind = 'block' and (visible_node.id like 'lens/%') then 'lens_block' else visible_node.kind end) in ('interaction') then coalesce((coalesce(visible_node.made_by->>'id', '') <> '' or coalesce(visible_node.made_by->>'owner', '') <> '' or coalesce(visible_node.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', coalesce(visible_node.made_by->>'id', ''), 'owner', visible_node.made_by->'owner', 'service', visible_node.made_by->'service') = ($16::jsonb - 'author'::text), false) else coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false) end)
		from graph_nodes visible_node where visible_node.kind = (case case arms.kind when 'document' then 'artifact' else arms.kind end when 'lens_block' then 'block' else case arms.kind when 'document' then 'artifact' else arms.kind end end) and visible_node.id = case case arms.kind when 'document' then 'artifact' else arms.kind end when 'artifact' then (select store_artifact.ref_key from artifacts store_artifact where store_artifact.id::text = arms.id::text) else arms.id::text end), true))
),
ranked as (
  select *, row_number() over (partition by kind, list order by own desc, r desc, updated_at desc, id) as pos
    from kinds k
   where k.list <> 'meaning' or $19 = ''
      or exists (select from search_items s
                  where s.kind = k.kind and s.id = k.id
                    and s.search @@ $19::tsquery)
),
ranked_legs as (
  select * from ranked where pos <= $7
),
own_window_document_fit as (
  with recursive walk(pos, reach) as (
    select l.pos, n.windows
      from ranked_legs l
    join artifacts ar on ar.id = l.artifact_id
      cross join lateral (
        select count(*) as windows
          from (select from embeddings c
                 where c.kind = 'document_block' and split_part(c.id, '#', 1) = l.id
                   and not exists (
           select from unnest(c.covers) covered(block_id)
            where (/* visibility predicate: every kind */(coalesce((select visible_node.visibility <> 'author' or (case when (case when visible_node.kind = 'block' and (visible_node.id like 'lens/%') then 'lens_block' else visible_node.kind end) in ('interaction') then coalesce((coalesce(visible_node.made_by->>'id', '') <> '' or coalesce(visible_node.made_by->>'owner', '') <> '' or coalesce(visible_node.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', coalesce(visible_node.made_by->>'id', ''), 'owner', visible_node.made_by->'owner', 'service', visible_node.made_by->'service') = ($16::jsonb - 'author'::text), false) else coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false) end)
		from graph_nodes visible_node where visible_node.kind = (case 'block' when 'lens_block' then 'block' else 'block' end) and visible_node.id = ar.ref_key || '#' || covered.block_id), true))) is not true
         )
                 limit 251) c
      ) n
     where l.kind = 'document' and l.list = 'keyword' and l.pos = 1
    union all
    select l.pos, w.reach + n.windows
      from walk w
      join ranked_legs l on l.kind = 'document' and l.list = 'keyword' and l.pos = w.pos + 1
    join artifacts ar on ar.id = l.artifact_id
      cross join lateral (
        select count(*) as windows
          from (select from embeddings c
                 where c.kind = 'document_block' and split_part(c.id, '#', 1) = l.id
                   and not exists (
           select from unnest(c.covers) covered(block_id)
            where (/* visibility predicate: every kind */(coalesce((select visible_node.visibility <> 'author' or (case when (case when visible_node.kind = 'block' and (visible_node.id like 'lens/%') then 'lens_block' else visible_node.kind end) in ('interaction') then coalesce((coalesce(visible_node.made_by->>'id', '') <> '' or coalesce(visible_node.made_by->>'owner', '') <> '' or coalesce(visible_node.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', coalesce(visible_node.made_by->>'id', ''), 'owner', visible_node.made_by->'owner', 'service', visible_node.made_by->'service') = ($16::jsonb - 'author'::text), false) else coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false) end)
		from graph_nodes visible_node where visible_node.kind = (case 'block' when 'lens_block' then 'block' else 'block' end) and visible_node.id = ar.ref_key || '#' || covered.block_id), true))) is not true
         )
                 limit 251 - w.reach) c
      ) n
     where w.reach <= 250
  )
  select l.*
    from walk w
    join ranked_legs l on l.kind = 'document' and l.list = 'keyword' and l.pos = w.pos
   where w.reach <= 250
),
own_window_document as (
  select l.kind, 'meaning' as list, l.issue_key, l.owner_artifact_id, l.artifact_id, l.id, l.block_id,
         w.window_id, w.covers,
         l.issue_title, l.issue_status, l.owner_project, l.owner_slug, l.owner_name, l.updated_at,
         false as own, w.r,
         row_number() over (order by w.r desc, l.updated_at desc, l.id) as pos
    from own_window_document_fit l
    join artifacts ar on ar.id = l.artifact_id
    cross join lateral (
      select e.id as window_id, e.covers, 1 - (e.embedding <=> $9::vector) as r
        from embeddings e
       where e.kind = 'document_block' and split_part(e.id, '#', 1) = l.id
         and e.model = $11
         and not exists (
           select from unnest(e.covers) covered(block_id)
            where (/* visibility predicate: every kind */(coalesce((select visible_node.visibility <> 'author' or (case when (case when visible_node.kind = 'block' and (visible_node.id like 'lens/%') then 'lens_block' else visible_node.kind end) in ('interaction') then coalesce((coalesce(visible_node.made_by->>'id', '') <> '' or coalesce(visible_node.made_by->>'owner', '') <> '' or coalesce(visible_node.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', coalesce(visible_node.made_by->>'id', ''), 'owner', visible_node.made_by->'owner', 'service', visible_node.made_by->'service') = ($16::jsonb - 'author'::text), false) else coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false) end)
		from graph_nodes visible_node where visible_node.kind = (case 'block' when 'lens_block' then 'block' else 'block' end) and visible_node.id = ar.ref_key || '#' || covered.block_id), true))) is not true
         )
       order by r desc nulls last, window_id
       limit 1
    ) w
   where w.r >= $10
),
own_window_comment_fit as (
  with recursive walk(pos, reach) as (
    select l.pos, n.windows
      from ranked_legs l
      cross join lateral (
        select count(*) as windows
          from (select from embeddings c
                 where c.kind = 'comment_block' and split_part(c.id, '#', 1) = 'comment/' || l.id
                   and not exists (
           select from unnest(c.covers) covered(block_id)
            where (/* visibility predicate: every kind */(coalesce((select visible_node.visibility <> 'author' or (case when (case when visible_node.kind = 'block' and (visible_node.id like 'lens/%') then 'lens_block' else visible_node.kind end) in ('interaction') then coalesce((coalesce(visible_node.made_by->>'id', '') <> '' or coalesce(visible_node.made_by->>'owner', '') <> '' or coalesce(visible_node.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', coalesce(visible_node.made_by->>'id', ''), 'owner', visible_node.made_by->'owner', 'service', visible_node.made_by->'service') = ($16::jsonb - 'author'::text), false) else coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false) end)
		from graph_nodes visible_node where visible_node.kind = (case 'comment_block' when 'lens_block' then 'block' else 'comment_block' end) and visible_node.id = 'comment/' || l.id || '#' || covered.block_id), true))) is not true
         )
                 limit 51) c
      ) n
     where l.kind = 'comment' and l.list = 'keyword' and l.pos = 1
    union all
    select l.pos, w.reach + n.windows
      from walk w
      join ranked_legs l on l.kind = 'comment' and l.list = 'keyword' and l.pos = w.pos + 1
      cross join lateral (
        select count(*) as windows
          from (select from embeddings c
                 where c.kind = 'comment_block' and split_part(c.id, '#', 1) = 'comment/' || l.id
                   and not exists (
           select from unnest(c.covers) covered(block_id)
            where (/* visibility predicate: every kind */(coalesce((select visible_node.visibility <> 'author' or (case when (case when visible_node.kind = 'block' and (visible_node.id like 'lens/%') then 'lens_block' else visible_node.kind end) in ('interaction') then coalesce((coalesce(visible_node.made_by->>'id', '') <> '' or coalesce(visible_node.made_by->>'owner', '') <> '' or coalesce(visible_node.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', coalesce(visible_node.made_by->>'id', ''), 'owner', visible_node.made_by->'owner', 'service', visible_node.made_by->'service') = ($16::jsonb - 'author'::text), false) else coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false) end)
		from graph_nodes visible_node where visible_node.kind = (case 'comment_block' when 'lens_block' then 'block' else 'comment_block' end) and visible_node.id = 'comment/' || l.id || '#' || covered.block_id), true))) is not true
         )
                 limit 51 - w.reach) c
      ) n
     where w.reach <= 50
  )
  select l.*
    from walk w
    join ranked_legs l on l.kind = 'comment' and l.list = 'keyword' and l.pos = w.pos
   where w.reach <= 50
),
own_window_comment as (
  select l.kind, 'meaning' as list, l.issue_key, l.owner_artifact_id, l.artifact_id, l.id, l.block_id,
         w.window_id, w.covers,
         l.issue_title, l.issue_status, l.owner_project, l.owner_slug, l.owner_name, l.updated_at,
         false as own, w.r,
         row_number() over (order by w.r desc, l.updated_at desc, l.id) as pos
    from own_window_comment_fit l
    cross join lateral (
      select e.id as window_id, e.covers, 1 - (e.embedding <=> $9::vector) as r
        from embeddings e
       where e.kind = 'comment_block' and split_part(e.id, '#', 1) = 'comment/' || l.id
         and e.model = $11
         and not exists (
           select from unnest(e.covers) covered(block_id)
            where (/* visibility predicate: every kind */(coalesce((select visible_node.visibility <> 'author' or (case when (case when visible_node.kind = 'block' and (visible_node.id like 'lens/%') then 'lens_block' else visible_node.kind end) in ('interaction') then coalesce((coalesce(visible_node.made_by->>'id', '') <> '' or coalesce(visible_node.made_by->>'owner', '') <> '' or coalesce(visible_node.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', coalesce(visible_node.made_by->>'id', ''), 'owner', visible_node.made_by->'owner', 'service', visible_node.made_by->'service') = ($16::jsonb - 'author'::text), false) else coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false) end)
		from graph_nodes visible_node where visible_node.kind = (case 'comment_block' when 'lens_block' then 'block' else 'comment_block' end) and visible_node.id = 'comment/' || l.id || '#' || covered.block_id), true))) is not true
         )
       order by r desc nulls last, window_id
       limit 1
    ) w
   where w.r >= $10
),
legs as (
  select * from ranked_legs
  union all select * from own_window_document
  union all select * from own_window_comment
),
fused_lists as (
  select kind, id, bool_or(own) as own_lead,
         case when bool_or(own)
              then 1 + 1.0 / (1 + coalesce(array_position((select own_keys from q), id), cardinality((select own_keys from q))))
              else sum(1.0 / ($8 + place)) end as score
    from (select kind, id, list, own,
                 row_number() over (partition by list order by r desc, updated_at desc, kind, id) as place
            from (select kind, id, list, bool_or(own) as own, max(r) as r, max(updated_at) as updated_at
                    from legs group by kind, id, list) per_list) placed
   group by kind, id
),
documents_best as (
  select l.issue_key, max(d.score) as score
    from fused_lists d
    join (select distinct id, issue_key from legs where kind = 'document') l on l.id = d.id
   where d.kind = 'document'
   group by l.issue_key
),
fused as (
  select f.kind, f.id, f.own_lead,
         case when f.kind = 'issue'
              then greatest(f.score, coalesce(b.score + 1e-09, 0))
              else f.score end as score
    from fused_lists f
    left join documents_best b on f.kind = 'issue' and b.issue_key = f.id
),
legs_unique as (
  select distinct on (kind, id) kind, issue_key, owner_artifact_id, artifact_id, id, block_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at
    from legs
   order by kind, id, (window_id is null), r desc
),
counted as (select (select count(*) from (select 1 from search_items s
   where (numnode(plainto_tsquery('english', $18)) > 0 and s.search @@ replace(plainto_tsquery('english', $18)::text, ' & ', ' | ')::tsquery
          or numnode(plainto_tsquery('english', $18)) = 0 and $19 <> '' and s.search @@ $19::tsquery)
     and (case s.kind
	  when 'issue' then exists (select from issues i where i.key = s.id and i.project_key = any($2::text[]) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($17::jsonb->>'all')::boolean, false) or ($17::jsonb->'sees') ? (i.project_key)), false), false) is not null) offset 0)
	  when 'document' then exists (select from artifacts a
	    join projects p on p.key = a.project_key
	    join document_search d on d.artifact_id = a.id
	    join artifact_versions v on v.artifact_id = a.id and v.number = d.number
	    where a.id = (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) and a.kind = 'doc'
	      and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
	      and a.project_key = any($2::text[]) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($17::jsonb->>'all')::boolean, false) or ($17::jsonb->'sees') ? (a.project_key)), false), false) is not null) offset 0)
	  when 'comment' then exists (select from comments c
	    left join issues i on i.key = c.issue_key
	    left join artifacts a on a.id = c.artifact_id
	    where c.id = (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) and c.deleted_at is null and coalesce(i.project_key, a.project_key) = any($2::text[]) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($17::jsonb->>'all')::boolean, false) or ($17::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($17::jsonb->>'all')::boolean, false)
		or ((('person:' || ($17::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($17::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($17::jsonb->>'open')::boolean, false) and (not coalesce(($17::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($17::jsonb->>'open')::boolean, false) and coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0 and not exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party not like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%' and not (/* project access: SessionClause */ coalesce((coalesce(($17::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $17::jsonb->>'session'
		or (coalesce(($17::jsonb->>'open')::boolean, false) and not coalesce(($17::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $17::jsonb,
			case when coalesce(($17::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false) and /* project access: SessionContentClause */ coalesce((coalesce(($17::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $17::jsonb->>'session'
		or (coalesce(($17::jsonb->>'open')::boolean, false) and not coalesce(($17::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $17::jsonb)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  when 'ask' then exists (select from asks k
	    left join issues i on i.key = k.issue_key
	    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
	    where k.id = (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) and coalesce(i.project_key, a.project_key) = any($2::text[]) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($17::jsonb->>'all')::boolean, false) or ($17::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($17::jsonb->>'all')::boolean, false)
		or ((('person:' || ($17::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($17::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($17::jsonb->>'open')::boolean, false) and (not coalesce(($17::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($17::jsonb->>'open')::boolean, false) and coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0 and not exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party not like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%' and not (/* project access: SessionClause */ coalesce((coalesce(($17::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $17::jsonb->>'session'
		or (coalesce(($17::jsonb->>'open')::boolean, false) and not coalesce(($17::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $17::jsonb,
			case when coalesce(($17::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false) and /* project access: SessionContentClause */ coalesce((coalesce(($17::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $17::jsonb->>'session'
		or (coalesce(($17::jsonb->>'open')::boolean, false) and not coalesce(($17::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $17::jsonb)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  when 'message' then exists (select from messages m join issues i on i.key = m.issue_key
	    where m.id = (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) and m.deleted_at is null and i.project_key = any($2::text[]) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($17::jsonb->>'all')::boolean, false) or ($17::jsonb->'sees') ? (i.project_key)), false), false) is not null) offset 0)
	  else false end)
     and ($13 = '' or exists (select from issues i where i.key = s.issue_key and i.status = $13))
     and ($14 = '' or s.author->>'id' = $14)
     and ($15::timestamptz is null or case when s.kind = 'issue' then (select i.updated_at from issues i where i.key = s.id) else s.written_at end >= $15)
     and ($19 = '' or s.search @@ $19::tsquery)
     and /* visibility predicate: every kind */(coalesce((select visible_node.visibility <> 'author' or (case when (case when visible_node.kind = 'block' and (visible_node.id like 'lens/%') then 'lens_block' else visible_node.kind end) in ('interaction') then coalesce((coalesce(visible_node.made_by->>'id', '') <> '' or coalesce(visible_node.made_by->>'owner', '') <> '' or coalesce(visible_node.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', coalesce(visible_node.made_by->>'id', ''), 'owner', visible_node.made_by->'owner', 'service', visible_node.made_by->'service') = ($16::jsonb - 'author'::text), false) else coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false) end)
		from graph_nodes visible_node where visible_node.kind = (case s.node_kind when 'lens_block' then 'block' else s.node_kind end) and visible_node.id = s.node_id), true))
     and (s.kind <> 'comment' or (select post.id from comments post
            where post.id = (case when s.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (s.id)::uuid end) and post.deleted_at is null) is not null)
     and (s.kind <> 'message' or (select post.id from messages post
            where post.id = (case when s.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (s.id)::uuid end) and post.deleted_at is null) is not null)
   limit 1001) matched) as matched),
totals as (
  select least((select matched from counted), 1000) + (select count(*) from fused f
    where not exists (select from search_items s where s.kind = f.kind and s.id = f.id and (numnode(plainto_tsquery('english', $18)) > 0 and s.search @@ replace(plainto_tsquery('english', $18)::text, ' & ', ' | ')::tsquery
          or numnode(plainto_tsquery('english', $18)) = 0 and $19 <> '' and s.search @@ $19::tsquery) and ($19 = '' or s.search @@ $19::tsquery))) as total,
         (select count(*) from fused) as reachable,
         (select matched from counted) > 1000 as capped
),
page as (
  select l.*, f.score, f.own_lead
    from legs_unique l join fused f using (kind, id)
   order by f.score desc, case when f.own_lead then l.id end, l.updated_at desc, l.id
   limit $3 offset $6
)
select t.total, t.reachable, r.kind, case when r.owner_artifact_id is null then 'issue' else 'document' end,
       r.issue_key, r.issue_title, r.issue_status,
       r.owner_project, r.owner_slug, r.owner_artifact_id::text, r.owner_name,
       ar.slug, ar.name, coalesce(ar.is_primary, false), r.id, r.block_id, hit.block_id, r.score::float8,
       ts_headline('english', src.text, q.tsq,
         'StartSel=' || sel.start_sel || ', StopSel=' || sel.stop_sel || ', ' || $5) as headline,
       src.text, sel.start_sel, sel.stop_sel, sel.is_free, t.capped
  from totals t cross join q
  left join (page r left join artifacts ar on ar.id = r.artifact_id) on true
  -- Mirrors the kind arms in kinds above (issue/document/comment/ask/message -> table and text
  -- column); the two must stay in sync. issue reuses r.issue_title, already carried from the
  -- same issues row by kinds, rather than re-reading it. ask reads the text its search vector is
  -- built from (asks_search: the question, then ask_search_suffix's option labels and
  -- descriptions, answer text and selected labels), so its snippet shows what the query matched,
  -- with the answer read from the ask's node (askSearchTextOf, which says why the vector is the
  -- row's).
  left join lateral (
    select case r.kind
      when 'issue' then r.issue_title
      when 'document' then (select v.markdown from artifact_versions v where v.artifact_id = r.artifact_id order by v.number desc limit 1) -- re-resolves the latest version kinds already found once; accepted, bounded by the page size
      when 'comment' then (select c.body from comments c where c.id = r.id::uuid)
      when 'ask' then (select k.question || ' ' || ask_search_suffix(k.options, case when k.node_kind is null then k.answer when (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = k.id::text and t.kind = 'answer_state' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0) = 'answered' then jsonb_build_object(
			'user', (select f.to_id from (select distinct on (t.to_kind, t.to_id) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = k.id::text and t.kind = 'answered_by' and t.to_kind <> 'value'
			order by t.to_kind, t.to_id, t.seq desc) f where f.asserted limit 1 offset 0),
			'selected', coalesce(((select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = k.id::text and t.kind = 'selected' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0))::jsonb, '[]'::jsonb),
			'text', (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = k.id::text and t.kind = 'answer' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0),
			'at', (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = k.id::text and t.kind = 'answered_at' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0)) end) from asks k where k.id = r.id::uuid)
      when 'message' then (select m.body from messages m where m.id = r.id::uuid)
    end as text
  ) txt on true
  -- The window of the text the headline is cut from: the 4000 characters from 1500 before the
  -- query's first term, or the text's head. It is selected beside the headline as well, so the
  -- scan has the very text ts_headline read and can set the headline back into it
  -- (pmdoc.SearchSnippet).
  left join lateral (
    select search_text(case when q.term <> '' and strpos(lower(txt.text), lower(q.term)) > 0
             then substr(txt.text, greatest(1, strpos(lower(txt.text), lower(q.term)) - 1500), 4000)
             else left(txt.text, 4000) end) as text
  ) src on true
  -- The pair of private-use characters the headline is cut and read with (searchHeadlineSelectSQL).
  left join lateral (
    select p.start_sel, p.stop_sel,
           coalesce(strpos(src.text, p.start_sel) = 0 and strpos(src.text, p.stop_sel) = 0, false) as is_free
      from (values (1, U&'\E000', U&'\E001'), (2, U&'\E002', U&'\E003'), (3, U&'\E004', U&'\E005'),
                   (4, U&'\E006', U&'\E007'), (5, U&'\E008', U&'\E009'), (6, U&'\E00A', U&'\E00B'),
                   (7, U&'\E00C', U&'\E00D'), (8, U&'\E00E', U&'\E00F')) as p(ord, start_sel, stop_sel)
     order by is_free desc, p.ord
     limit 1
  ) sel on true
  -- The block of r.covers that matched, if the row carries a window. Each covered block's own
  -- text comes from the table its indexer writes it to: a document's, a comment's and an ask's
  -- block texts are kept per version or revision, the latest being the current text. A message
  -- records no revisions, so it keeps no text table (refs/item_blocks.go's table map) and its
  -- block is ranked on the excerpt its row holds, the block's head as refs.BlockExcerpt cuts it,
  -- which an edit of the message rewrites with the block it changed.
  left join lateral (
    select covered.block_id
      from unnest(r.covers) with ordinality as covered(block_id, ord)
      cross join lateral (
        select case r.kind
          when 'document' then (select x.text from document_block_texts x
                                 where x.artifact_id = r.artifact_id and x.block_id = covered.block_id
                                 order by x.version desc limit 1)
          when 'comment' then (select x.text from comment_block_texts x
                                 where x.comment_id = r.id::uuid and x.block_id = covered.block_id
                                 order by x.revision desc limit 1)
          when 'ask' then (select x.text from ask_block_texts x
                                 where x.ask_id = r.id::uuid and x.block_id = covered.block_id
                                 order by x.revision desc limit 1)
          when 'message' then (select x.excerpt from message_blocks x
                                 where x.message_id = r.id::uuid and x.block_id = covered.block_id)
        end as text
      ) block
     where /* visibility predicate: every kind */(coalesce((select visible_node.visibility <> 'author' or (case when (case when visible_node.kind = 'block' and (visible_node.id like 'lens/%') then 'lens_block' else visible_node.kind end) in ('interaction') then coalesce((coalesce(visible_node.made_by->>'id', '') <> '' or coalesce(visible_node.made_by->>'owner', '') <> '' or coalesce(visible_node.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', coalesce(visible_node.made_by->>'id', ''), 'owner', visible_node.made_by->'owner', 'service', visible_node.made_by->'service') = ($16::jsonb - 'author'::text), false) else coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false) end)
		from graph_nodes visible_node where visible_node.kind = (case case r.kind when 'document' then 'block' else r.kind || '_block' end when 'lens_block' then 'block' else case r.kind when 'document' then 'block' else r.kind || '_block' end end) and visible_node.id = case r.kind when 'document' then ar.ref_key else r.kind || '/' || r.id end || '#' || covered.block_id), true))
     order by ts_rank_cd(to_tsvector('english', search_text(coalesce(block.text, ''))), q.tsq) desc, covered.ord
     limit 1
  ) hit on true
 order by r.score desc, case when r.own_lead then r.id end, r.updated_at desc, r.id
