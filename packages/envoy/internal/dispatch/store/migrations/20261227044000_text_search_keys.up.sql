create function public.dispatch_ask_search_keys(condition tsquery, project text, most integer) returns table (id uuid, rank real)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set enable_seqscan = off
as $$
  select t.id, case when most is not null then ts_rank_cd(t.search, condition, 32) end as rank
    from public.asks t
   where t.search @@ condition
     and (project is null or t.project_key = project or (t.project_key is null and t.owner is null))
     and ((("t"."project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."project_key" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("t"."reader_person" is null or ('person:' || "t"."reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))))
   order by rank desc
   limit most
$$;
revoke all on function public.dispatch_ask_search_keys(tsquery, text, integer) from public;
grant execute on function public.dispatch_ask_search_keys(tsquery, text, integer) to dispatch_app;
create function public.dispatch_comment_search_keys(condition tsquery, project text, most integer) returns table (id uuid, rank real)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set enable_seqscan = off
as $$
  select t.id, case when most is not null then ts_rank_cd(t.search, condition, 32) end as rank
    from public.comments t
   where t.search @@ condition
     and (project is null or t.project_key = project or ((t.project_key is null and t.owner is null) or t.target_project_keys is null))
     and ((("t"."project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."project_key" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("t"."reader_person" is null or ('person:' || "t"."reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))))
     and not (((t.author->>'kind' = 'system' and t.author->>'id' = 'parent-status-rule') is true)
       and not (select public.dispatch_search_sees_every_project()))
   order by rank desc
   limit most
$$;
revoke all on function public.dispatch_comment_search_keys(tsquery, text, integer) from public;
grant execute on function public.dispatch_comment_search_keys(tsquery, text, integer) to dispatch_app;
create function public.dispatch_document_search_keys(condition tsquery, project text, most integer) returns table (artifact_id uuid, rank real)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set enable_seqscan = off
as $$
  select t.artifact_id, case when most is not null then ts_rank_cd(t.search, condition, 32) end as rank
    from public.document_search t
   where t.search @@ condition
     and (project is null or t.project_key = project or (t.project_key is null and t.owner is null))
     and (("t"."project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."project_key" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))))
   order by rank desc
   limit most
$$;
revoke all on function public.dispatch_document_search_keys(tsquery, text, integer) from public;
grant execute on function public.dispatch_document_search_keys(tsquery, text, integer) to dispatch_app;
create function public.dispatch_issue_search_keys(condition tsquery, project text, most integer) returns table (key text, rank real)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set enable_seqscan = off
as $$
  select t.key, case when most is not null then ts_rank_cd(t.search, condition, 32) end as rank
    from public.issues t
   where t.search @@ condition
     and (project is null or t.project_key = project or (t.project_key is null))
     and (("t"."project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."project_key" is null and ((select public.dispatch_viewer_open())))))
   order by rank desc
   limit most
$$;
revoke all on function public.dispatch_issue_search_keys(tsquery, text, integer) from public;
grant execute on function public.dispatch_issue_search_keys(tsquery, text, integer) to dispatch_app;
create function public.dispatch_message_search_keys(condition tsquery, project text, most integer) returns table (id uuid, rank real)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set enable_seqscan = off
as $$
  select t.id, case when most is not null then ts_rank_cd(t.search, condition, 32) end as rank
    from public.messages t
   where t.search @@ condition
     and (project is null or t.project_key = project or ((t.project_key is null and t.owner is null) or t.target_project_keys is null))
     and ((("t"."project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."project_key" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("t"."reader_person" is null or ('person:' || "t"."reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))))
   order by rank desc
   limit most
$$;
revoke all on function public.dispatch_message_search_keys(tsquery, text, integer) from public;
grant execute on function public.dispatch_message_search_keys(tsquery, text, integer) to dispatch_app;
create function public.dispatch_text_version_search_keys(condition tsquery, project text, most integer) returns table (kind text, id text, event_seq integer, rank real)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set enable_seqscan = off
as $$
  select t.kind, t.id, t.event_seq, case when most is not null then ts_rank_cd(t.search, condition, 32) end as rank
    from public.search_text_versions t
   where t.search @@ condition
     and (project is null or t.project_key = project or (t.project_key is null))
     and (("t"."project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."project_key" is null and ((select public.dispatch_viewer_open())))))
   order by rank desc
   limit most
$$;
revoke all on function public.dispatch_text_version_search_keys(tsquery, text, integer) from public;
grant execute on function public.dispatch_text_version_search_keys(tsquery, text, integer) to dispatch_app;
create function public.dispatch_search_term_counts(project text, words text[]) returns table (word text, ndoc integer, items integer, refreshed_at timestamptz)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set enable_seqscan = off
as $$
  with hidden as materialized (
    select 'ask' as kind, t.id::text as id, t.search, true as whole
      from public.asks t
     where (t.reader_person is not null)
       and ((("t"."project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."project_key" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("t"."reader_person" is null or ('person:' || "t"."reader_person") = any(((select public.dispatch_viewer_parties()))::text[])))) is not true
       and t.project_key = project
       and coalesce((select i.project_key from public.issues i where i.key = t.issue_key),
         (select a.project_key from public.artifacts a where a.id = coalesce(t.artifact_id, t.block_artifact_id))) = project
    union all
    select 'comment' as kind, t.id::text as id, t.search, true as whole
      from public.comments t
     where (t.reader_person is not null or t.target_owner_required or not (t.target_project_keys <@ array[t.project_key]))
       and ((("t"."project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."project_key" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("t"."reader_person" is null or ('person:' || "t"."reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))) is not true
       and t.project_key = project
       and coalesce((select i.project_key from public.issues i where i.key = t.issue_key),
         (select a.project_key from public.artifacts a where a.id = t.artifact_id)) = project
    union all
    select 'comment' as kind, t.id::text as id, t.search, false as whole
      from public.comments t
     where ((t.author->>'kind' = 'system' and t.author->>'id' = 'parent-status-rule') is true)
       and not (select public.dispatch_search_sees_every_project())
       and ((("t"."project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."project_key" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("t"."reader_person" is null or ('person:' || "t"."reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))))
       and t.project_key = project
       and coalesce((select i.project_key from public.issues i where i.key = t.issue_key),
         (select a.project_key from public.artifacts a where a.id = t.artifact_id)) = project
    union all
    select 'message' as kind, t.id::text as id, t.search, true as whole
      from public.messages t
     where (t.reader_person is not null or t.target_owner_required or not (t.target_project_keys <@ array[t.project_key]))
       and ((("t"."project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."project_key" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("t"."reader_person" is null or ('person:' || "t"."reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))) is not true
       and t.project_key = project
       and (select i.project_key from public.issues i where i.key = t.issue_key) = project
  ), queued as materialized (
    select distinct on (q.kind, coalesce(q.item_id::text, q.issue_key, q.artifact_id::text))
           q.kind, coalesce(q.item_id::text, q.issue_key, q.artifact_id::text) as id, q.id as entry,
           (((("q"."project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("q"."project_key" is null and (((select public.dispatch_viewer_open())) or ("q"."owner" is not null and "q"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("q"."reader_person" is null or ('person:' || "q"."reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and ("q"."project_key" is not null or "q"."owner" is not null) and "q"."target_project_keys" is not null and "q"."target_owner_required" is not null and "q"."target_parties" is not null) and (("q"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("q"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "q"."target_owner_required" or ((select public.dispatch_viewer_open())) or "q"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("q"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))) as readable
      from public.search_term_queue q
     where coalesce((select i.project_key from public.issues i where i.key = q.issue_key),
             (select a.project_key from public.artifacts a where a.id = q.artifact_id and (q.kind <> 'document' or a.kind = 'doc'))) = project
     order by q.kind, coalesce(q.item_id::text, q.issue_key, q.artifact_id::text), q.id
  ), taken as materialized (
    select case when k.entry is null then k.search else held.old_search end as search,
           k.entry is null or held.old_search is not null as counted, k.whole
      from (select h.search, coalesce(h.whole, true) as whole, q.entry
              from hidden h full join queued q on q.kind = h.kind and q.id = h.id
             where h.id is not null or q.readable is not true) k
      left join public.search_term_queue held on held.id = k.entry
  ), given as (
    select u.lexeme, count(*) as n
      from taken k cross join lateral unnest(k.search) u
      join (select distinct word from unnest(words) word) asked on asked.word = u.lexeme
     group by u.lexeme
  )
  select w.word, greatest(s.ndoc - coalesce(g.n, 0), 0)::integer,
         greatest(t.items - (select count(*) from taken k where k.counted and k.whole), 0)::integer, t.refreshed_at
    from public.search_term_totals t
    cross join unnest(words) w(word)
    left join public.search_term_stats s on s.project_key = t.project_key and s.lexeme = w.word
    left join given g on g.lexeme = w.word
   where t.project_key = project
     and (("t"."project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."project_key" is null and ((select public.dispatch_viewer_open())))))
     and ((select public.dispatch_viewer_open())
          or (select count(*) from public.key_fills f where f.table_name in ('asks', 'comments', 'document_search', 'messages') and f.done_at is not null) = 4)
$$;
revoke all on function public.dispatch_search_term_counts(text, text[]) from public;
grant execute on function public.dispatch_search_term_counts(text, text[]) to dispatch_app;
create function public.dispatch_every_search_item_readable() returns boolean
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select not (select public.dispatch_any_project_private())
     and not exists (select from public.people p where p.member_kind = 'restricted')
     and not exists (select from public.asks t where t.reader_person is not null)
     and not exists (select from public.comments t where t.reader_person is not null)
     and not exists (select from public.messages t where t.reader_person is not null)
$$;
revoke all on function public.dispatch_every_search_item_readable() from public;
grant execute on function public.dispatch_every_search_item_readable() to dispatch_app;
