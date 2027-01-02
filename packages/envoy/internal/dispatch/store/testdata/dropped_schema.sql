-- The schema the release after release 1 of the comment-backed posts leaves, applied over a
-- database at this tree's schema: the bridge's triggers and every function that serves only the
-- message side are dropped, every shared function and view that reads a message table gets a body
-- that reads comments alone, and then the message tables and the columns that name a message are
-- dropped. cmd/dispatch's TestTheHeadServesOnTheDroppedSchema boots this tree's server on it, and
-- TestTheDroppedSchemaReplacesEveryFunctionThatReadsAMessageTable fails on a function or view the
-- catalog still holds whose body names a message table after it runs, so a function a later
-- migration adds that reads one is named there before the deletion release ships.
--
-- The functions generated from store/row_security_classes.go that read a message table are dropped
-- with their triggers. The deletion release generates them again from classes without the message
-- tables. dispatch_lock_going_inputs keeps every lock but the one on a message.
--
-- A process whose migration set still owes an index of a dropped table logs "dispatch: an index
-- build failed" at ERROR, once for each, and an alert reads that line
-- (store/background-index-builds.md). So a release before the deletion release retires each marked
-- build of a message table (store.RetiredIndexes).
--
-- The view graph_edges is rebuilt from its own definition with each top-level arm that names a
-- message table left out, so a later arm added to it is kept as it is.

-- The bridge's triggers on the tables that stay. Those on the message tables go with the tables.
drop trigger write_comment_history_of_message on post_body_history;
drop trigger write_comment_person_of_message on item_person_mentions;
drop trigger write_comment_source_of_message on going_request_posts;
drop trigger name_question_comment_of_message on ask_rewrites;
drop trigger write_message_attempt_of_comment on comment_deliveries;
drop trigger delete_message_of_comment on comments;
drop trigger name_recipient_of_older_reply on events;

do $$
declare
  v_function regprocedure;
begin
  for v_function in
    select p.oid::regprocedure
    from pg_catalog.pg_proc p
    join pg_catalog.pg_namespace n on n.oid = p.pronamespace
    where n.nspname = 'public'
      and p.proname ~ '_row_security_(stamp|propagate)$'
      and p.prosrc ~ '\m(messages|message_[a-z_]+|question_message|user_agent_thread_dismissed)\M'
  loop
    execute format('drop function %s cascade', v_function);
  end loop;
end $$;

do $$
declare
  v_arms text[];
  v_kept text[] := '{}';
  v_arm text;
begin
  v_arms := regexp_split_to_array(pg_get_viewdef('graph_edges'::regclass), E'\nUNION ALL\n');
  foreach v_arm in array v_arms loop
    if v_arm !~ '\m(messages|message_blocks|message_block_refs)\M' then
      v_kept := v_kept || rtrim(v_arm, E';\n ');
    end if;
  end loop;
  execute 'create or replace view graph_edges as ' || array_to_string(v_kept, E'\nUNION ALL\n');
end $$;

create or replace function embeddings_owner_project_key(p_kind text, p_id text)
 returns text
 language plpgsql
 stable
as $function$
declare
  v_owner text := split_part(p_id, '#', 1);
  v_uuid uuid;
begin
  if p_kind = 'issue' then
    return (select i.project_key from issues i where i.key = p_id);
  end if;
  if p_kind = 'document_block' then
    v_uuid := case when v_owner ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                   then v_owner::uuid end;
    return (select a.project_key from artifacts a where a.id = v_uuid);
  end if;
  v_uuid := case when split_part(v_owner, '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                 then split_part(v_owner, '/', 2)::uuid end;
  if p_kind = 'comment_block' then
    return (select coalesce(i.project_key, a.project_key)
              from comments c
              left join issues i on i.key = c.issue_key
              left join artifacts a on a.id = c.artifact_id
             where c.id = v_uuid);
  elsif p_kind = 'ask_part' then
    return (select coalesce(i.project_key, a.project_key)
              from asks k
              left join issues i on i.key = k.issue_key
              left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
             where k.id = v_uuid);
  end if;
  return null;
end;
$function$;

create or replace function meaning_vectors_owner(p_kind text, p_id text)
 returns table(owner_id text, project_key text, author_kind text)
 language sql
 stable
as $function$
  with owner as (
    select split_part(p_id, '#', 1) as key,
           case when split_part(split_part(p_id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                then split_part(split_part(p_id, '#', 1), '/', 2)::uuid end as item_id,
           case when split_part(p_id, '#', 1) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                then split_part(p_id, '#', 1)::uuid end as artifact_id
  )
  select i.key, i.project_key, i.created_by ->> 'kind'
    from public.issues i where p_kind = 'issue' and i.key = p_id
  union all
  select a.id::text, a.project_key, a.created_by ->> 'kind'
    from owner o join public.artifacts a on a.id = o.artifact_id
   where p_kind = 'document_block' and a.kind = 'doc' and a.project_key is not null
     and not exists (select 1 from public.artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
  union all
  select c.id::text, coalesce(i.project_key, a.project_key), c.author ->> 'kind'
    from owner o join public.comments c on c.id = o.item_id
    left join public.issues i on i.key = c.issue_key
    left join public.artifacts a on a.id = c.artifact_id
   where p_kind = 'comment_block' and o.key = 'comment/' || c.id::text
     and coalesce(i.project_key, a.project_key) is not null and c.deleted_at is null
     and (c.author ->> 'kind' = 'system' and c.author ->> 'id' = 'parent-status-rule') is not true
  union all
  select k.id::text, coalesce(i.project_key, a.project_key), k.author ->> 'kind'
    from owner o join public.asks k on k.id = o.item_id
    left join public.issues i on i.key = k.issue_key
    left join public.artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
   where p_kind = 'ask_part' and o.key = 'ask/' || k.id::text
     and coalesce(i.project_key, a.project_key) is not null
$function$;

create or replace function meaning_vectors_owner_changed()
 returns trigger
 language plpgsql
 security definer set search_path = pg_catalog, public, pg_temp
as $function$
declare
  v_id text;
  v_issue text;
  v_artifact uuid;
  v_kind text;
  v_old_project text;
  v_new_project text;
  r record;
begin
  if tg_op = 'DELETE' then
    return null;
  end if;
  if tg_table_name = 'issues' then
    v_issue := new.key;
    if tg_op = 'INSERT' then
      perform public.meaning_vectors_queue_owner_if_source('issue', v_issue);
      return null;
    end if;
    perform public.meaning_vectors_sync_owner('issue', v_issue);
    for r in select id from public.comments where issue_key = v_issue loop
      perform public.meaning_vectors_sync_owner('comment_block', 'comment/' || r.id::text);
    end loop;
    for r in select id from public.asks where issue_key = v_issue loop
      perform public.meaning_vectors_sync_owner('ask_part', 'ask/' || r.id::text);
    end loop;
    return null;
  elsif tg_table_name = 'artifacts' then
    v_artifact := new.id;
    if tg_op = 'INSERT' then
      perform public.meaning_vectors_queue_owner_if_source('document_block', v_artifact::text);
      return null;
    else
      perform public.meaning_vectors_sync_owner('document_block', v_artifact::text);
    end if;
    if old.project_key is not distinct from new.project_key then return null; end if;
    for r in select c.id from public.comments c left join public.issues i on i.key = c.issue_key
              where c.artifact_id = v_artifact and i.project_key is null loop
      perform public.meaning_vectors_sync_owner('comment_block', 'comment/' || r.id::text);
    end loop;
    for r in select k.id from public.asks k left join public.issues i on i.key = k.issue_key
              where (k.artifact_id = v_artifact or (k.artifact_id is null and k.block_artifact_id = v_artifact))
                and i.project_key is null loop
      perform public.meaning_vectors_sync_owner('ask_part', 'ask/' || r.id::text);
    end loop;
    return null;
  end if;
  v_id := new.id::text;
  case tg_table_name
    when 'comments' then
      v_kind := 'comment_block'; v_id := 'comment/' || v_id;
      if tg_op = 'UPDATE' then
        if old.deleted_at is null and new.deleted_at is not null then return null; end if;
        select case when old.deleted_at is null then coalesce(
          (select i.project_key from public.issues i where i.key = old.issue_key),
          (select a.project_key from public.artifacts a where a.id = old.artifact_id)) end,
          case when new.deleted_at is null then coalesce(
          (select i.project_key from public.issues i where i.key = new.issue_key),
          (select a.project_key from public.artifacts a where a.id = new.artifact_id)) end
          into v_old_project, v_new_project;
      end if;
    when 'asks' then
      v_kind := 'ask_part'; v_id := 'ask/' || v_id;
      if tg_op = 'UPDATE' then
        select coalesce((select i.project_key from public.issues i where i.key = old.issue_key),
                 (select a.project_key from public.artifacts a where a.id = coalesce(old.artifact_id, old.block_artifact_id))),
               coalesce((select i.project_key from public.issues i where i.key = new.issue_key),
                 (select a.project_key from public.artifacts a where a.id = coalesce(new.artifact_id, new.block_artifact_id)))
          into v_old_project, v_new_project;
      end if;
  end case;
  if tg_op = 'UPDATE' and v_old_project is not distinct from v_new_project then return null; end if;
  if tg_op = 'INSERT' then
    perform public.meaning_vectors_queue_owner_if_source(v_kind, v_id);
  else
    perform public.meaning_vectors_sync_owner(v_kind, v_id);
  end if;
  return null;
end;
$function$;

create or replace function meaning_vectors_owner_hidden()
 returns trigger
 language plpgsql
 security definer set search_path = pg_catalog, public, pg_temp
as $function$
declare
  v_project text;
  v_found boolean;
begin
  case tg_table_name
    when 'issues' then
      if old.project_key is not null then
        perform public.meaning_vectors_delete_copies(old.project_key, 'issue', array[old.key], array[old.key]);
      end if;
    when 'artifacts' then
      if old.kind = 'doc' and old.project_key is not null then
        perform public.meaning_vectors_delete_copies(old.project_key, 'document_block', array[old.id::text], array[old.id::text]);
      end if;
    when 'comments' then
      select coalesce(i.project_key, a.project_key), i.key is not null or a.id is not null into v_project, v_found
        from (select) s left join public.issues i on i.key = old.issue_key left join public.artifacts a on a.id = old.artifact_id;
      if v_project is not null or not v_found then
        perform public.meaning_vectors_delete_copies(v_project, 'comment_block', array[old.id::text], array['comment/' || old.id::text]);
      end if;
    when 'asks' then
      select coalesce(i.project_key, a.project_key), i.key is not null or a.id is not null into v_project, v_found
        from (select) s left join public.issues i on i.key = old.issue_key
        left join public.artifacts a on a.id = coalesce(old.artifact_id, old.block_artifact_id);
      if v_project is not null or not v_found then
        perform public.meaning_vectors_delete_copies(v_project, 'ask_part', array[old.id::text], array['ask/' || old.id::text]);
      end if;
  end case;
  return null;
end;
$function$;

create or replace function item_blocks_owe()
 returns trigger
 language plpgsql
 security definer set search_path = pg_catalog, public, pg_temp
as $function$
begin
  if tg_argv[0] = 'comment' then
    insert into public.comment_block_state (comment_id, owed_at, windows_owed_at) values (new.id, pg_catalog.now(), pg_catalog.now())
    on conflict (comment_id) do update set owed_at = excluded.owed_at, windows_owed_at = excluded.windows_owed_at;
  elsif tg_argv[0] = 'ask' then
    insert into public.ask_block_state (ask_id, owed_at, windows_owed_at) values (new.id, pg_catalog.now(), pg_catalog.now())
    on conflict (ask_id) do update set owed_at = excluded.owed_at, windows_owed_at = excluded.windows_owed_at;
  else
    raise exception 'item_blocks_owe: unknown item kind %', tg_argv[0];
  end if;
  return null;
end;
$function$;

create or replace function graph_nodes_question_revisions()
 returns trigger
 language plpgsql
 security definer set search_path = pg_catalog, public, pg_temp
as $function$
declare
  kinds text[];
  ids text[];
  side integer;
  held record;
  anchored uuid;
begin
  if tg_op = 'INSERT' then
    kinds := array[new.kind];
    ids := array[new.id];
  elsif tg_op = 'DELETE' then
    kinds := array[old.kind];
    ids := array[old.id];
  elsif old.kind = new.kind and old.id = new.id then
    kinds := array[new.kind];
    ids := array[new.id];
  else
    kinds := array[old.kind, new.kind];
    ids := array[old.id, new.id];
  end if;
  for side in 1 .. array_length(kinds, 1) loop
    if kinds[side] = 'artifact' then
      for held in select a.id from artifacts a where a.ref_key = ids[side] loop
        perform question_document_bump(held.id);
      end loop;
    elsif kinds[side] = 'ask' then
      for held in select k.issue_key, k.artifact_id, k.block_artifact_id, k.anchor ->> 'artifact_id' as anchor_artifact from asks k where k.id::text = ids[side] loop
        anchored := case when pg_input_is_valid(held.anchor_artifact, 'uuid') then held.anchor_artifact::uuid end;
        perform question_document_bump(held.block_artifact_id);
        perform question_document_bump(anchored);
        perform question_document_bump(held.artifact_id);
        perform question_owner_bump(held.issue_key, held.artifact_id);
      end loop;
    elsif kinds[side] = 'comment' then
      for held in select c.issue_key, c.artifact_id from comments c where c.id::text = ids[side] loop
        perform question_owner_bump(held.issue_key, held.artifact_id);
      end loop;
    end if;
  end loop;
  return null;
end $function$;

create or replace function refs_decisions_forms_relay()
 returns trigger
 language plpgsql
 security definer set search_path = pg_catalog, public, pg_temp
as $function$
begin
  insert into refs_decisions_forms_owed (kind, id)
  select gone.kind, gone.id from gone
  where exists (
    select 1 from artifacts a where gone.kind = 'artifact' and a.id = gone.id
    union all
    select 1 from asks k where gone.kind = 'ask' and k.id = gone.id
    union all
    select 1 from comments c where gone.kind = 'comment' and c.id = gone.id
  )
  on conflict (kind, id) do nothing;
  return null;
end;
$function$;

create or replace function refs_result_forms_relay()
 returns trigger
 language plpgsql
 security definer set search_path = pg_catalog, public, pg_temp
as $function$
begin
  insert into refs_result_forms_owed (kind, id)
  select gone.kind, gone.id from gone
  where exists (
    select 1 from artifacts a where gone.kind = 'artifact' and a.id = gone.id
    union all
    select 1 from asks k where gone.kind = 'ask' and k.id = gone.id
    union all
    select 1 from comments c where gone.kind = 'comment' and c.id = gone.id
  )
  on conflict (kind, id) do nothing;
  return null;
end;
$function$;

create or replace function refs_store_forms_relay()
 returns trigger
 language plpgsql
 security definer set search_path = pg_catalog, public, pg_temp
as $function$
begin
  insert into refs_store_forms_owed (kind, id)
  select gone.kind, gone.id from gone
  where exists (
    select 1 from artifacts a where gone.kind = 'artifact' and a.id = gone.id
    union all
    select 1 from asks k where gone.kind = 'ask' and k.id = gone.id
    union all
    select 1 from comments c where gone.kind = 'comment' and c.id = gone.id
  )
  on conflict (kind, id) do nothing;
  return null;
end;
$function$;

create or replace function refs_one_source_relay()
 returns trigger
 language plpgsql
 security definer set search_path = pg_catalog, public, pg_temp
as $function$
begin
  insert into refs_one_source_owed (kind, id)
  select gone.kind, gone.id from gone
  where exists (
    select 1 from artifacts a where gone.kind = 'artifact' and a.id = gone.id
    union all
    select 1 from asks k where gone.kind = 'ask' and k.id = gone.id
    union all
    select 1 from comments c where gone.kind = 'comment' and c.id = gone.id
  )
  on conflict (kind, id) do nothing;
  return null;
end;
$function$;

create or replace function comment_list_mark_document(document uuid, spec_of text)
 returns void
 language plpgsql
 security definer set search_path = pg_catalog, public, pg_temp
as $function$
begin
  perform public.comment_list_mark_scope(array(
    select c.id from public.comments c where (c.anchor ->> 'artifact_id')::uuid = document
    union
    select c.id from public.comments c where c.artifact_id = document
    union
    select c.id from public.comments c where c.issue_key = spec_of and c.reply_to is null
  ));
  perform public.comment_list_mark_below(array(
    select k.id from public.asks k where coalesce(k.block_artifact_id, (k.anchor ->> 'artifact_id')::uuid) = document
    union
    select k.id from public.asks k where k.artifact_id = document
    union
    select k.id from public.asks k where k.issue_key = spec_of
  ));
end;
$function$;

create or replace function public.dispatch_lock_going_inputs(
  input_request_id uuid, source_kinds text[], source_ids text[], comment_ids uuid[], message_ids uuid[])
returns void
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $going_inputs$
declare
  lock_input_session_id text;
begin
  for lock_input_session_id in
    select distinct named.id from (
select (t.item_id)::text as id from (
select input_request_id as request_id, source.kind, source.item_id
from unnest(source_kinds, source_ids) as source(kind, item_id)
) t where t.kind = 'session' and t.item_id is not null
    ) named where named.id is not null order by named.id
  loop
    perform 1 from public.agent_sessions named where named.id = lock_input_session_id for key share;
    if not found then
      perform pg_advisory_xact_lock_shared(1397052243, hashtext(lock_input_session_id));
    end if;
  end loop;
  perform 1 from "public"."agent_sessions" p
  join (
    select distinct "id" from (
select p."id" from (
select input_request_id as request_id, source.kind, source.item_id
from unnest(source_kinds, source_ids) as source(kind, item_id)
) t join "public"."agent_sessions" p on ((p.id = t.item_id)) where ((t.kind = 'session'))
    ) candidates
  ) lock_input_keys using ("id")
  order by p."id"
  for key share of p;
  perform 1 from "public"."artifacts" p
  join (
    select distinct "id" from (
select p."id" from (
select input_request_id as request_id, source.kind, source.item_id
from unnest(source_kinds, source_ids) as source(kind, item_id)
) t join "public"."artifacts" p on ((p.id::text = t.item_id)) where ((t.kind = 'document'))
    ) candidates
  ) lock_input_keys using ("id")
  order by p."id"
  for key share of p;
  perform 1 from "public"."asks" p
  join (
    select distinct "id" from (
select p."id" from (
select input_request_id as request_id, source.kind, source.item_id
from unnest(source_kinds, source_ids) as source(kind, item_id)
) t join "public"."asks" p on ((p.id::text = t.item_id)) where ((t.kind = 'ask'))
    ) candidates
  ) lock_input_keys using ("id")
  order by p."id"
  for key share of p;
  perform 1 from "public"."comments" p
  join (
    select distinct "id" from (
select p."id" from (
select input_request_id as request_id, source.kind, source.item_id
from unnest(source_kinds, source_ids) as source(kind, item_id)
) t join "public"."comments" p on ((p.id::text = t.item_id)) where ((t.kind = 'comment'))
union all
select p."id" from (
select input_request_id as request_id, post.id as comment_id, null::uuid as message_id
from unnest(comment_ids) as post(id)
union all
select input_request_id, null::uuid, post.id from unnest(message_ids) as post(id)
) t join "public"."comments" p on ((p.id = t.comment_id)) where (true)
    ) candidates
  ) lock_input_keys using ("id")
  order by p."id"
  for key share of p;
  perform 1 from "public"."going_requests" p
  join (
    select distinct "id" from (
select p."id" from (
select input_request_id as request_id, source.kind, source.item_id
from unnest(source_kinds, source_ids) as source(kind, item_id)
) t join "public"."going_requests" p on ((p.id = t.request_id)) where (true)
union all
select p."id" from (
select input_request_id as request_id, post.id as comment_id, null::uuid as message_id
from unnest(comment_ids) as post(id)
union all
select input_request_id, null::uuid, post.id from unnest(message_ids) as post(id)
) t join "public"."going_requests" p on ((p.id = t.request_id)) where (true)
    ) candidates
  ) lock_input_keys using ("id")
  order by p."id"
  for key share of p;
end;
$going_inputs$;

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

create or replace function public.dispatch_search_items_terms(items tid[], fingerprint text, credential jsonb)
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

drop table message_block_refs, message_blocks, message_block_state, message_send_request_keys,
  user_agent_thread_dismissed, message_deliveries, messages cascade;
alter table post_body_history drop column message_id;
alter table going_request_posts drop column message_id;
alter table ask_rewrites drop column question_message;
alter table outbox_role_undelivered_notes drop column message_id;
alter table item_person_mentions drop column message_id;

drop function write_comment_of_message(), write_comment_history_of_message(), write_comment_person_of_message(),
  write_comment_attempt_of_message(), write_message_attempt_of_comment(), delete_message_of_comment(),
  write_comment_dismissal_of_message(), write_comment_send_key_of_message(), write_comment_source_of_message(),
  name_question_comment_of_message(), name_recipient_of_older_reply(), comment_message_delete(uuid, timestamptz, jsonb),
  message_comment_delete(uuid, timestamptz, jsonb), message_comments_make(uuid[]), message_thread_session(uuid),
  message_thread_head(uuid), message_bridge_enter();
drop function dispatch_direct_message_keys(text), dispatch_message_search_keys(tsquery, text, integer);
drop function if exists backlink_mark_message_block_refs();
drop function if exists backlink_mark_message_blocks();
drop function if exists refs_decisions_forms_owe_inserted_message_block_refs();
drop function if exists refs_forms_owe_deleted_message_block_refs();
drop function if exists user_agent_thread_dismissed_clear();
drop function if exists messages_scope_marks();
drop function if exists user_threads_message();
