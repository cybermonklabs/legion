-- The search coverage counts of the items that the caller may read (INFRA-10019 R4), for a request
-- caller whom dispatch_search_coverage answers no row: a project is private or is being made private, or
-- the caller is a limited member or does not see every project. Each function runs as the tables' owner,
-- so it reads the rows that the server keeps for every project, and counts an item by the project of the
-- item alone: an item counts where its project is one the viewer sees (dispatch_viewer_projects), and an
-- item of no project counts for a viewer who is not a limited member. The projects that an item's text
-- names (its target columns) do not decide whether it counts: a window counts toward the project of the
-- item that owns it. Each reads the viewer once, in an init plan, and is stable, so its counts read the
-- calling statement's one snapshot. Each answers the indexed kinds alone; the caller counts the kinds
-- that no search index holds with its own rights.

-- dispatch_search_coverage_viewer_kept counts where the kept count triggers stand: the windows from the
-- rows of embeddings that the two window indexes hold (embeddings_window_embedded_since and
-- embeddings_window_unembedded_since, read together by one bitmap), by their subject_project, and the
-- issues from search_coverage_issues, by its project_key.
create function public.dispatch_search_coverage_viewer_kept(identity text)
returns table (kind text, items bigint, current bigint, failed bigint, oldest bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  with viewer as materialized (
    select public.dispatch_viewer_projects() as projects, public.dispatch_viewer_open() as open,
           public.dispatch_viewer_open() and public.dispatch_search_sees_every_project() as every
  ), window_counts as (
    select ('{document_block,comment_block,message_block,ask_part}'::text[])[w.position] as kind,
           count(*) as items, count(*) filter (where w.current) as current,
           count(*) filter (where w.dead and not w.current) as failed,
           min(w.pending_since) filter (where not w.current and not w.dead) as waited_since
    from (
      select array_position('{document_block,comment_block,message_block,ask_part}'::text[], e.kind) as position,
             e.pending_since, e.dead,
             coalesce(e.embedding is not null and e.embedded_hash = e.content_hash and $1 <> '' and e.model = $1, false) as current
      from public.embeddings e
      where ((e.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and e.text_snapshot ~ '[^[:space:]]'
              and e.embedding is not null and e.embedded_hash = e.content_hash)
          or (e.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and e.text_snapshot ~ '[^[:space:]]'
              and (e.embedding is null or e.embedded_hash is distinct from e.content_hash)))
        and ((select every from viewer) or e.subject_project = any((select projects from viewer)::text[])
          or (e.subject_project is null and (select open from viewer)))
    ) w
    group by w.position
  ), issue_counts as (
    select 'issue'::text as kind, count(*) as items, count(*) filter (where s.current) as current,
           count(*) filter (where s.dead and not s.current) as failed,
           min(s.waited_since) filter (where not s.current and not s.dead) as waited_since
    from (
      select c.dead, c.waited_since, c.matched and $1 <> '' and c.model = $1 as current
      from public.search_coverage_issues c
      where c.has_text
        and ((select every from viewer) or c.project_key = any((select projects from viewer)::text[])
          or (c.project_key is null and (select open from viewer)))
    ) s
  )
  select counted.kind, counted.items, counted.current, counted.failed,
         floor(extract(epoch from now() - counted.waited_since))::bigint
  from (select * from window_counts union all select * from issue_counts) counted
$$;
revoke all on function public.dispatch_search_coverage_viewer_kept(text) from public;
grant execute on function public.dispatch_search_coverage_viewer_kept(text) to dispatch_app;

-- dispatch_search_coverage_viewer_upkeep counts where the search upkeep keeps the counts: the windows
-- as the head's read joins embeddings in full to embedding_queue's windows, by the queue row's project
-- or else the stored row's subject_project; and the issues from search_upkeep_issues, by the project of
-- the issue, where an issue that a mark of `sources` names takes its class from
-- search_upkeep_issue_classes and its wait from its newest text change, as the head's read does. The
-- full join is read as its two parts: each window the queue holds, with its stored row found by key,
-- and each stored window the queue does not hold, read through the two window indexes while they stand.
-- Each row answers the marks it read in delta_rows, up to one more than 100,000: past that it reads
-- none, and its caller fails the report as behind.
create function public.dispatch_search_coverage_viewer_upkeep(identity text, sources text[])
returns table (delta_rows bigint, kind text, items bigint, current bigint, failed bigint, oldest bigint)
language sql stable security definer
set search_path = pg_catalog, public, pg_temp
as $$
  with viewer as materialized (
    select public.dispatch_viewer_projects() as projects, public.dispatch_viewer_open() as open,
           public.dispatch_viewer_open() and public.dispatch_search_sees_every_project() as every
  ), mark_sample as materialized (
    select m.id, m.source, m.key, m.title, m.version_id, m.written_at
    from public.search_upkeep_marks m where m.source = any($2)
    limit 100001
  ), mark_count as materialized (
    select count(*) as n from mark_sample
  ), marks as materialized (
    select * from mark_sample where (select n from mark_count) <= 100000
  ), marked_issues as materialized (
    select distinct m.key from marks m where m.source in ('issue_text', 'issue_item') and m.key is not null
  ), mark_texts as (
    select m.key, m.id, m.written_at,
           encode(sha256(convert_to(case when m.title is not null then public.issue_embedding_text(m.title,
             case when t.mark_id is not null then t.markdown else v.markdown_text end) end, 'UTF8')), 'hex') as hash
    from marks m
    left join lateral (
      select case when a.markdown is not null then a.markdown else public.artifact_version_text(a.artifact_id, a.number) end as markdown_text
      from public.artifact_versions a where a.id = m.version_id offset 0
    ) v on true
    left join lateral (
      select k.mark_id, k.markdown from public.search_upkeep_mark_texts k where k.mark_id = m.id offset 0
    ) t on true
    where m.source = 'issue_text'
  ), text_changes as (
    select c.key, c.id, c.written_at, c.hash, lag(c.hash) over by_issue as previous,
           row_number() over by_issue = 1 as is_first
    from mark_texts c window by_issue as (partition by c.key order by c.id)
  ), newest_change as (
    select distinct on (c.key) c.key, c.written_at from text_changes c
    where c.hash is distinct from case when c.is_first then coalesce(
      (select q.content_hash from public.embedding_queue q where q.kind = 'issue' and q.id = c.key),
      (select e.embedded_hash from public.embeddings e where e.kind = 'issue' and e.id = c.key)
    ) else c.previous end
    order by c.key, c.id desc
  ), current_issues as materialized (
    select c.key, c.has_text, c.matched, c.model, c.dead,
           case when n.written_at is null then c.waited_since
             else greatest((select i.created_at from public.issues i where i.key = c.key), n.written_at)
           end as waited_since
    from public.search_upkeep_issue_classes(array(select key from marked_issues)) c
    left join newest_change n on n.key = c.key
  ), issue_items as (
    select s.key, s.matched, s.model, s.dead, s.waited_since
    from public.search_upkeep_issues s
    where s.has_text and s.key not in (select key from marked_issues)
    union all
    select c.key, c.matched, c.model, c.dead, c.waited_since from current_issues c where c.has_text
  ), issue_counts as (
    select 'issue'::text as kind, count(*) as items, count(*) filter (where r.current) as current,
           count(*) filter (where r.dead and not r.current) as failed,
           min(r.waited_since) filter (where not r.current and not r.dead) as waited_since
    from (
      select s.dead, s.waited_since, s.matched and $1 <> '' and s.model = $1 as current
      from issue_items s
      join public.issues i on i.key = s.key
      where (select every from viewer) or i.project_key = any((select projects from viewer)::text[])
        or (i.project_key is null and (select open from viewer))
    ) r
  ), queued as materialized (
    select q.kind, q.id, q.content_hash, q.dead, q.pending_since, q.project_key,
           q.text_snapshot ~ '[^[:space:]]' as has_text
    from public.embedding_queue q
    where q.kind in ('document_block', 'comment_block', 'message_block', 'ask_part')
  ), window_items as (
    select q.kind, coalesce(e.has_vector and e.embedded_hash = q.content_hash, false) as matched,
           e.model, q.dead, q.pending_since, e.pending_since as stored_since,
           coalesce(q.project_key, e.subject_project) as project
    from queued q
    left join lateral (
      select s.embedding is not null as has_vector, s.embedded_hash, s.model, s.pending_since, s.subject_project
      from public.embeddings s where s.kind = q.kind and s.id = q.id offset 0
    ) e on true
    where q.has_text
    union all
    select e.kind, e.embedding is not null and e.embedded_hash = e.content_hash as matched,
           e.model, false as dead, null::timestamptz as pending_since, e.pending_since as stored_since,
           e.subject_project as project
    from public.embeddings e
    where ((e.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and e.text_snapshot ~ '[^[:space:]]'
            and e.embedding is not null and e.embedded_hash = e.content_hash)
        or (e.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and e.text_snapshot ~ '[^[:space:]]'
            and (e.embedding is null or e.embedded_hash is distinct from e.content_hash)))
      and (e.kind, e.id) not in (select q.kind, q.id from queued q)
  ), window_counts as (
    select w.kind, count(*) as items, count(*) filter (where w.current) as current,
           count(*) filter (where w.dead and not w.current) as failed,
           min(w.waited_since) filter (where not w.current and not w.dead) as waited_since
    from (
      select i.kind, i.dead, coalesce(i.matched and $1 <> '' and i.model = $1, false) as current,
             coalesce(i.pending_since, case when i.matched then i.stored_since end) as waited_since
      from window_items i
      where (select every from viewer) or i.project = any((select projects from viewer)::text[])
        or (i.project is null and (select open from viewer))
    ) w
    group by w.kind
  )
  select (select n from mark_count), counted.kind, counted.items, counted.current, counted.failed,
         floor(extract(epoch from now() - counted.waited_since))::bigint
  from (select * from window_counts union all select * from issue_counts) counted
$$;
revoke all on function public.dispatch_search_coverage_viewer_upkeep(text, text[]) from public;
grant execute on function public.dispatch_search_coverage_viewer_upkeep(text, text[]) to dispatch_app;
