-- Function-local settings are restored at return; these functions neither change caller settings nor acquire writer locks.
-- user_threads_login(text) stays untouched to preserve main's keptCountManifest; its login normalization is inlined below.
alter function public.dispatch_projects_cover_all(text[]) parallel safe;
alter function public.dispatch_search_sees_every_project() parallel safe;
alter function public.dispatch_project_hidden_private(text, text[]) parallel safe;
alter function public.session_title_readable(text, jsonb) parallel safe;
alter function public.dispatch_search_items_policy() parallel safe;
alter function public.dispatch_search_condition_words(tsquery, integer, interval, jsonb) parallel safe;
alter function public.dispatch_embedding_project_keys_filled() parallel safe;
alter function public.dispatch_search_project_share(text[]) parallel safe;
alter function public.dispatch_search_coverage(text) parallel safe;
alter function public.dispatch_session_reader_person(text, timestamptz, boolean) parallel safe;
alter function public.dispatch_writer_keys(jsonb, text, text, boolean, text, text) parallel safe;
alter function public.dispatch_title_writer_keys(jsonb, text, text, boolean, text, text) parallel safe;
alter function public.dispatch_issue_inheritance(text[], timestamptz) parallel safe;

create or replace function public.dispatch_search_items_statement(mode text, index_name text, by_items boolean, by_ids boolean)
returns text
language plpgsql immutable parallel safe
set search_path = pg_catalog, public, pg_temp
as $$
declare
  selection text := 'select s.kind, s.id, s.project_key, s.issue_key, s.author, s.written_at, s.node_kind, s.node_id, s.name, s.text, s.search, s.ctid as item, ';
  predicate text := public.dispatch_search_items_policy() || $predicate$
    and (cardinality($3) = 0 or s.project_key = any($3))
    and ($5 = '' or exists (select from public.issues i where i.key = s.issue_key and i.status = $5))
    and ($6 = '' or s.author->>'id' = $6)
    and ($7 is null or case when s.kind = 'issue' then (select i.updated_at from public.issues i where i.key = s.id) else s.written_at end >= $7)
    and ($8 is null or case when s.kind = 'issue' then (select i.updated_at from public.issues i where i.key = s.id) else s.written_at end < $8)
    and case s.kind
      when 'issue' then exists (select from public.issues i where i.key = s.id offset 0)
      when 'document' then exists (select from public.artifacts a join public.document_search d on d.artifact_id = a.id
        where a.id = case when pg_input_is_valid(s.id, 'uuid') then s.id::uuid end and a.kind = 'doc'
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
      from public.graph_nodes n where n.kind = case s.kind when 'document' then 'artifact' else s.kind end
        and n.id = s.id), true)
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

create or replace function public.dispatch_search_coverage_author_visible(window_kind text, window_id text)
returns boolean
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select $1 in ('comment_block', 'ask_part')
    and not exists (
      select from public.graph_nodes n
       where n.kind = case $1 when 'comment_block' then 'comment' when 'ask_part' then 'ask' end
         and n.id = split_part(split_part($2, '#', 1), '/', 2)
         and n.visibility = 'author'
         and coalesce(nullif(lower(btrim(n.made_by ->> 'owner', E' \t\n\x0b\f\r')), ''),
               case when n.made_by ->> 'kind' = 'user' then lower(btrim(n.made_by ->> 'id', E' \t\n\x0b\f\r')) end, '')
             is distinct from public.dispatch_viewer_person())
    and not exists (
      select from public.comments c
       where $1 = 'comment_block' and c.id::text = split_part(split_part($2, '#', 1), '/', 2)
         and c.reader_person is not null and c.reader_person is distinct from public.dispatch_viewer_person())
    and not exists (
      select from public.asks a
       where $1 = 'ask_part' and a.id::text = split_part(split_part($2, '#', 1), '/', 2)
         and a.reader_person is not null and a.reader_person is distinct from public.dispatch_viewer_person())
$$;
