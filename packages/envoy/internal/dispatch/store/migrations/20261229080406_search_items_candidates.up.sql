-- Keeps global search machinery owner-only while indexed scans expose only protected candidates.
-- Every mode is a fixed query shape; the index is selected from a closed list, never caller SQL.
-- user_threads_login(text) stays untouched to preserve main's keptCountManifest; its login normalization is written out here.
create function public.dispatch_search_items_policy() returns text language sql immutable parallel safe set search_path = pg_catalog, public, pg_temp as $policy$ select '((("s"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "s"."subject_project" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("s"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("s"."owner" is not null and "s"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("s"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or ((select coalesce(jsonb_object_agg(k, 1), ''{}'') from unnest(((select public.dispatch_viewer_projects()))::text[]) k) ?& "s"."target_project_keys" and array_position("s"."target_project_keys", null) is null)) or ("s"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "s"."target_owner_required" or ((select public.dispatch_viewer_open())) or "s"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("s"."target_owner_required" is null and ((select public.dispatch_viewer_open())))))'::text $policy$;
revoke all on function public.dispatch_search_items_policy() from public;
grant execute on function public.dispatch_search_items_policy() to dispatch_app;

create function public.dispatch_search_items_statement(mode text, index_name text, by_items boolean, by_ids boolean)
returns text
language plpgsql immutable parallel safe
set search_path = pg_catalog, public, pg_temp
as $$
declare
  selection text := 'select s.kind, s.id, s.project_key, s.issue_key, s.author, s.written_at, s.node_kind, s.node_id, s.name, s.text, s.search, s.ctid as item, ';
  predicate text := public.dispatch_search_items_policy() || $predicate$
    and (cardinality($3) = 0 or s.project_key = any($3))
    and ($5 = '' or exists (select from public.issues i where i.key = s.issue_key and i.status = $5))
    and ($6 = '' or s.author->>'id' = $6 and ((select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))
       or s.author->>'kind' is distinct from 'session'
       or $6 = (select public.dispatch_viewer_session())
       or (array_remove(array[s.author->>'project', substring($6 from '^legion-daemon:(.*)$'), substring((s.author->'act'->>'session') from '^legion-daemon:(.*)$')], null) <@ ((select public.dispatch_viewer_projects()))::text[] or not exists (select from public.projects named where named.key = any(array[s.author->>'project', substring($6 from '^legion-daemon:(.*)$'), substring((s.author->'act'->>'session') from '^legion-daemon:(.*)$')])
           and named.key <> all(((select public.dispatch_viewer_projects()))::text[]) offset 0))
      and (exists (select from public.agent_sessions named where named.id = any(array[$6, (s.author->'act'->>'session')])
           and named.project_key is not null and named.project_key <> all(((select public.dispatch_viewer_projects()))::text[]) offset 0)) is not true
      and ((select public.dispatch_viewer_open()) or array[s.author->>'project', substring($6 from '^legion-daemon:(.*)$'), substring((s.author->'act'->>'session') from '^legion-daemon:(.*)$')] && ((select public.dispatch_viewer_projects()))::text[]
           or exists (select from public.agent_sessions placed where placed.id = any(array[$6, (s.author->'act'->>'session')])
             and placed.project_key = any(((select public.dispatch_viewer_projects()))::text[]) offset 0)
           or lower(btrim(s.author->>'owner', E' \t\n\x0b\f\r')) = (select public.dispatch_viewer_person()))))
    and ($7 is null or case when s.kind = 'issue' then (select i.updated_at from public.issues i where i.key = s.id) else s.written_at end >= $7)
    and ($8 is null or case when s.kind = 'issue' then (select i.updated_at from public.issues i where i.key = s.id) else s.written_at end < $8)
    and case s.kind
      when 'issue' then exists (select from public.issues i where i.key = s.id offset 0)
      when 'document' then exists (select from public.artifacts a
        where a.id = case when pg_input_is_valid(s.id, 'uuid') then s.id::uuid end
          and (a.kind = 'doc' and exists (select from public.document_search d where d.artifact_id = a.id)
            or a.kind = 'file' and exists (select from public.file_text f where f.artifact_id = a.id and f.state = 'text'))
          and not exists (select from public.artifact_deletions gone where gone.artifact_id = a.id and gone.deleted_at is not null) offset 0)
      when 'comment' then exists (select from public.comments c where c.id = case when pg_input_is_valid(s.id, 'uuid') then s.id::uuid end and c.deleted_at is null offset 0)
      when 'ask' then exists (select from public.asks k where k.id = case when pg_input_is_valid(s.id, 'uuid') then s.id::uuid end offset 0)
      when 'message' then exists (select from public.messages m where m.id = case when pg_input_is_valid(s.id, 'uuid') then s.id::uuid end and m.deleted_at is null offset 0)
      else false end
    and coalesce((select n.visibility <> 'author' or coalesce(
      case
        when coalesce(n.made_by->>'owner', '') <> '' then jsonb_build_object('kind', 'person', 'id', lower(btrim(n.made_by->>'owner', E' \t\n\x0b\f\r')))
        when n.made_by->>'kind' = 'user' and coalesce(n.made_by->>'id', '') <> '' then jsonb_build_object('kind', 'person', 'id', lower(btrim(n.made_by->>'id', E' \t\n\x0b\f\r')))
        when coalesce(n.made_by->>'id', '') <> '' and (n.made_by->>'kind' <> 'session' or n.made_by->>'proven' = 'true') then jsonb_build_object('kind', n.made_by->>'kind', 'id', n.made_by->>'id')
        when coalesce(n.made_by->>'service', '') <> '' then jsonb_build_object('kind', 'service', 'id', n.made_by->>'service')
      end = $11->'author', false)
      from public.graph_nodes n where n.kind = s.node_kind and n.id = s.node_id), true)
  $predicate$;
  matches text := $matches$ and (numnode(plainto_tsquery('english', $1)) > 0
      and s.search @@ replace(plainto_tsquery('english', $1)::text, ' & ', ' | ')::tsquery
      or numnode(plainto_tsquery('english', $1)) = 0 and $2 <> ''::tsquery and s.search @@ $2)
    and ($2 = ''::tsquery or s.search @@ $2)$matches$;
  ordering text;
  score_sql text := 'null::float8';
  statement text;
begin
  if mode is null or mode not in ('body', 'title', 'names', 'newest', 'condition', 'condition_words', 'count', 'keyed', 'status') then
    raise invalid_parameter_value using message = 'unsupported search candidate scan';
  end if;
  if mode in ('body', 'title') then
    if index_name is null or index_name not in ('search_items_bm25', 'search_items_bm25_issue', 'search_items_bm25_document',
      'search_items_bm25_comment', 'search_items_bm25_ask', 'search_items_bm25_message',
      'search_items_name_bm25_issue', 'search_items_name_bm25_document') then
      raise invalid_parameter_value using message = 'unsupported search candidate index';
    end if;
    if index_name <> 'search_items_bm25' then
      predicate := predicate || format(' and s.kind = %L', replace(replace(index_name, 'search_items_name_bm25_', ''), 'search_items_bm25_', ''));
    end if;
    if mode = 'body' then
      predicate := predicate || ' and numnode(plainto_tsquery(''english'', $1)) > 0' || matches;
      ordering := case when index_name = 'search_items_bm25' then '(s.text || '''')' else 's.text' end;
      ordering := format('%s <@> public.to_bm25query($1, %L)', ordering, index_name);
      score_sql := 'public.bm25_get_current_score()';
    else
      predicate := predicate || ' and numnode(plainto_tsquery(''english'', $1)) > 0' || matches || ' and s.name <> '''' and to_tsvector(''english'', s.name) @@ plainto_tsquery(''english'', $10[1])';
      ordering := format('s.name <@> public.to_bm25query($10[1], %L)', index_name);
    end if;
  elsif mode = 'names' then
    predicate := predicate || ' and numnode(plainto_tsquery(''english'', $1)) > 0' || matches || ' and s.name <> '''' and (s.name || '''') @@ plainto_tsquery(''english'', $10[1])';
  elsif mode = 'newest' then
    predicate := predicate || ' and numnode(plainto_tsquery(''english'', $1)) = 0 and $2 <> ''''::tsquery' || matches;
    ordering := 's.written_at desc, s.id';
  elsif mode = 'condition_words' then
    predicate := predicate || ' and s.search @@ $2';
  elsif mode in ('condition', 'count') then
    predicate := predicate || matches;
    if by_items then predicate := predicate || ' and s.ctid = any($9)'; end if;
  elsif mode = 'status' then
    predicate := predicate || $status$ and s.kind = 'comment' and s.author->>'kind' = 'system'
      and s.author->>'id' = 'parent-status-rule'
      and not (select public.dispatch_search_sees_every_project())$status$;
  else
    if by_items then predicate := predicate || ' and s.ctid = any($9)'; end if;
    if by_ids then predicate := predicate || ' and (cardinality($10) = 1 or s.id = any($10)) and (cardinality($10) <> 1 or s.id = ($10)[1])'; end if;
  end if;
  if mode in ('body', 'condition', 'condition_words', 'count', 'newest') then
    predicate := predicate || $status$ and not (s.kind = 'comment' and s.author->>'kind' = 'system'
      and s.author->>'id' = 'parent-status-rule'
      and not (select public.dispatch_search_sees_every_project()))$status$;
  end if;
  if mode = 'newest' or (mode = 'keyed' and by_ids) then
    predicate := predicate || ' and (cardinality($4) < 2 or s.kind = any($4)) and (cardinality($4) <> 1 or s.kind = ($4)[1])';
  else
    predicate := predicate || ' and (cardinality($4) = 0 or (s.kind = any($4)) is true)';
  end if;
  if mode = 'count' then
    selection := 'select s.kind, s.id, null::text, null::text, null::jsonb, s.written_at, null::text, null::text, null::text, null::text, null::tsvector, s.ctid, ';
  end if;
  statement := selection || score_sql || ' as score from public.search_items s where ' || predicate;
  if ordering is not null then statement := statement || ' order by ' || ordering; end if;
  if mode <> 'status' then statement := statement || ' limit $12'; end if;
  return statement;
end
$$;
revoke all on function public.dispatch_search_items_statement(text, text, boolean, boolean) from public;
grant execute on function public.dispatch_search_items_statement(text, text, boolean, boolean) to dispatch_app;

create function public.dispatch_search_items(
  mode text, words text, condition tsquery, projects text[], kinds text[], status text, author_filter text,
  since timestamptz, until timestamptz, index_name text, most integer, items tid[], ids text[], credential jsonb)
returns table (kind text, id text, project_key text, issue_key text, author jsonb, written_at timestamptz,
  node_kind text, node_id text, name text, text text, search tsvector, item tid, score double precision)
language plpgsql stable security definer
set search_path = pg_catalog, public, pg_temp
as $$
begin
  if most is null or most < 0 or most > 100001 then
    raise invalid_parameter_value using message = 'unsupported search candidate limit';
  end if;
  return query execute public.dispatch_search_items_statement(mode, index_name, items is not null, ids is not null)
    using words, condition, coalesce(projects, '{}'), coalesce(kinds, '{}'), coalesce(status, ''), coalesce(author_filter, ''),
      since, until, items, ids, credential, most;
end
$$;
revoke all on function public.dispatch_search_items(text, text, tsquery, text[], text[], text, text, timestamptz, timestamptz, text, integer, tid[], text[], jsonb) from public;
grant execute on function public.dispatch_search_items(text, text, tsquery, text[], text[], text, text, timestamptz, timestamptz, text, integer, tid[], text[], jsonb) to dispatch_app;

-- The rule is written out here, since PostgreSQL keeps the plan of a statement that stands in the function, and plans a
-- statement that the function builds again at each call. A search calls this once for each kind.
create function public.dispatch_search_items_terms(items tid[], fingerprint text, credential jsonb)
returns table (kind text, id text, lexemes text[], counts integer[], length integer, stamp text)
language plpgsql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
begin
  return query
  select t.kind, t.id, t.lexemes, t.counts, t.length, t.stamp
    from public.search_items s
    join public.search_items_bm25_terms t on t.kind = s.kind and t.id = s.id
   where s.ctid = any(items) and t.stamp = fingerprint
     and (("s"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "s"."subject_project" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("s"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("s"."owner" is not null and "s"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("s"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or ((select coalesce(jsonb_object_agg(k, 1), '{}') from unnest(((select public.dispatch_viewer_projects()))::text[]) k) ?& "s"."target_project_keys" and array_position("s"."target_project_keys", null) is null)) or ("s"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "s"."target_owner_required" or ((select public.dispatch_viewer_open())) or "s"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("s"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))
     and case s.kind
       when 'issue' then exists (select from public.issues i where i.key = s.id offset 0)
       when 'document' then exists (select from public.artifacts a
         where a.id = case when pg_input_is_valid(s.id, 'uuid') then s.id::uuid end
           and (a.kind = 'doc' and exists (select from public.document_search d where d.artifact_id = a.id)
             or a.kind = 'file' and exists (select from public.file_text f where f.artifact_id = a.id and f.state = 'text'))
           and not exists (select from public.artifact_deletions gone where gone.artifact_id = a.id and gone.deleted_at is not null) offset 0)
       when 'comment' then exists (select from public.comments c where c.id = case when pg_input_is_valid(s.id, 'uuid') then s.id::uuid end and c.deleted_at is null offset 0)
       when 'ask' then exists (select from public.asks k where k.id = case when pg_input_is_valid(s.id, 'uuid') then s.id::uuid end offset 0)
       when 'message' then exists (select from public.messages m where m.id = case when pg_input_is_valid(s.id, 'uuid') then s.id::uuid end and m.deleted_at is null offset 0)
       else false end
     and coalesce((select n.visibility <> 'author' or coalesce(
       case
         when coalesce(n.made_by->>'owner', '') <> '' then jsonb_build_object('kind', 'person', 'id', lower(btrim(n.made_by->>'owner', E' \t\n\x0b\f\r')))
         when n.made_by->>'kind' = 'user' and coalesce(n.made_by->>'id', '') <> '' then jsonb_build_object('kind', 'person', 'id', lower(btrim(n.made_by->>'id', E' \t\n\x0b\f\r')))
         when coalesce(n.made_by->>'id', '') <> '' and (n.made_by->>'kind' <> 'session' or n.made_by->>'proven' = 'true') then jsonb_build_object('kind', n.made_by->>'kind', 'id', n.made_by->>'id')
         when coalesce(n.made_by->>'service', '') <> '' then jsonb_build_object('kind', 'service', 'id', n.made_by->>'service')
       end = credential->'author', false)
       from public.graph_nodes n where n.kind = s.node_kind and n.id = s.node_id), true);
end
$$;
revoke all on function public.dispatch_search_items_terms(tid[], text, jsonb) from public;
grant execute on function public.dispatch_search_items_terms(tid[], text, jsonb) to dispatch_app;

create function public.dispatch_search_condition_words(condition tsquery, most integer, budget interval, credential jsonb)
returns table (kind text, item tid)
language plpgsql stable parallel safe security definer
set enable_seqscan = off
set enable_bitmapscan = on
set work_mem = '16MB'
set search_path = pg_catalog, public, pg_temp
as $$
declare
  stop timestamptz := clock_timestamp() + budget;
  seen integer := 0;
begin
  if most is null or most < 0 or most > 100001 or budget is null or budget < interval '0' then
    raise invalid_parameter_value using message = 'unsupported search condition bound';
  end if;
  for kind, item in execute 'select s.kind, s.item from (' ||
    public.dispatch_search_items_statement('condition_words', '', false, false) || ') s'
    using ''::text, condition, '{}'::text[], '{}'::text[], ''::text, ''::text, null::timestamptz, null::timestamptz,
      null::tid[], null::text[], credential, most loop
    return next;
    seen := seen + 1;
    if seen % 256 = 0 and clock_timestamp() > stop then
      kind := null; item := null; return next; return;
    end if;
  end loop;
end
$$;
revoke all on function public.dispatch_search_condition_words(tsquery, integer, interval, jsonb) from public;
grant execute on function public.dispatch_search_condition_words(tsquery, integer, interval, jsonb) to dispatch_app;

-- pg_stats hides a row-secured table's statistics from the request role, so the path choice reads
-- the labelled share of the viewer's own named projects here.
create function public.dispatch_search_project_share(projects text[]) returns float8
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select coalesce(sum(m.frequency), 0)::float8
    from pg_stats s
   cross join lateral unnest(s.most_common_vals::text::text[], s.most_common_freqs) as m(project, frequency)
   where s.schemaname = 'public' and s.tablename = 'search_items' and s.attname = 'project_key'
     and m.project = any(projects) and m.project in (select unnest((select public.dispatch_viewer_projects())))
$$;
revoke all on function public.dispatch_search_project_share(text[]) from public;
grant execute on function public.dispatch_search_project_share(text[]) to dispatch_app;
