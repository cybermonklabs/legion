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
-- tables.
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
      select coalesce(i.project_key, a.project_key), (old.issue_key is null and old.artifact_id is null) or i.key is not null or a.id is not null
        into v_project, v_found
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

drop function public.dispatch_message_search_keys(tsquery, text, integer);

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
drop function if exists backlink_mark_message_block_refs();
drop function if exists backlink_mark_message_blocks();
drop function if exists refs_decisions_forms_owe_inserted_message_block_refs();
drop function if exists refs_forms_owe_deleted_message_block_refs();
drop function if exists user_agent_thread_dismissed_clear();
drop function if exists messages_scope_marks();
drop function if exists user_threads_message();
