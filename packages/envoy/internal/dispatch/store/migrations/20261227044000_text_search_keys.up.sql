create function public.dispatch_ask_search_keys(condition tsquery, project text, most integer) returns table (id uuid, rank real, item tid)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set enable_seqscan = off
as $$
  select t.id, case when most is not null then ts_rank_cd(t.search, condition, 32) end as rank, t.ctid
    from public.asks t
   where t.search @@ condition
     and (project is null or t.project_key = project or (t.project_key is null))
     and ((("t"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("t"."project_key" is null and ((select public.dispatch_viewer_open())))))
   order by rank desc
   limit most
$$;
revoke all on function public.dispatch_ask_search_keys(tsquery, text, integer) from public;
grant execute on function public.dispatch_ask_search_keys(tsquery, text, integer) to dispatch_app;
create function public.dispatch_comment_search_keys(condition tsquery, project text, most integer) returns table (id uuid, rank real, item tid)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set enable_seqscan = off
as $$
  select t.id, case when most is not null then ts_rank_cd(t.search, condition, 32) end as rank, t.ctid
    from public.comments t
   where t.search @@ condition
     and (project is null or t.project_key = project or (t.project_key is null))
     and ((("t"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("t"."project_key" is null and ((select public.dispatch_viewer_open())))))
     and not (((t.author->>'kind' = 'system' and t.author->>'id' = 'parent-status-rule') is true)
       and not (select public.dispatch_search_sees_every_project()))
   order by rank desc
   limit most
$$;
revoke all on function public.dispatch_comment_search_keys(tsquery, text, integer) from public;
grant execute on function public.dispatch_comment_search_keys(tsquery, text, integer) to dispatch_app;
create function public.dispatch_document_search_keys(condition tsquery, project text, most integer) returns table (artifact_id uuid, rank real, item tid)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set enable_seqscan = off
as $$
  select t.artifact_id, case when most is not null then ts_rank_cd(t.search, condition, 32) end as rank, t.ctid
    from public.document_search t
   where t.search @@ condition
     and (project is null or t.project_key = project or (t.project_key is null and t.owner is null))
     and ((("t"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("t"."project_key" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))))
   order by rank desc
   limit most
$$;
revoke all on function public.dispatch_document_search_keys(tsquery, text, integer) from public;
grant execute on function public.dispatch_document_search_keys(tsquery, text, integer) to dispatch_app;
create function public.dispatch_message_search_keys(condition tsquery, project text, most integer) returns table (id uuid, rank real, item tid)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set enable_seqscan = off
as $$
  select t.id, case when most is not null then ts_rank_cd(t.search, condition, 32) end as rank, t.ctid
    from public.messages t
   where t.search @@ condition
     and (project is null or t.project_key = project or ((t.project_key is null and t.owner is null) or t.target_project_keys is null))
     and ((("t"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("t"."project_key" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or ((select coalesce(jsonb_object_agg(k, 1), '{}') from unnest(((select public.dispatch_viewer_projects()))::text[]) k) ?& "t"."target_project_keys" and array_position("t"."target_project_keys", null) is null)) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))))
   order by rank desc
   limit most
$$;
revoke all on function public.dispatch_message_search_keys(tsquery, text, integer) from public;
grant execute on function public.dispatch_message_search_keys(tsquery, text, integer) to dispatch_app;
create function public.dispatch_text_version_search_keys(condition tsquery, project text, most integer) returns table (kind text, id text, event_seq integer, rank real, item tid)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set enable_seqscan = off
as $$
  select t.kind, t.id, t.event_seq, case when most is not null then ts_rank_cd(t.search, condition, 32) end as rank, t.ctid
    from public.search_text_versions t
   where t.search @@ condition
     and (project is null or t.subject_project = project or ((t.subject_project is null) or t.target_project_keys is null))
     and ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("t"."subject_project" is null and ((select public.dispatch_viewer_open())))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or ((select coalesce(jsonb_object_agg(k, 1), '{}') from unnest(((select public.dispatch_viewer_projects()))::text[]) k) ?& "t"."target_project_keys" and array_position("t"."target_project_keys", null) is null)) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))))
   order by rank desc
   limit most
$$;
revoke all on function public.dispatch_text_version_search_keys(tsquery, text, integer) from public;
grant execute on function public.dispatch_text_version_search_keys(tsquery, text, integer) to dispatch_app;
create function public.dispatch_search_term_counts(project text, words text[]) returns table (word text, ndoc integer, items integer, refreshed_at timestamptz, uncounted uuid[])
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set enable_seqscan = off
as $$
  with hidden as materialized (
    select t.id, t.search
      from public.comments t
     where ((t.author->>'kind' = 'system' and t.author->>'id' = 'parent-status-rule') is true)
       and not (select public.dispatch_search_sees_every_project())
       and ((("t"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("t"."project_key" is null and ((select public.dispatch_viewer_open())))))
       and t.project_key = project
       and (select i.project_key from public.issues i where i.key = t.issue_key) = project
  ), taken as materialized (
    select k.id, case when k.entry is null then k.search else held.old_search end as search,
           k.entry is not null and held.old_search is null as uncounted
      from (select named.id, min(named.entry) as entry, (array_agg(named.search) filter (where named.entry is null))[1] as search
              from (select h.id, null::bigint as entry, h.search from hidden h
                    union all
                    select q.item_id, q.id, null from public.search_term_queue q
                     where q.kind = 'comment' and (q.item_id in (select h.id from hidden h)) is true) named
             group by named.id) k
      left join public.search_term_queue held on held.id = k.entry
  ), given as (
    select u.lexeme, count(*) as n
      from taken k cross join lateral unnest(k.search) u
      join (select distinct word from unnest(words) word) asked on asked.word = u.lexeme
     group by u.lexeme
  )
  select w.word, greatest(s.ndoc - coalesce(g.n, 0), 0)::integer, t.items, t.refreshed_at,
         array(select k.id from taken k where k.uncounted)
    from public.search_term_totals t
    cross join unnest(words) w(word)
    left join public.search_term_stats s on s.project_key = t.project_key and s.lexeme = w.word
    left join given g on g.lexeme = w.word
   where t.project_key = project
     and t.project_key = any(((select public.dispatch_viewer_projects()))::text[])
     and ((select public.dispatch_viewer_open())
          or exists (select from public.key_fills f where f.table_name = 'comments' and f.done_at is not null))
$$;
revoke all on function public.dispatch_search_term_counts(text, text[]) from public;
grant execute on function public.dispatch_search_term_counts(text, text[]) to dispatch_app;
create function public.dispatch_every_search_item_readable() returns boolean
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select not (select public.dispatch_privacy_active())
     and not exists (select from public.people p where p.member_kind is distinct from 'full')
$$;
revoke all on function public.dispatch_every_search_item_readable() from public;
grant execute on function public.dispatch_every_search_item_readable() to dispatch_app;
