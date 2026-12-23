
with q as (select $1::tsquery as tsq, $4::text as term, '{}'::text[] as own_keys,
                  ''::text as status_filter, ''::text as author_filter, null::timestamptz as updated_since,
                  $12::jsonb as viewer),
term_weights as (
  select quote_literal(w.lexeme)::tsquery as tq, w.idf, w.ord from unnest($9::text[], $10::float8[]) with ordinality w(lexeme, idf, ord)
),
doc_legacy as materialized (
  select coalesce((select c.cut_at is null or c.filled_at is null or c.rebuild_started_at is not null
    from search_chunk_cutover c where c.family = 'document'), true) as read
),
doc_chunk_hits as materialized (
  select c.id::uuid as artifact_id, c.buckets, c.bucket, c.digest, w.ord, w.idf, (select q.tsq from q) @> w.tq as in_q
    from term_weights w join search_chunks c on c.kind = 'document' and c.lexemes @@ w.tq
),
doc_legacy_hits as materialized (
  select d.artifact_id, d.number, d.created_at, w.ord, w.idf, (select q.tsq from q) @> w.tq as in_q
    from term_weights w join document_search d on d.search @@ w.tq
   where (select l.read from doc_legacy l)
     and not exists (select 1 from search_chunk_state s where s.kind = 'document' and s.artifact_id = d.artifact_id and s.number >= d.number)
),
doc_project as materialized (
  select a.id, a.issue_key, a.slug, a.name, a.project_key
    from artifacts a
   where ($2 = '' or a.project_key = $2) and a.kind = 'doc'
     and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
),
doc_hits_proj as materialized (
  select h.artifact_id, h.buckets, h.bucket, h.digest, h.ord, h.idf, h.in_q
    from doc_chunk_hits h join doc_project p on p.id = h.artifact_id
),
doc_state as materialized (
  select s.artifact_id, s.number, s.created_at, s.buckets, s.digests
    from search_chunk_state s
   where s.kind = 'document' and s.artifact_id in (select h.artifact_id from doc_hits_proj h)
),
doc_coord as materialized (
  select h.artifact_id, 'state'::text as src, s.number, s.created_at, sum(h.idf order by h.ord) as coord, bool_or(h.in_q) as in_q
    from doc_hits_proj h
    join doc_state s on s.artifact_id = h.artifact_id and s.buckets = h.buckets and s.digests[h.bucket + 1] = h.digest
   where not (select l.read from doc_legacy l)
      or not exists (select 1 from document_search d where d.artifact_id = s.artifact_id and d.number > s.number)
   group by h.artifact_id, s.number, s.created_at
  union all
  select l.artifact_id, 'legacy', l.number, l.created_at, sum(l.idf order by l.ord), bool_or(l.in_q)
    from doc_legacy_hits l join doc_project p on p.id = l.artifact_id
   group by l.artifact_id, l.number, l.created_at
),
doc_rows as materialized (
    select 'document'::text as kind, a.id::text as id, a.id as artifact, a.issue_key,
           case when a.issue_key is null then a.id end as owner_artifact_id,
           a.slug, a.name, p.key as project, x.created_at, x.src, x.number, x.coord
      from doc_coord x
      join doc_project a on a.id = x.artifact_id
      join projects p on p.key = a.project_key
     where x.in_q and ($2 = '' or p.key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (p.key)), false), false) is not null)
),
doc_band as materialized (
  select x.id, x.coord, x.artifact, x.src, x.number, i.title, i.status, coalesce(i.updated_at, x.created_at) as updated_at, row_number() over w as band_pos,
         coalesce(lag(x.coord) over w - x.coord < 0.0011, false) or coalesce(x.coord - lead(x.coord) over w < 0.0011, false) as tied
    from doc_rows x left join issues i on i.key = x.issue_key
   where x.coord >= coalesce((select y.coord from doc_rows y where y.coord is not null order by y.coord desc offset greatest(($3::bigint + $6::bigint) - 1, 0) limit 1),
                             '-infinity'::float8) - 0.0011
  window w as (order by x.coord desc, coalesce(i.updated_at, x.created_at) desc, x.id)
),
doc_tied as materialized (
  select b.*, sum(pg_column_size(coalesce(sv.search, case when b.src = 'legacy' then (select d.search from document_search d where d.artifact_id = b.artifact) end))) over (order by b.band_pos) as running_bytes
    from (select * from doc_band where tied order by band_pos limit 32) b
    left join artifact_versions sv on b.src = 'state' and sv.artifact_id = b.artifact and sv.number = b.number
),
doc_tie as materialized (
  select b.id, b.coord + 0.001 * ts_rank_cd(coalesce(sv.search, case when b.src = 'legacy' then (select d.search from document_search d where d.artifact_id = b.artifact) end), q.tsq, 32) as r
    from doc_tied b
    left join artifact_versions sv on b.src = 'state' and sv.artifact_id = b.artifact and sv.number = b.number, q
   where b.running_bytes <= 1048576
),
issue_own as materialized (
  select h.key, w.ord, w.idf, (select q.tsq from q) @> w.tq as in_q, h.title, h.status, h.updated_at, h.project_key
    from term_weights w join issues h on h.search @@ w.tq and ($2 = '' or h.project_key = $2)
),
issue_spec as materialized (
  select hs.issue_key as key, w.ord, w.idf, (select q.tsq from q) @> w.tq as in_q
    from term_weights w join issue_spec_search hs on hs.search @@ w.tq
   where not exists (select 1 from issue_own o where o.key = hs.issue_key and o.ord = w.ord)
),
issue_coord as materialized (
  select x.key, sum(x.idf order by x.ord) as coord, any_value(x.title) as title, any_value(x.status) as status,
         any_value(x.updated_at) as updated_at, any_value(x.project_key) as project_key, bool_or(x.no_search) as no_search
    from (select o.key, o.ord, o.idf, o.in_q, o.title, o.status, o.updated_at, o.project_key, false as no_search from issue_own o
          union all
          select s.key, s.ord, s.idf, s.in_q, h.title, h.status, h.updated_at, h.project_key, h.search is null
            from issue_spec s join issues h on h.key = s.key
           where ($2 = '' or h.project_key = $2) and not issue_search_whole(h.search)) x
   group by x.key
  having bool_or(x.in_q)
),
issue_rows as materialized (
    select 'issue'::text as kind, x.key as id, x.key as issue_key, null::uuid as owner_artifact_id,
           x.title, x.status, x.updated_at, case when x.no_search then null else x.coord end as coord
      from issue_coord x
     where ($2 = '' or x.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (x.project_key)), false), false) is not null)
),
issue_band as materialized (
  select x.id, x.coord, row_number() over w as band_pos,
         coalesce(lag(x.coord) over w - x.coord < 0.0011, false) or coalesce(x.coord - lead(x.coord) over w < 0.0011, false) as tied
    from issue_rows x
   where x.coord >= coalesce((select y.coord from issue_rows y where y.coord is not null order by y.coord desc offset greatest(($3::bigint + $6::bigint) - 1, 0) limit 1),
                             '-infinity'::float8) - 0.0011
  window w as (order by x.coord desc, x.updated_at desc, x.id)
),
issue_tied as materialized (
  select b.*, sum(pg_column_size(i.search) + coalesce(pg_column_size(s.search), 0)) over (order by b.band_pos) as running_bytes
    from (select * from issue_band where tied order by band_pos limit 32) b
    join issues i on i.key = b.id left join issue_spec_search s on s.issue_key = b.id
),
issue_tie as materialized (
  select b.id, b.coord + 0.001 * ts_rank_cd(issue_search_effective(i.search, s.search), q.tsq, 32) as r
    from issue_tied b
    join issues i on i.key = b.id left join issue_spec_search s on s.issue_key = b.id, q
   where b.running_bytes <= 1048576
),
post_hits as materialized (
  select s.kind, s.id, w.ord, w.idf, (select q.tsq from q) @> w.tq as in_q
    from term_weights w
    join search_items s on s.search @@ w.tq and s.kind in ('comment', 'ask', 'message') and ($2 = '' or s.project_key = $2)
),
post_coord as materialized (
  select h.kind, h.id, sum(h.idf order by h.ord) as coord
    from post_hits h
   group by h.kind, h.id
  having bool_or(h.in_q)
),
comment_live as materialized (
  select l.id, l.issue_key, l.artifact_id, l.anchor, l.created_at, l.deleted_at from comments l
   where l.id = any(array(select (case when pg_input_is_valid(x.id, 'uuid') then (x.id)::uuid end) from post_coord x where x.kind = 'comment'))
),
ask_live as materialized (
  select l.id, l.issue_key, l.artifact_id, l.block_artifact_id, l.block_id, l.anchor, l.created_at from asks l
   where l.id = any(array(select (case when pg_input_is_valid(x.id, 'uuid') then (x.id)::uuid end) from post_coord x where x.kind = 'ask'))
),
message_live as materialized (
  select l.id, l.issue_key, l.deleted_at from messages l
   where l.id = any(array(select (case when pg_input_is_valid(x.id, 'uuid') then (x.id)::uuid end) from post_coord x where x.kind = 'message'))
),
comment_rows as materialized (
    select 'comment'::text as kind, c.id::text as id, c.issue_key, c.artifact_id as owner_artifact_id,
           coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid) as artifact_id,
           i.title, i.status, p.key as project, a.slug, a.name, coalesce(i.updated_at, c.created_at) as updated_at, x.coord
      from post_coord x
      join comment_live c on c.id::text = x.id
      left join issues i on i.key = c.issue_key
      left join artifacts a on a.id = c.artifact_id
      left join projects p on p.key = a.project_key
     where x.kind = 'comment' and c.deleted_at is null and ($2 = '' or coalesce(i.project_key, p.key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, p.key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (coalesce(i.project_key, p.key))), false)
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
),
ask_rows as materialized (
    select 'ask'::text as kind, k.id::text as id, k.issue_key,
           case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) end as owner_artifact_id,
           coalesce(k.artifact_id, k.block_artifact_id, (case when pg_input_is_valid(k.anchor->>'artifact_id', 'uuid') then (k.anchor->>'artifact_id')::uuid end)) as artifact_id,
           case when exists (select 1 from document_blocks d where d.artifact_id = k.block_artifact_id and d.block_id = k.block_id) then k.block_id end as block_id,
           i.title, i.status, p.key as project, a.slug, a.name, coalesce(i.updated_at, k.created_at) as updated_at, x.coord
      from post_coord x
      join ask_live k on k.id::text = x.id
      left join issues i on i.key = k.issue_key
      left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
      left join projects p on p.key = a.project_key
     where x.kind = 'ask' and ($2 = '' or coalesce(i.project_key, p.key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, p.key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (coalesce(i.project_key, p.key))), false)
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
),
message_rows as materialized (
    select 'message'::text as kind, m.id::text as id, m.issue_key, null::uuid as owner_artifact_id,
           i.title, i.status, i.updated_at, x.coord
      from post_coord x
      join message_live m on m.id::text = x.id
      join issues i on i.key = m.issue_key
     where x.kind = 'message' and m.deleted_at is null and ($2 = '' or i.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (i.project_key)), false), false) is not null)
),
comment_band as materialized (
  select x.id, x.coord, row_number() over w as band_pos,
         coalesce(lag(x.coord) over w - x.coord < 0.0011, false) or coalesce(x.coord - lead(x.coord) over w < 0.0011, false) as tied
    from comment_rows x
   where x.coord >= coalesce((select y.coord from comment_rows y where y.coord is not null order by y.coord desc offset greatest(($3::bigint + $6::bigint) - 1, 0) limit 1),
                             '-infinity'::float8) - 0.0011
  window w as (order by x.coord desc, x.updated_at desc, x.id)
),
comment_tied_rows as materialized (
  select s.id, s.search from search_items s
   where s.kind = 'comment' and s.id = any(array(select b.id from comment_band b where b.tied order by b.band_pos limit 32))
),
comment_tied as materialized (
  select b.*, sum(pg_column_size(s.search)) over (order by b.band_pos) as running_bytes
    from (select * from comment_band where tied order by band_pos limit 32) b
    join comment_tied_rows s on s.id = b.id
),
comment_tie as materialized (
  select b.id, b.coord + 0.001 * ts_rank_cd(s.search, q.tsq, 32) as r
    from comment_tied b
    join comment_tied_rows s on s.id = b.id, q
   where b.running_bytes <= 1048576
),
ask_band as materialized (
  select x.id, x.coord, row_number() over w as band_pos,
         coalesce(lag(x.coord) over w - x.coord < 0.0011, false) or coalesce(x.coord - lead(x.coord) over w < 0.0011, false) as tied
    from ask_rows x
   where x.coord >= coalesce((select y.coord from ask_rows y where y.coord is not null order by y.coord desc offset greatest(($3::bigint + $6::bigint) - 1, 0) limit 1),
                             '-infinity'::float8) - 0.0011
  window w as (order by x.coord desc, x.updated_at desc, x.id)
),
ask_tied_rows as materialized (
  select s.id, s.search from search_items s
   where s.kind = 'ask' and s.id = any(array(select b.id from ask_band b where b.tied order by b.band_pos limit 32))
),
ask_tied as materialized (
  select b.*, sum(pg_column_size(s.search)) over (order by b.band_pos) as running_bytes
    from (select * from ask_band where tied order by band_pos limit 32) b
    join ask_tied_rows s on s.id = b.id
),
ask_tie as materialized (
  select b.id, b.coord + 0.001 * ts_rank_cd(s.search, q.tsq, 32) as r
    from ask_tied b
    join ask_tied_rows s on s.id = b.id, q
   where b.running_bytes <= 1048576
),
message_band as materialized (
  select x.id, x.coord, row_number() over w as band_pos,
         coalesce(lag(x.coord) over w - x.coord < 0.0011, false) or coalesce(x.coord - lead(x.coord) over w < 0.0011, false) as tied
    from message_rows x
   where x.coord >= coalesce((select y.coord from message_rows y where y.coord is not null order by y.coord desc offset greatest(($3::bigint + $6::bigint) - 1, 0) limit 1),
                             '-infinity'::float8) - 0.0011
  window w as (order by x.coord desc, x.updated_at desc, x.id)
),
message_tied_rows as materialized (
  select s.id, s.search from search_items s
   where s.kind = 'message' and s.id = any(array(select b.id from message_band b where b.tied order by b.band_pos limit 32))
),
message_tied as materialized (
  select b.*, sum(pg_column_size(s.search)) over (order by b.band_pos) as running_bytes
    from (select * from message_band where tied order by band_pos limit 32) b
    join message_tied_rows s on s.id = b.id
),
message_tie as materialized (
  select b.id, b.coord + 0.001 * ts_rank_cd(s.search, q.tsq, 32) as r
    from message_tied b
    join message_tied_rows s on s.id = b.id, q
   where b.running_bytes <= 1048576
),
kinds as (select * from (
  select 'issue' as kind, 'keyword' as list, x.issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, x.id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         x.title as issue_title, x.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, x.updated_at,
         false as own, coalesce(t.r, x.coord) as r
    from issue_rows x left join issue_tie t on t.id = x.id
  union all
  select 'document', 'keyword', x.issue_key, x.owner_artifact_id, x.artifact, x.id, null::text,
         null::text, null::text[],
         b.title, b.status, x.project, x.slug, x.name, coalesce(b.updated_at, x.created_at),
         false, coalesce(t.r, x.coord)
    from doc_rows x left join doc_band b on b.id = x.id left join doc_tie t on t.id = x.id
  union all
  select 'comment', 'keyword', x.issue_key, x.owner_artifact_id, x.artifact_id, x.id, null::text,
         null::text, null::text[],
         x.title, x.status, x.project, x.slug, x.name, x.updated_at,
         false, coalesce(t.r, x.coord)
    from comment_rows x left join comment_tie t on t.id = x.id
  union all
  select 'ask', 'keyword', x.issue_key, x.owner_artifact_id, x.artifact_id, x.id, x.block_id,
         null::text, null::text[],
         x.title, x.status, x.project, x.slug, x.name, x.updated_at,
         false, coalesce(t.r, x.coord)
    from ask_rows x left join ask_tie t on t.id = x.id
  union all
  select 'message', 'keyword', x.issue_key, null::uuid, null::uuid, x.id, null::text,
         null::text, null::text[],
         x.title, x.status, null::text, null::text, null::text, x.updated_at,
         false, coalesce(t.r, x.coord)
    from message_rows x left join message_tie t on t.id = x.id
) arms where /* visibility predicate: every kind */(((case when case arms.kind when 'document' then 'artifact' else arms.kind end = 'block' and (arms.id::text like 'lens/%') then 'lens_block' else case arms.kind when 'document' then 'artifact' else arms.kind end end) not in ('constraint', 'interaction', 'lens', 'lens_block', 'risk') or coalesce((select visible_node.visibility <> 'author' or (case when (case when visible_node.kind = 'block' and (visible_node.id like 'lens/%') then 'lens_block' else visible_node.kind end) in ('interaction') then coalesce((coalesce(visible_node.made_by->>'id', '') <> '' or coalesce(visible_node.made_by->>'owner', '') <> '' or coalesce(visible_node.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', coalesce(visible_node.made_by->>'id', ''), 'owner', visible_node.made_by->'owner', 'service', visible_node.made_by->'service') = ($11::jsonb - 'author'::text), false) else coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($11::jsonb -> 'author')->>'kind', 'id', case when ($11::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($11::jsonb -> 'author')->>'id') else ($11::jsonb -> 'author')->>'id' end), false) end)
		from graph_nodes visible_node where visible_node.kind = (case case arms.kind when 'document' then 'artifact' else arms.kind end when 'lens_block' then 'block' else case arms.kind when 'document' then 'artifact' else arms.kind end end) and visible_node.id = case case arms.kind when 'document' then 'artifact' else arms.kind end when 'artifact' then (select store_artifact.ref_key from artifacts store_artifact where store_artifact.id::text = arms.id::text) else arms.id::text end), true)))
),
ranked as (
  select *, row_number() over (partition by kind order by own desc, r desc, updated_at desc, id) as pos,
         count(*) over (partition by kind) as matches
    from kinds
),
legs as (
  select * from ranked where pos <= $7
),
fused as (
  select kind, id, bool_or(own) as own_lead, sum(1.0 / ($8 + pos)) as score
    from legs group by kind, id
),
totals as (
  select (select coalesce(sum(matches), 0) from (select max(matches) as matches from legs group by kind) each_kind) as total,
         (select count(*) from fused) as reachable,
         (select count(*) from doc_band where tied) > (select count(*) from doc_tie)
         or (select count(*) from issue_band where tied) > (select count(*) from issue_tie)
         or (select count(*) from comment_band where tied) > (select count(*) from comment_tie)
         or (select count(*) from ask_band where tied) > (select count(*) from ask_tie)
         or (select count(*) from message_band where tied) > (select count(*) from message_tie) as capped
),
page as (
  select l.*, f.score, f.own_lead
    from legs l join fused f using (kind, id)
   order by f.score desc, case when f.own_lead then l.id end, l.updated_at desc, l.id
   limit $3 offset $6
)
select p.total, p.reachable, p.kind, p.owner_kind,
       p.issue_key, p.issue_title, p.issue_status,
       p.owner_project, p.owner_slug, p.owner_artifact_id, p.owner_name,
       p.artifact_slug, p.artifact_name, p.artifact_is_primary, p.id, p.block_id, p.hit_block_id, p.score::float8,
       p.headline, p.text, p.start_sel, p.stop_sel, p.is_free,
       p.window_start, p.origin_text, p.origin_pieces,
       case when p.is_free and strpos(p.headline, p.start_sel) = 0
       and p.text ~ '[[:alnum:]][.:/][[:alnum:]]'
       and exists (select from regexp_matches((select q.tsq from q)::text, '''([^'']+)''', 'g') as lexeme(word)
                    where strpos(lower(p.text), lexeme.word[1]) > 0
                       or lexeme.word[1] like '%i'
                          and strpos(lower(p.text), left(lexeme.word[1], -1) || 'y') > 0)
            then ts_headline('english',
                             regexp_replace(p.text, '([[:alnum:]])[.:/](?=[[:alnum:]])', '\1 ', 'g'),
                             (select q.tsq from q),
                             'StartSel=' || p.start_sel || ', StopSel=' || p.stop_sel || ', ' || $5)
       end as headline_parts,
       case when p.is_free and strpos(p.headline, p.start_sel) = 0
       and p.text ~ '[[:alnum:]][.:/][[:alnum:]]'
       and exists (select from regexp_matches((select q.tsq from q)::text, '''([^'']+)''', 'g') as lexeme(word)
                    where strpos(lower(p.text), lexeme.word[1]) > 0
                       or lexeme.word[1] like '%i'
                          and strpos(lower(p.text), left(lexeme.word[1], -1) || 'y') > 0)
            then regexp_replace(p.text, '([[:alnum:]])[.:/](?=[[:alnum:]])', '\1 ', 'g')
       end as text_parts, p.capped
  from (
select t.total, t.reachable, r.kind, case when r.owner_artifact_id is null then 'issue' else 'document' end as owner_kind,
       r.issue_key, r.issue_title, r.issue_status,
       r.owner_project, r.owner_slug, r.owner_artifact_id::text as owner_artifact_id, r.owner_name,
       ar.slug as artifact_slug, ar.name as artifact_name, coalesce(ar.is_primary, false) as artifact_is_primary,
       r.id, r.block_id, hit.block_id as hit_block_id, r.score,
       ts_headline('english', src.text, q.tsq,
         'StartSel=' || sel.start_sel || ', StopSel=' || sel.stop_sel || ', ' || $5) as headline,
       src.text, sel.start_sel, sel.stop_sel, sel.is_free,
       src.window_start, origin.text as origin_text, origin.pieces as origin_pieces, t.capped,
       r.own_lead, r.updated_at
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
    select case when q.term <> '' and strpos(lower(txt.text), lower(q.term)) > 0
             then greatest(1, strpos(lower(txt.text), lower(q.term)) - 1500)
             else 1 end as window_start
  ) source_start on true
  left join lateral (
    select search_text(substr(txt.text, source_start.window_start, 4000)) as text,
           source_start.window_start
  ) src on true
  left join lateral (select r.id as id) origin_hit on true
  left join lateral (
    select txt.text as text,
           case when r.kind = 'ask' then (select (with answer as (select case when origin_ask.node_kind is null then origin_ask.answer when (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = origin_ask.id::text and t.kind = 'answer_state' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0) = 'answered' then jsonb_build_object(
			'user', (select f.to_id from (select distinct on (t.to_kind, t.to_id) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = origin_ask.id::text and t.kind = 'answered_by' and t.to_kind <> 'value'
			order by t.to_kind, t.to_id, t.seq desc) f where f.asserted limit 1 offset 0),
			'selected', coalesce(((select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = origin_ask.id::text and t.kind = 'selected' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0))::jsonb, '[]'::jsonb),
			'text', (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = origin_ask.id::text and t.kind = 'answer' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0),
			'at', (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = origin_ask.id::text and t.kind = 'answered_at' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0)) end as value),
	options as (
	  select value, ord from jsonb_array_elements(case when jsonb_typeof(origin_ask.options) = 'array' then origin_ask.options else '[]'::jsonb end) with ordinality as o(value, ord)
	), selected as (
	  select s.value, row_number() over (order by s.ord) as ord
	  from answer, jsonb_array_elements_text(case when jsonb_typeof(answer.value->'selected') = 'array' then answer.value->'selected' else '[]'::jsonb end) with ordinality as s(value, ord)
	  where s.value is not null
	), pieces as (
	  select 0 as section, 0::bigint as n, 0 as part, origin_ask.question as value
	  union all select 1, 0, 0, ' '
	  union all select 2, ord, 0, case when ord > 1 then ' ' else '' end from options
	  union all select 2, ord, 1, value->>'label' from options
	  union all select 2, ord, 2, case when value->>'label' is not null and value->>'description' is not null then ' ' else '' end from options
	  union all select 2, ord, 3, value->>'description' from options
	  union all select 3, 0, 0, ' '
	  union all select 4, 0, 0, coalesce(value->>'text', '') from answer
	  union all select 5, 0, 0, ' '
	  union all select 6, ord, 0, case when ord > 1 then ' ' else '' end from selected
	  union all select 6, ord, 1, value from selected
	)
	select array_agg(value order by section, n, part) from pieces where value is not null) from asks origin_ask where origin_ask.id = (case when r.kind = 'ask' then r.id::uuid end)) end as pieces
     where $13::boolean
       and r.kind not in ('comment', 'message')
       and strpos(src.text, '<!-- -->') > 0
       and case when r.kind <> 'ask' or $14::timestamptz is null then true
                else not exists (select a.id
	from unnest(array[origin_hit.id]::text[]) as a(id)
	left join lateral (
		select ev.payload from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = a.id::text and e.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed') and e.created_at > '-infinity'
			offset 0) ev
		where ev.created_at <= $14::timestamptz
		order by ev.id desc limit 1
	) s on true
	left join lateral (
		select ev.type, ev.payload from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = a.id::text and e.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed') and e.created_at > '-infinity'
			offset 0) ev
		where ev.created_at > $14::timestamptz
		order by ev.id limit 1
	) n on true
	left join public.asks r on n.type is null and s.payload is not null
		and r.id = (case when pg_input_is_valid(a.id, 'uuid') then a.id::uuid end)
	where case
		when s.payload is null then false
		when n.type is null then r.id is not null and ((coalesce(s.payload->>'question', ''), (select coalesce(jsonb_agg(o.value - 'id' order by o.ordinality), '[]'::jsonb)
		from jsonb_array_elements((case jsonb_typeof(s.payload->'options') when 'array' then s.payload->'options' else '[]'::jsonb end)) with ordinality o), coalesce((s.payload->>'multiple')::boolean, false), coalesce(s.payload->>'urgency', 'med')) is distinct from (r.question, (select coalesce(jsonb_agg(o.value - 'id' order by o.ordinality), '[]'::jsonb)
		from jsonb_array_elements(r.options) with ordinality o), r.multiple, r.urgency))
		when n.type = 'ask.edited' and n.payload->'previous' ? 'question' then ((coalesce(s.payload->>'question', ''), (select coalesce(jsonb_agg(o.value - 'id' order by o.ordinality), '[]'::jsonb)
		from jsonb_array_elements((case jsonb_typeof(s.payload->'options') when 'array' then s.payload->'options' else '[]'::jsonb end)) with ordinality o), coalesce((s.payload->>'multiple')::boolean, false), coalesce(s.payload->>'urgency', 'med')) is distinct from ((n.payload->'previous'->>'question'), (select coalesce(jsonb_agg(o.value - 'id' order by o.ordinality), '[]'::jsonb)
		from jsonb_array_elements((case when jsonb_typeof(n.payload->'previous'->'options') = 'array' then n.payload->'previous'->'options' else (case jsonb_typeof(s.payload->'options') when 'array' then s.payload->'options' else '[]'::jsonb end) end)) with ordinality o), coalesce((n.payload->'previous'->>'multiple')::boolean, coalesce((s.payload->>'multiple')::boolean, false)), coalesce(n.payload->'previous'->>'urgency', coalesce(s.payload->>'urgency', 'med'))))
		else ((coalesce(s.payload->>'question', ''), (select coalesce(jsonb_agg(o.value - 'id' order by o.ordinality), '[]'::jsonb)
		from jsonb_array_elements((case jsonb_typeof(s.payload->'options') when 'array' then s.payload->'options' else '[]'::jsonb end)) with ordinality o), coalesce((s.payload->>'multiple')::boolean, false), coalesce(s.payload->>'urgency', 'med')) is distinct from (coalesce(n.payload->>'question', ''), (select coalesce(jsonb_agg(o.value - 'id' order by o.ordinality), '[]'::jsonb)
		from jsonb_array_elements((case jsonb_typeof(n.payload->'options') when 'array' then n.payload->'options' else '[]'::jsonb end)) with ordinality o), coalesce((n.payload->>'multiple')::boolean, false), coalesce(n.payload->>'urgency', 'med')))
	end) end
  ) origin on true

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
     where /* visibility predicate: every kind */(coalesce((select visible_node.visibility <> 'author' or (case when (case when visible_node.kind = 'block' and (visible_node.id like 'lens/%') then 'lens_block' else visible_node.kind end) in ('interaction') then coalesce((coalesce(visible_node.made_by->>'id', '') <> '' or coalesce(visible_node.made_by->>'owner', '') <> '' or coalesce(visible_node.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', coalesce(visible_node.made_by->>'id', ''), 'owner', visible_node.made_by->'owner', 'service', visible_node.made_by->'service') = ($11::jsonb - 'author'::text), false) else coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($11::jsonb -> 'author')->>'kind', 'id', case when ($11::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($11::jsonb -> 'author')->>'id') else ($11::jsonb -> 'author')->>'id' end), false) end)
		from graph_nodes visible_node where visible_node.kind = (case case r.kind when 'document' then 'block' else r.kind || '_block' end when 'lens_block' then 'block' else case r.kind when 'document' then 'block' else r.kind || '_block' end end) and visible_node.id = case r.kind when 'document' then ar.ref_key else r.kind || '/' || r.id end || '#' || covered.block_id), true))
     order by ts_rank_cd(to_tsvector('english', search_text(coalesce(block.text, ''))), q.tsq) desc, covered.ord
     limit 1
  ) hit on true
 order by r.score desc, case when r.own_lead then r.id end, r.updated_at desc, r.id
  ) p
 -- The page's own order, carried here: the outer select joins nothing, but SQL promises the order
 -- of a subquery to no reader of it.
 order by p.score desc, case when p.own_lead then p.id end, p.updated_at desc, p.id
