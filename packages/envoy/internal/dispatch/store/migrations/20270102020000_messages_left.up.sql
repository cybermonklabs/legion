-- 20270102020000_messages_left.up.sql: no rule and no function that runs reads a message any more. Each that read one reads the
-- comment with the same id. The tables stay until the server has compared each message with its comment (store/messagedrop).
--
-- It refuses a database whose copy of the messages has not ended, or whose key fill stands between the messages and their
-- comments: there a comment would have to take its readers from today's sessions, and another project could read an old post.
--
-- It locks one table against writes, key_fill_control, and only where a message is stored. Replacing a function locks no table.
-- It writes no more rows than key_fills has steps and outbox_role_undelivered_notes has old notes, a few hundred at most.
-- A try that waits half a second for a lock ends, and the runner tries again.
set local lock_timeout = '500ms';

do $refusal$
declare
  refusals text;
begin
  select string_agg(refused.state || '. First ends: ' || refused.ends_first, '; ') into refusals from (
with fill as (
  select
    exists (select from public.key_fills where table_name = 'messages' and started_at is not null) as began,
    (select count(*) from public.key_fills
     where table_name in ('comments', 'comment_deliveries_error_author', 'comment_deliveries') and done_at is not null) = 3 as ended,
    exists (select from public.key_fill_control where paused or watched_until < now()) as waits
)
select refusal.state, refusal.ends_first
from fill, lateral (values
  (1, 'the copy of the messages into comments has not ended', 'the release directly before this one',
   not coalesce((select done from public.moved_posts_copy), false) or exists (select from public.comment_block_texts_owed)),
  (2, 'the pass over what the messages say of their writers has not ended', 'the release directly before this one',
   not exists (select from public.release_pass_receipts where pass = 'moved-post-writers-copy' and completed_at >
     coalesce((select applied_at from public.schema_migrations where version = 20261230200110), '-infinity'))),
  (3, 'the key fill stands between the messages and their comments',
   case when fill.waits then 'the key fill, which waits until somebody starts it' else 'the key fill' end,
   fill.began and not fill.ended)
) refusal (place, state, ends_first, holds)
where refusal.holds and exists (select from public.messages)
order by refusal.place
  ) refused;
  if refusals is not null then
    raise exception 'the rules that read messages stay, and nothing has changed: %', refusals;
  end if;
end
$refusal$;

-- A step that walks a table which goes has ended. started_at says whether the fill has begun, so it is set only where the fill
-- has started another step. A step with two equal times is no start: a migration wrote it with its table, already ended. The
-- build before passes over a step whose table is gone only if that step has both times.
insert into public.key_fills (table_name, started_at, done_at)
select step, case when exists (select from public.key_fills where started_at is not null and done_at is distinct from started_at) then now() end, now()
from unnest(array['message_block_state', 'message_blocks', 'message_deliveries', 'message_deliveries_error_author',
  'message_deliveries_error_receipts', 'message_send_request_keys', 'messages', 'user_agent_thread_dismissed']) step
on conflict (table_name) do update
  set started_at = coalesce(key_fills.started_at, excluded.started_at), done_at = coalesce(key_fills.done_at, excluded.done_at);

-- This step walked the messages and walks the comments from here on. Its place counts the blocks of the table, so it starts again.
update public.key_fills set next_block = 0, stale = 0 where table_name = 'messages_reply_previews' and done_at is null;

-- No step of the fill: the build before opened it for the pass over what the messages say of their writers, which has ended.
insert into public.key_fills (table_name, done_at) values ('moved_post_writers', now())
on conflict (table_name) do update set done_at = coalesce(key_fills.done_at, excluded.done_at);

-- The key fill walks the rows that take their keys from the messages. Until the tables are gone it waits, and no build starts it:
-- the trigger refuses, also after clear-stop. Its text reaches whoever starts the fill, in this build and in the one before.
do $hold$
declare
  begun boolean := exists (select from public.key_fills where started_at is not null and done_at is distinct from started_at);
begin
  if exists (select from public.messages) then
    create function public.key_fill_waits_for_message_tables() returns trigger
    language plpgsql set search_path = pg_catalog, public, pg_temp as $wait$
    begin
      raise exception 'The key fill waits until the message tables are gone. This ends by itself. A fill that is still paused after that needs a new start. Where a message differs from its comment the tables stay: the log of the server names these posts, and store/README.md says how to compare them.';
    end
    $wait$;
    create trigger key_fill_waits_for_message_tables before update of paused on public.key_fill_control
      for each row when (old.paused and not new.paused) execute function public.key_fill_waits_for_message_tables();
    update public.key_fill_control
       set paused = true, stopped_because = case when begun then 'The key fill ran until 20270102020000_messages_left stopped it. It goes on by itself once the message tables are gone, which happens after the server has found each message in its comment. After clear-stop it stays paused.' end
     where not paused and (not begun
       or exists (select from public.key_fills where done_at is null));
  end if;
end
$hold$;

-- A note that a build before the comments posted names the message alone. The ids are equal.
update public.outbox_role_undelivered_notes set comment_id = message_id where comment_id is null and message_id is not null;

-- What a comment says is no longer written back to its message. The triggers go with the tables.
create or replace function public.delete_message_of_comment() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp as $$
begin
  return null;
end
$$;

create or replace function public.write_message_attempt_of_comment() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp as $$
begin
  return null;
end
$$;

create or replace function public.comment_list_mark_document(document uuid, spec_of text) returns void
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp as $$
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
end
$$;

create or replace function public.embeddings_owner_project_key(p_kind text, p_id text) returns text
language plpgsql stable as $$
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
  elsif p_kind = 'message_block' then
    return (select i.project_key from comments c join issues i on i.key = c.issue_key where c.id = v_uuid);
  elsif p_kind = 'ask_part' then
    return (select coalesce(i.project_key, a.project_key)
              from asks k
              left join issues i on i.key = k.issue_key
              left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
             where k.id = v_uuid);
  end if;
  return null;
end;
$$;

create or replace function public.graph_nodes_question_revisions() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp as $$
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
    elsif kinds[side] in ('comment', 'message') then
      for held in select c.issue_key, c.artifact_id from comments c where c.id::text = ids[side] loop
        perform question_owner_bump(held.issue_key, held.artifact_id);
      end loop;
    end if;
  end loop;
  return null;
end
$$;

create or replace function public.item_blocks_owe() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp as $$
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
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
$$;

create or replace function public.meaning_vectors_owner(p_kind text, p_id text) returns table (owner_id text, project_key text, author_kind text)
language sql stable as $$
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
  select m.id::text, i.project_key, m.author ->> 'kind'
    from owner o join public.comments m on m.id = o.item_id
    join public.issues i on i.key = m.issue_key
   where p_kind = 'message_block' and o.key = 'message/' || m.id::text and m.deleted_at is null
  union all
  select k.id::text, coalesce(i.project_key, a.project_key), k.author ->> 'kind'
    from owner o join public.asks k on k.id = o.item_id
    left join public.issues i on i.key = k.issue_key
    left join public.artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
   where p_kind = 'ask_part' and o.key = 'ask/' || k.id::text
     and coalesce(i.project_key, a.project_key) is not null
$$;

create or replace function public.meaning_vectors_owner_changed() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp as $$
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
    for r in select id from public.comments where issue_key = v_issue and moved loop
      perform public.meaning_vectors_sync_owner('message_block', 'message/' || r.id::text);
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
    else
      return null;
  end case;
  if tg_op = 'UPDATE' and v_old_project is not distinct from v_new_project then return null; end if;
  if tg_op = 'INSERT' then
    perform public.meaning_vectors_queue_owner_if_source(v_kind, v_id);
  else
    perform public.meaning_vectors_sync_owner(v_kind, v_id);
  end if;
  return null;
end;
$$;

create or replace function public.meaning_vectors_owner_hidden() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp as $$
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
    else
      return null;
  end case;
  return null;
end;
$$;

create or replace function public.refs_decisions_forms_relay() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp as $$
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
$$;

create or replace function public.refs_one_source_relay() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp as $$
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
$$;

create or replace function public.refs_result_forms_relay() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp as $$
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
$$;

create or replace function public.refs_store_forms_relay() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp as $$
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
$$;

create or replace function public.dispatch_search_items_statement(mode text, index_name text, by_items boolean, by_ids boolean) returns text
language plpgsql immutable parallel safe
set search_path = pg_catalog, public, pg_temp as $$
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

create or replace function public.dispatch_search_items_terms(items tid[], fingerprint text, credential jsonb) returns table (kind text, id text, lexemes text[], counts integer[], length integer, stamp text)
language plpgsql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan as $$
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

create or replace function public.dispatch_conversation_first(kind text, post uuid) returns uuid
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp
begin atomic
    with recursive written as (
        select asked.id, asked.reply_to as answers from public.comments asked where $1 in ('comment', 'message') and asked.id = $2
        union all
        select answered.id, answered.reply_to from written join public.comments answered on answered.id = written.answers
    )
    select written.id from written where written.answers is null;
end;

-- The rules as RowSecurityMessagesLeftSQL renders them.
create or replace function public.broadcasts_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.broadcasts%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
  awaited boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_exists boolean := false;
source_fact_1_exists boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_3_values text[] := '{}'::text[];
source_fact_4_required boolean := false; source_fact_4_parties text[] := '{}'::text[];
source_fact_5_required boolean := false; source_fact_5_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := (new.author is distinct from old.author or new.body is distinct from old.body or new.writer_origin is distinct from old.writer_origin or new.writer_person is distinct from old.writer_person or new.writer_project is distinct from old.writer_project or new.writer_recorded is distinct from old.writer_recorded); copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if tg_op = 'INSERT' or replacing then
  new.writer_origin := null;
  if nullif(current_setting('dispatch.viewer_open', true), '') is not null then
    new.writer_project := public.dispatch_viewer_project();
    new.writer_person := public.dispatch_viewer_person();
    new.writer_recorded := true;
  else
    new.writer_project := (t.author)->>'project';
    new.writer_person := case when (t.author)->>'kind' = 'user' then (t.author)->>'id' end;
    new.writer_recorded := false;
  end if;
else
  new.writer_origin := old.writer_origin;
end if;
t := new;
if tg_op = 'INSERT' or replacing or was_unfilled or new.writer_project_known is null then
  select * into recorded_writer from public.dispatch_writer_keys((t.author)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text, (null::text)::text, t.writer_origin);
  awaited := recorded_writer.awaited;
end if;
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := recorded_writer.writer_project;
  new.writer_project_known := recorded_writer.writer_project_known;
  new.recipient_project := recorded_writer.recipient_project;
end if;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) then
if (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
    perform 1 from public.comments p where (p.broadcast_id = t.id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.broadcast_id = t.id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or p.project_key = '!'), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_exists, source_fact_1_exists, source_fact_2_values, source_fact_3_values, source_fact_4_required, source_fact_4_parties, source_fact_5_required, source_fact_5_parties;
end if;
end if;
copy_pending := ('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (true) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (not source_fact_0_exists and not source_fact_1_exists) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (true) or copy_pending then
  if exists (select from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists))) and not (exists (select from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 1 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists))) and not (exists (select from (select null::text as project where false union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 1 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
t.project_key := old.project_key;
t.owner := old.owner;
t.parties := old.parties;
t.writer_decides := old.writer_decides;
t.writer_origin := old.writer_origin;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists))) and not (exists (select from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select null::text as project where false union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 1 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.writer_decides := k.key_writer_decides;
new.writer_origin := k.key_writer_origin;
if awaited and (new.project_key is null or new.writer_decides) and current_setting('dispatch.key_fill', true) is distinct from 'broadcasts' then
  if not exists (select from public.key_fills fill where fill.table_name = 'broadcasts' and fill.started_at is not null) then
    new.project_key := null;
    new.writer_decides := null;
    new.owner := null;
    new.parties := null;
    if (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text like 'session:_%' then new.writer_origin := 'conversation'; end if;
  end if;
end if;
return new;
end
$$;
revoke all on function public.broadcasts_row_security_stamp() from public;
create or replace function public.comment_deliveries_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.comment_deliveries%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
  awaited boolean := false; error_project text;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_exists boolean := false;
source_fact_1_exists boolean := false;
source_fact_2_present boolean := false; source_fact_2_project text; source_fact_2_owner text; source_fact_2_parties text[];
source_fact_3_values text[] := '{}'::text[];
source_fact_4_required boolean := false; source_fact_4_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := (new.comment_id is distinct from old.comment_id); copy_replacing := (new.comment_id is distinct from old.comment_id); was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null or old.project_key = '!'; end if;
t := new;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.comment_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.comments p where (p.id = t.comment_id) order by p.created_at, p.id for key share;
  end if;
  select true, coalesce((((p.project_key is null and p.owner is null) or p.target_project_keys is null) or p.project_key = '!'), false), coalesce((((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), false), true, (p.project_key)::text, (p.owner)::text, (p.parties)::text[], array(select (unnest(p.target_project_keys))::text), coalesce((p.target_owner_required), false), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_exists, source_fact_1_exists, source_fact_2_present, source_fact_2_project, source_fact_2_owner, source_fact_2_parties, source_fact_3_values, source_fact_4_required, source_fact_4_parties from public.comments p where (p.id = t.comment_id);
  if not found then source_0_present := false; source_fact_0_exists := false; source_fact_1_exists := false; source_fact_2_present := false; source_fact_3_values := '{}'::text[]; source_fact_4_required := false; source_fact_4_parties := '{}'::text[]; end if;
end if;
end if;
copy_pending := ('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select unnest(source_fact_3_values) as project) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (not source_fact_0_exists and not source_fact_1_exists and not ((t.comment_id is not null) and not source_0_present)) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) or copy_pending then
  if exists (select from (select source_fact_4_parties as parties where source_fact_4_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_4_parties as parties where source_fact_4_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_4_parties as parties where source_fact_4_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if new.error is not null and (was_unfilled or (tg_op = 'INSERT' or new.error is distinct from old.error or new.error_author is distinct from old.error_author)) then
  select coalesce(credential.project, case when held.placed_by_broker then held.project_key end), coalesce(credential.project is null and named.id <> '' and held.project_key is null, false)
  into error_project, awaited from (select (select p.key from public.projects p where p.key = coalesce(case when (tg_op = 'INSERT' or new.error is distinct from old.error or new.error_author is distinct from old.error_author) then public.dispatch_viewer_project() end, new.error_author ->> 'project')) as project) credential
  cross join (select case when new.error_author ->> 'kind' = 'session' then new.error_author ->> 'id' end as id) named left join public.agent_sessions held on held.id = named.id;
  new.copied_project_keys := coalesce((select array_agg(distinct project order by project) from unnest(new.copied_project_keys || array[coalesce(error_project, '')]) project where project is distinct from ''), '{}');
  t := new;
end if;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not ((t.comment_id is not null) and not source_0_present)))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_2_project)::text as project, (source_fact_2_owner)::text as owner, (source_fact_2_parties)::text[] as parties where source_fact_2_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.comment_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not ((t.comment_id is not null) and not source_0_present)))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_3_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_3_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_4_parties as parties where source_fact_4_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_4_parties as parties where source_fact_4_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_4_parties as parties where source_fact_4_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_2_project)::text as project, (source_fact_2_owner)::text as owner, (source_fact_2_parties)::text[] as parties where source_fact_2_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.comment_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
t.project_key := old.project_key;
t.owner := old.owner;
t.parties := old.parties;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not ((t.comment_id is not null) and not source_0_present)))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.comment_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
if awaited and current_setting('dispatch.key_fill', true) is distinct from 'comment_deliveries' then
  if not exists (select from public.key_fills fill where fill.table_name = 'comment_deliveries' and fill.started_at is not null) then
    new.target_project_keys := null;
  end if;
end if;
return new;
end
$$;
revoke all on function public.comment_deliveries_row_security_stamp() from public;
create or replace function public.delivery_intents_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.delivery_intents%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_exists boolean := false;
source_fact_2_exists boolean := false;
source_fact_4_present boolean := false; source_fact_4_project text; source_fact_4_owner text; source_fact_4_parties text[];
source_fact_6_values text[] := '{}'::text[];
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_1_present boolean := false;
source_fact_1_exists boolean := false;
source_fact_3_exists boolean := false;
source_fact_5_present boolean := false; source_fact_5_project text; source_fact_5_owner text; source_fact_5_parties text[];
source_fact_7_values text[] := '{}'::text[];
source_fact_9_required boolean := false; source_fact_9_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := (new.post_kind is distinct from old.post_kind or new.post_id is distinct from old.post_id); copy_replacing := (new.post_kind is distinct from old.post_kind or new.post_id is distinct from old.post_id); was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null or old.project_key = '!'; end if;
t := new;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.post_id is distinct from old.post_id or new.post_kind is distinct from old.post_kind) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.post_kind = 'comment') and (t.post_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.post_id is distinct from old.post_id or new.post_kind is distinct from old.post_kind) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.comments p where (p.id = t.post_id) order by p.created_at, p.id for key share;
  end if;
  select true, coalesce((((p.project_key is null and p.owner is null) or p.target_project_keys is null) or p.project_key = '!'), false), coalesce((((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), false), true, (p.project_key)::text, (p.owner)::text, (p.parties)::text[], array(select (unnest(p.target_project_keys))::text), coalesce((p.target_owner_required), false), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_exists, source_fact_2_exists, source_fact_4_present, source_fact_4_project, source_fact_4_owner, source_fact_4_parties, source_fact_6_values, source_fact_8_required, source_fact_8_parties from public.comments p where (p.id = t.post_id);
  if not found then source_0_present := false; source_fact_0_exists := false; source_fact_2_exists := false; source_fact_4_present := false; source_fact_6_values := '{}'::text[]; source_fact_8_required := false; source_fact_8_parties := '{}'::text[]; end if;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.post_id is distinct from old.post_id or new.post_kind is distinct from old.post_kind) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.post_kind in ('message', 'broadcast')) and (t.post_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.post_id is distinct from old.post_id or new.post_kind is distinct from old.post_kind) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.comments p where (p.id = t.post_id) order by p.created_at, p.id for key share;
  end if;
  select true, coalesce((((p.project_key is null and p.owner is null) or p.target_project_keys is null) or p.project_key = '!'), false), coalesce((((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), false), true, (p.project_key)::text, (p.owner)::text, (p.parties)::text[], array(select (unnest(p.target_project_keys))::text), coalesce((p.target_owner_required), false), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_1_present, source_fact_1_exists, source_fact_3_exists, source_fact_5_present, source_fact_5_project, source_fact_5_owner, source_fact_5_parties, source_fact_7_values, source_fact_9_required, source_fact_9_parties from public.comments p where (p.id = t.post_id);
  if not found then source_1_present := false; source_fact_1_exists := false; source_fact_3_exists := false; source_fact_5_present := false; source_fact_7_values := '{}'::text[]; source_fact_9_required := false; source_fact_9_parties := '{}'::text[]; end if;
end if;
end if;
copy_pending := ('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_2_exists and not source_fact_3_exists and not ((t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present)) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) or copy_pending then
  if exists (select from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_2_exists and not source_fact_3_exists and not ((t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present)))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_4_project)::text as project, (source_fact_4_owner)::text as owner, (source_fact_4_parties)::text[] as parties where source_fact_4_present union all select 1 as place, (source_fact_5_project)::text as project, (source_fact_5_owner)::text as owner, (source_fact_5_parties)::text[] as parties where source_fact_5_present union all select 2 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_2_exists and not source_fact_3_exists and not ((t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present)))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_8_parties as parties where source_fact_8_required union all select source_fact_9_parties as parties where source_fact_9_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_4_project)::text as project, (source_fact_4_owner)::text as owner, (source_fact_4_parties)::text[] as parties where source_fact_4_present union all select 1 as place, (source_fact_5_project)::text as project, (source_fact_5_owner)::text as owner, (source_fact_5_parties)::text[] as parties where source_fact_5_present union all select 2 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
t.project_key := old.project_key;
t.owner := old.owner;
t.parties := old.parties;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_2_exists and not source_fact_3_exists and not ((t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present)))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 1 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 2 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.delivery_intents_row_security_stamp() from public;
create or replace function public.embedding_window_states_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.embedding_window_states%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
marked_nobody boolean := false;
source_0_present boolean := false;
source_fact_1_exists boolean := false;
source_fact_6_present boolean := false; source_fact_6_project text; source_fact_6_owner text; source_fact_6_parties text[];
source_1_present boolean := false;
source_fact_2_exists boolean := false;
source_fact_7_present boolean := false; source_fact_7_project text; source_fact_7_owner text; source_fact_7_parties text[];
source_2_present boolean := false;
source_fact_4_exists boolean := false;
source_fact_9_present boolean := false; source_fact_9_project text; source_fact_9_owner text; source_fact_9_parties text[];
source_3_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_5_required boolean := false; source_fact_5_parties text[] := '{}'::text[];
source_fact_8_present boolean := false; source_fact_8_project text; source_fact_8_owner text; source_fact_8_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
marked_nobody := coalesce((not (exists (select from public.issues p where t.kind = 'issue' and p.key = t.owner_key) or exists (select from public.artifacts p where t.kind = 'document_block' and p.id::text = split_part(t.owner_key, '#', 1)) or exists (select from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2)) or exists (select from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2)))), false);
t := new;
t := new;
if true then
if (t.kind = 'issue') and (t.owner_key) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.owner_key) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_6.present, false), source_home_6.project, source_home_6.owner, source_home_6.parties into source_0_present, source_fact_1_exists, source_fact_6_present, source_fact_6_project, source_fact_6_owner, source_fact_6_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_6 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.owner_key is distinct from old.owner_key)) then
if (t.kind = 'document_block') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.owner_key is distinct from old.owner_key) then
    perform 1 from public.artifacts p where (p.id::text = split_part(t.owner_key, '#', 1)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id::text = split_part(t.owner_key, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.subject_project is null and p.owner is null), coalesce(source_home_7.present, false), source_home_7.project, source_home_7.owner, source_home_7.parties into source_1_present, source_fact_2_exists, source_fact_7_present, source_fact_7_project, source_fact_7_owner, source_fact_7_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_7 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.owner_key is distinct from old.owner_key)) then
if (t.kind = 'ask_part') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.owner_key is distinct from old.owner_key) then
    perform 1 from public.asks p where (p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_9.present, false), source_home_9.project, source_home_9.owner, source_home_9.parties into source_2_present, source_fact_4_exists, source_fact_9_present, source_fact_9_project, source_fact_9_owner, source_fact_9_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_9 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.owner_key is distinct from old.owner_key)) then
if (t.kind = 'comment_block') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.owner_key is distinct from old.owner_key) then
    perform 1 from public.comments p where (p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_8.present, false), source_home_8.project, source_home_8.owner, source_home_8.parties into source_3_present, source_fact_0_values, source_fact_3_exists, source_fact_5_required, source_fact_5_parties, source_fact_8_present, source_fact_8_project, source_fact_8_owner, source_fact_8_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_8 on true;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select null::text as project where false) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_1_exists and not source_fact_2_exists and not source_fact_3_exists and not source_fact_4_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (marked_nobody) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (marked_nobody) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_6_project)::text as project, (source_fact_6_owner)::text as owner, (source_fact_6_parties)::text[] as parties where source_fact_6_present union all select 1 as place, (source_fact_7_project)::text as project, (source_fact_7_owner)::text as owner, (source_fact_7_parties)::text[] as parties where source_fact_7_present union all select 2 as place, (source_fact_8_project)::text as project, (source_fact_8_owner)::text as owner, (source_fact_8_parties)::text[] as parties where source_fact_8_present union all select 3 as place, (source_fact_9_project)::text as project, (source_fact_9_owner)::text as owner, (source_fact_9_parties)::text[] as parties where source_fact_9_present union all select 4 as place, (null::text)::text as project, ('deployment')::text as owner, (array(select distinct person from unnest(array[('deployment')::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.embedding_window_states_row_security_stamp() from public;
create or replace function public.embeddings_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.embeddings%rowtype;
begin
<<plain>>
declare
  own_project text;
  target_project text;
  source_project text;
  source_plain boolean;
begin
  exit plain when tg_op <> 'INSERT' or new.copied_project_keys is not null or new.copied_owner_required is not null or new.copied_parties is not null;
  t := new;
  if ((t.kind = 'issue')) then
  select p.project_key, p.project_key <> '' into source_project, source_plain from public.issues p where (p.key = t.id);
  exit plain when source_plain is not true or source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  end if;
  if ((t.kind = 'document_block')) then
  perform 1 from public.artifacts p where (p.id::text = split_part(t.id, '#', 1)) order by p.id for key share;
  select p.subject_project, p.subject_project <> '' and count(*) over () = 1 and p.owner is null into source_project, source_plain from public.artifacts p where (p.id::text = split_part(t.id, '#', 1));
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'embeddings' and fill.started_at is not null) then
      new.subject_project := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  end if;
  if ((t.kind = 'ask_part')) then
  perform 1 from public.asks p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 into source_project, source_plain from public.asks p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2));
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'embeddings' and fill.started_at is not null) then
      new.subject_project := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  end if;
  if ((t.kind = 'comment_block')) then
  perform 1 from public.comments p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  select p.project_key, p.project_key <> '' and count(*) over () = 1 and p.owner is null and p.target_project_keys = '{}' and not p.target_owner_required into source_project, source_plain from public.comments p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2));
  if found and source_project is null and source_plain is null then
    if not exists (select from public.key_fills fill where fill.table_name = 'embeddings' and fill.started_at is not null) then
      new.subject_project := null;
      new.owner := null;
      new.parties := null;
      new.target_project_keys := null;
      new.target_owner_required := null;
      new.target_parties := null;
      return new;
    end if;
  end if;
  exit plain when source_plain is not true or source_project <> coalesce(own_project, source_project);
  own_project := source_project;
  end if;
  exit plain when own_project is null;
  new.subject_project := own_project;
  new.owner := null;
  new.parties := null;
  new.target_project_keys := case when target_project is null then '{}'::text[] else array[target_project] end;
  new.target_owner_required := false;
  new.target_parties := '{}'::text[];
  new.copied_project_keys := '{}'::text[];
  new.copied_owner_required := false;
  new.copied_parties := '{}'::text[];
  return new;
end plain;
declare
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
marked_nobody boolean := false;
source_0_present boolean := false;
source_fact_1_exists boolean := false;
source_fact_6_present boolean := false; source_fact_6_project text; source_fact_6_owner text; source_fact_6_parties text[];
source_1_present boolean := false;
source_fact_2_exists boolean := false;
source_fact_7_present boolean := false; source_fact_7_project text; source_fact_7_owner text; source_fact_7_parties text[];
source_2_present boolean := false;
source_fact_4_exists boolean := false;
source_fact_9_present boolean := false; source_fact_9_project text; source_fact_9_owner text; source_fact_9_parties text[];
source_3_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_5_required boolean := false; source_fact_5_parties text[] := '{}'::text[];
source_fact_8_present boolean := false; source_fact_8_project text; source_fact_8_owner text; source_fact_8_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.subject_project is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
marked_nobody := coalesce((not (exists (select from public.issues p where t.kind = 'issue' and p.key = t.id) or exists (select from public.artifacts p where t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1)) or exists (select from public.comments p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) or exists (select from public.asks p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)))), false);
t := new;
t := new;
if true then
if (t.kind = 'issue') and (t.id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.id) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_6.present, false), source_home_6.project, source_home_6.owner, source_home_6.parties into source_0_present, source_fact_1_exists, source_fact_6_present, source_fact_6_project, source_fact_6_owner, source_fact_6_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_6 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'document_block') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.artifacts p where (p.id::text = split_part(t.id, '#', 1)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id::text = split_part(t.id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.subject_project is null and p.owner is null), coalesce(source_home_7.present, false), source_home_7.project, source_home_7.owner, source_home_7.parties into source_1_present, source_fact_2_exists, source_fact_7_present, source_fact_7_project, source_fact_7_owner, source_fact_7_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_7 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'ask_part') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.asks p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_9.present, false), source_home_9.project, source_home_9.owner, source_home_9.parties into source_2_present, source_fact_4_exists, source_fact_9_present, source_fact_9_project, source_fact_9_owner, source_fact_9_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_9 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'comment_block') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.comments p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = split_part(split_part(t.id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_8.present, false), source_home_8.project, source_home_8.owner, source_home_8.parties into source_3_present, source_fact_0_values, source_fact_3_exists, source_fact_5_required, source_fact_5_parties, source_fact_8_present, source_fact_8_project, source_fact_8_owner, source_fact_8_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_8 on true;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select null::text as project where false) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_1_exists and not source_fact_2_exists and not source_fact_3_exists and not source_fact_4_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (marked_nobody) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (marked_nobody) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_6_project)::text as project, (source_fact_6_owner)::text as owner, (source_fact_6_parties)::text[] as parties where source_fact_6_present union all select 1 as place, (source_fact_7_project)::text as project, (source_fact_7_owner)::text as owner, (source_fact_7_parties)::text[] as parties where source_fact_7_present union all select 2 as place, (source_fact_8_project)::text as project, (source_fact_8_owner)::text as owner, (source_fact_8_parties)::text[] as parties where source_fact_8_present union all select 3 as place, (source_fact_9_project)::text as project, (source_fact_9_owner)::text as owner, (source_fact_9_parties)::text[] as parties where source_fact_9_present union all select 4 as place, (null::text)::text as project, ('deployment')::text as owner, (array(select distinct person from unnest(array[('deployment')::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.subject_project := k.key_subject_project;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end;
end
$$;
revoke all on function public.embeddings_row_security_stamp() from public;
create or replace function public.events_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.events%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
  awaited boolean := false;
source_scan boolean;
marked_every_project boolean := false;
source_0_present boolean := false;
source_fact_9_exists boolean := false;
source_fact_31_present boolean := false; source_fact_31_project text; source_fact_31_owner text; source_fact_31_parties text[];
source_1_present boolean := false;
source_fact_7_exists boolean := false;
source_fact_29_present boolean := false; source_fact_29_project text; source_fact_29_owner text; source_fact_29_parties text[];
source_2_present boolean := false;
source_fact_8_exists boolean := false;
source_fact_30_present boolean := false; source_fact_30_project text; source_fact_30_owner text; source_fact_30_parties text[];
source_3_present boolean := false;
source_fact_10_exists boolean := false;
source_fact_32_present boolean := false; source_fact_32_project text; source_fact_32_owner text; source_fact_32_parties text[];
source_4_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_5_present boolean := false;
source_fact_18_exists boolean := false;
source_fact_40_values text[] := '{}'::text[];
source_6_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_2_exists boolean := false;
source_fact_24_exists boolean := false;
source_fact_25_required boolean := false; source_fact_25_parties text[] := '{}'::text[];
source_7_present boolean := false;
source_fact_12_exists boolean := false;
source_fact_34_present boolean := false; source_fact_34_project text; source_fact_34_owner text; source_fact_34_parties text[];
source_8_present boolean := false;
source_fact_11_exists boolean := false;
source_fact_33_present boolean := false; source_fact_33_project text; source_fact_33_owner text; source_fact_33_parties text[];
source_9_present boolean := false;
source_fact_4_exists boolean := false;
source_fact_26_present boolean := false; source_fact_26_project text; source_fact_26_owner text; source_fact_26_parties text[];
source_10_present boolean := false;
source_fact_5_exists boolean := false;
source_fact_21_exists boolean := false;
source_fact_27_present boolean := false; source_fact_27_project text; source_fact_27_owner text; source_fact_27_parties text[];
source_fact_43_values text[] := '{}'::text[];
source_fact_51_required boolean := false; source_fact_51_parties text[] := '{}'::text[];
source_11_present boolean := false;
source_fact_6_exists boolean := false;
source_fact_13_exists boolean := false;
source_fact_28_present boolean := false; source_fact_28_project text; source_fact_28_owner text; source_fact_28_parties text[];
source_fact_35_values text[] := '{}'::text[];
source_fact_46_required boolean := false; source_fact_46_parties text[] := '{}'::text[];
source_12_present boolean := false;
source_fact_22_exists boolean := false;
source_fact_23_exists boolean := false;
source_fact_44_values text[] := '{}'::text[];
source_fact_45_values text[] := '{}'::text[];
source_fact_52_required boolean := false; source_fact_52_parties text[] := '{}'::text[];
source_fact_53_required boolean := false; source_fact_53_parties text[] := '{}'::text[];
source_13_present boolean := false;
source_fact_14_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_36_values text[] := '{}'::text[];
source_fact_37_values text[] := '{}'::text[];
source_fact_47_required boolean := false; source_fact_47_parties text[] := '{}'::text[];
source_14_present boolean := false;
source_fact_16_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_38_values text[] := '{}'::text[];
source_fact_39_values text[] := '{}'::text[];
source_fact_48_required boolean := false; source_fact_48_parties text[] := '{}'::text[];
source_15_present boolean := false;
source_fact_19_exists boolean := false;
source_fact_41_values text[] := '{}'::text[];
source_fact_49_required boolean := false; source_fact_49_parties text[] := '{}'::text[];
source_16_present boolean := false;
source_fact_20_exists boolean := false;
source_fact_42_values text[] := '{}'::text[];
source_fact_50_required boolean := false; source_fact_50_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := (new.actor is distinct from old.actor or new.payload is distinct from old.payload or new.type is distinct from old.type or new.issue_key is distinct from old.issue_key or new.artifact_id is distinct from old.artifact_id or new.project_key is distinct from old.project_key or new.writer_origin is distinct from old.writer_origin or new.writer_person is distinct from old.writer_person or new.writer_project is distinct from old.writer_project or new.writer_recorded is distinct from old.writer_recorded); copy_replacing := false; was_unfilled := (old.subject_project is null and old.owner is null) or old.target_project_keys is null or old.subject_project = '!'; end if;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) and (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) then
  perform 1 from public.agent_sessions named where named.id = (t.payload ->> 'session_id') for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext((t.payload ->> 'session_id')));
  end if;
end if;
t := new;
marked_every_project := coalesce((t.type = 'role.undelivered' or t.issue_key is null and t.artifact_id is null and t.project_key is null and t.type <> all (array['access_group.changed', 'check_in.reminded', 'github_repository.invalidated', 'message.accepted', 'message.answered', 'message.created', 'message.deleted', 'message.delivery', 'message.edited', 'message.withdrawn', 'milestone.recorded', 'plan.recorded', 'priority.updated', 'references.published', 'step.recorded', 'user_agent_state.updated', 'comment.answered', 'comment.created', 'comment.deleted', 'comment.delivery', 'comment.edited', 'comment.accepted', 'comment.withdrawn']) or t.type <> all (array['access_group.changed', 'architecture.sync_failed', 'architecture.synced', 'artifact.approved', 'artifact.changes_requested', 'artifact.created', 'artifact.human_edited', 'artifact.removed', 'artifact.renamed', 'artifact.restored', 'artifact.version', 'ask.anchor_refreshed', 'ask.answered', 'ask.asked_of', 'ask.edited', 'ask.follower_added', 'ask.follower_removed', 'ask.handed_back', 'ask.opened', 'ask.resolved', 'ask.rewrite_failed', 'ask.rewriting', 'block.invalid', 'block.repaired', 'check.state_changed', 'check_in.changed', 'check_in.reminded', 'child.added', 'child.removed', 'child.status', 'comment.accepted', 'comment.anchor_refreshed', 'comment.answered', 'comment.created', 'comment.deleted', 'comment.delivery', 'comment.edited', 'comment.reopened', 'comment.resolved', 'comment.withdrawn', 'controller.feed', 'decision.kept', 'deploy.recorded', 'deploy.written', 'document.retired', 'github_repository.invalidated', 'handoff.recorded', 'issue.claimed', 'issue.closed', 'issue.created', 'issue.deployed', 'issue.eligibility_changed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed', 'issue.released', 'issue.role_failed', 'issue.role_holders_changed', 'issue.stopped', 'issue.updated', 'merge_bot.group_recorded', 'merge_window.stack_lending_changed', 'message.accepted', 'message.answered', 'message.created', 'message.deleted', 'message.delivery', 'message.edited', 'message.withdrawn', 'milestone.recorded', 'node.changed', 'plan.recorded', 'priority.updated', 'project.access_changed', 'project.controller_changed', 'project.created', 'project.updated', 'references.published', 'result.recorded', 'result.retracted', 'result.superseded', 'role.undelivered', 'settings.architecture_source.updated', 'settings.project_default_assignee.updated', 'settings.repo_project.updated', 'settings.spec_source.updated', 'step.recorded', 'subscription.remove_requested', 'subscription.removed', 'suggestion.accepted', 'suggestion.rejected', 'thread.follower_added', 'thread.follower_removed', 'user_agent_state.updated', 'user_state.updated', 'user_thread_state.updated', 'workflow.report.accepted', 'workflow.task.changed', 'workflow.wait.acknowledged', 'workflow.wait.declared'])), false);
if tg_op = 'UPDATE' and not was_unfilled then was_unfilled := ('*' = any(old.target_project_keys)) and not marked_every_project; end if;
t := new;
t := new;
if tg_op = 'INSERT' or replacing then
  new.writer_origin := null;
  if nullif(current_setting('dispatch.viewer_open', true), '') is not null then
    new.writer_project := public.dispatch_viewer_project();
    new.writer_person := public.dispatch_viewer_person();
    new.writer_recorded := true;
  else
    new.writer_project := (t.actor)->>'project';
    new.writer_person := case when (t.actor)->>'kind' = 'user' then (t.actor)->>'id' end;
    new.writer_recorded := false;
  end if;
else
  new.writer_origin := old.writer_origin;
end if;
t := new;
if tg_op = 'INSERT' or replacing or was_unfilled or new.writer_project_known is null then
  select * into recorded_writer from public.dispatch_writer_keys((t.actor)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.actor ->> 'kind' when 'session' then coalesce('session:' || nullif(t.actor ->> 'id', ''), 'person:' || nullif(t.actor ->> 'owner', ''), 'session:' || (t.actor ->> 'id')) when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text, (null::text)::text, t.writer_origin);
  awaited := recorded_writer.awaited;
end if;
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := recorded_writer.writer_project;
  new.writer_project_known := recorded_writer.writer_project_known;
  new.recipient_project := recorded_writer.recipient_project;
end if;
t := new;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
if (t.project_key) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.project_key) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.key is null), coalesce(source_home_31.present, false), source_home_31.project, source_home_31.owner, source_home_31.parties into source_0_present, source_fact_9_exists, source_fact_31_present, source_fact_31_project, source_fact_31_owner, source_fact_31_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_31 on true;
end if;
end if;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
if (t.type in ('child.added', 'child.status', 'child.removed')) and (t.payload ->> 'child_key') is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.payload ->> 'child_key') order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_29.present, false), source_home_29.project, source_home_29.owner, source_home_29.parties into source_1_present, source_fact_7_exists, source_fact_29_present, source_fact_29_project, source_fact_29_owner, source_fact_29_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_29 on true;
end if;
end if;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
if (t.type in ('step.recorded', 'plan.recorded', 'check_in.reminded', 'milestone.recorded')) and (t.payload ->> 'issue') is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.payload ->> 'issue') order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_30.present, false), source_home_30.project, source_home_30.owner, source_home_30.parties into source_2_present, source_fact_8_exists, source_fact_30_present, source_fact_30_project, source_fact_30_owner, source_fact_30_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_30 on true;
end if;
end if;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
if (t.issue_key) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_32.present, false), source_home_32.project, source_home_32.owner, source_home_32.parties into source_3_present, source_fact_10_exists, source_fact_32_present, source_fact_32_project, source_fact_32_owner, source_fact_32_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_32 on true;
end if;
end if;
if true then
if (t.type in ('child.added', 'child.status', 'child.removed')) and (t.issue_key) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_4_present, source_fact_1_values, source_fact_3_exists;
end if;
end if;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
if (t.type in ('result.recorded', 'result.retracted')) and (t.payload ->> 'issue') is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.payload ->> 'issue') order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), array(select (p.project_key)::text from source_rows p) into source_5_present, source_fact_18_exists, source_fact_40_values;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) then
if (t.type = 'user_agent_state.updated') and ((t.payload ->> 'session_id')) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) then
    perform 1 from public.agent_sessions p where (p.id = (t.payload ->> 'session_id')) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = (t.payload ->> 'session_id')) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_6_present, source_fact_0_values, source_fact_2_exists, source_fact_24_exists, source_fact_25_required, source_fact_25_parties;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.type = 'references.published') and (t.payload ->> 'artifact_id') is not null and (t.payload ->> 'version') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.artifact_versions p where (p.artifact_id::text = t.payload ->> 'artifact_id') and (p.artifact_id = (case when (t.payload ->> 'artifact_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'artifact_id')::uuid end)) and (p.number::text = t.payload ->> 'version') and (p.number = (case when (t.payload ->> 'version') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'version')::bigint end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.artifact_versions p where (p.artifact_id::text = t.payload ->> 'artifact_id') and (p.artifact_id = (case when (t.payload ->> 'artifact_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'artifact_id')::uuid end)) and (p.number::text = t.payload ->> 'version') and (p.number = (case when (t.payload ->> 'version') ~ '^-?[0-9]{1,18}$' then (t.payload ->> 'version')::bigint end)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null and p.owner is null), coalesce(source_home_34.present, false), source_home_34.project, source_home_34.owner, source_home_34.parties into source_7_present, source_fact_12_exists, source_fact_34_present, source_fact_34_project, source_fact_34_owner, source_fact_34_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_34 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) and (p.session_id is null) and (p.project_key is not null) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) and (p.session_id is null) and (p.project_key is not null) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.subject_project is null and p.owner is null), coalesce(source_home_33.present, false), source_home_33.project, source_home_33.owner, source_home_33.parties into source_8_present, source_fact_11_exists, source_fact_33_present, source_fact_33_project, source_fact_33_owner, source_fact_33_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_33 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.type like 'ask.%') and (coalesce(t.payload ->> 'ask_id', t.payload ->> 'id')) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.asks p where (p.id::text = coalesce(t.payload ->> 'ask_id', t.payload ->> 'id')) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = coalesce(t.payload ->> 'ask_id', t.payload ->> 'id')) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null) or p.project_key = '!'), coalesce(source_home_26.present, false), source_home_26.project, source_home_26.owner, source_home_26.parties into source_9_present, source_fact_4_exists, source_fact_26_present, source_fact_26_project, source_fact_26_owner, source_fact_26_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_26 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.type like 'comment.%') and (coalesce(t.payload ->> 'comment_id', t.payload ->> 'id')) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.comments p where (p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id')) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id')) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or p.project_key = '!'), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), coalesce(source_home_27.present, false), source_home_27.project, source_home_27.owner, source_home_27.parties, array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_10_present, source_fact_5_exists, source_fact_21_exists, source_fact_27_present, source_fact_27_project, source_fact_27_owner, source_fact_27_parties, source_fact_43_values, source_fact_51_required, source_fact_51_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_27 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.type like 'message.%') and (coalesce(t.payload ->> 'message_id', t.payload ->> 'id')) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.comments p where (p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or p.project_key = '!'), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), coalesce(source_home_28.present, false), source_home_28.project, source_home_28.owner, source_home_28.parties, array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_11_present, source_fact_6_exists, source_fact_13_exists, source_fact_28_present, source_fact_28_project, source_fact_28_owner, source_fact_28_parties, source_fact_35_values, source_fact_46_required, source_fact_46_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_28 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.type like 'message.%') and (t.payload ->> 'reply_body' <> '') and (t.payload ->> 'in_reply_to') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.comments p where (p.id::text = t.payload ->> 'in_reply_to') and (p.id = (case when (t.payload ->> 'in_reply_to') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'in_reply_to')::uuid end)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = t.payload ->> 'in_reply_to') and (p.id = (case when (t.payload ->> 'in_reply_to') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'in_reply_to')::uuid end)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or p.project_key = '!'), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_12_present, source_fact_22_exists, source_fact_23_exists, source_fact_44_values, source_fact_45_values, source_fact_52_required, source_fact_52_parties, source_fact_53_required, source_fact_53_parties;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.type = 'result.superseded') and (t.payload ->> 'result_id') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.check_results p where (p.id::text = t.payload ->> 'result_id') and (p.id = (case when (t.payload ->> 'result_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'result_id')::uuid end)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.check_results p where (p.id::text = t.payload ->> 'result_id') and (p.id = (case when (t.payload ->> 'result_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'result_id')::uuid end)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where ((p.project_key is null) or p.target_project_keys is null) or p.project_key = '!'), exists (select from source_rows p where ((p.project_key is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_13_present, source_fact_14_exists, source_fact_15_exists, source_fact_36_values, source_fact_37_values, source_fact_47_required, source_fact_47_parties;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.type = 'result.superseded') and (t.payload ->> 'supersedes') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.check_results p where (p.id::text = t.payload ->> 'supersedes') and (p.id = (case when (t.payload ->> 'supersedes') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'supersedes')::uuid end)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.check_results p where (p.id::text = t.payload ->> 'supersedes') and (p.id = (case when (t.payload ->> 'supersedes') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'supersedes')::uuid end)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where ((p.project_key is null) or p.target_project_keys is null) or p.project_key = '!'), exists (select from source_rows p where ((p.project_key is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_14_present, source_fact_16_exists, source_fact_17_exists, source_fact_38_values, source_fact_39_values, source_fact_48_required, source_fact_48_parties;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.type = 'message.delivery') and (t.payload ->> 'message_id') is not null and (t.payload ->> 'attempt') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.comment_deliveries p where (p.comment_id::text = t.payload ->> 'message_id') and (p.comment_id = (case when (t.payload ->> 'message_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'message_id')::uuid end)) and (p.attempt::text = t.payload ->> 'attempt') and (p.target = coalesce((select min(own.target) from public.comment_mentions own where own.comment_id = p.comment_id and own.added_at is null), (select post.answer_target from public.comments post where post.id = p.comment_id))) order by p.comment_id, p.target, p.attempt for key share;
  end if;
  with source_rows as materialized (select p.owner, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comment_deliveries p where (p.comment_id::text = t.payload ->> 'message_id') and (p.comment_id = (case when (t.payload ->> 'message_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'message_id')::uuid end)) and (p.attempt::text = t.payload ->> 'attempt') and (p.target = coalesce((select min(own.target) from public.comment_mentions own where own.comment_id = p.comment_id and own.added_at is null), (select post.answer_target from public.comments post where post.id = p.comment_id))) order by p.comment_id, p.target, p.attempt) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_15_present, source_fact_19_exists, source_fact_41_values, source_fact_49_required, source_fact_49_parties;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.type in ('comment.delivery', 'comment.accepted', 'comment.withdrawn')) and (t.payload ->> 'comment_id') is not null and (t.payload ->> 'attempt') is not null and (t.payload ->> 'target') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or (('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.comment_deliveries p where (p.comment_id::text = t.payload ->> 'comment_id') and (p.comment_id = (case when (t.payload ->> 'comment_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'comment_id')::uuid end)) and (p.attempt::text = t.payload ->> 'attempt') and (p.target = t.payload ->> 'target') order by p.comment_id, p.target, p.attempt for key share;
  end if;
  with source_rows as materialized (select p.owner, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comment_deliveries p where (p.comment_id::text = t.payload ->> 'comment_id') and (p.comment_id = (case when (t.payload ->> 'comment_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.payload ->> 'comment_id')::uuid end)) and (p.attempt::text = t.payload ->> 'attempt') and (p.target = t.payload ->> 'target') order by p.comment_id, p.target, p.attempt) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_16_present, source_fact_20_exists, source_fact_42_values, source_fact_50_required, source_fact_50_parties;
end if;
end if;
copy_pending := ('!' = any(new.target_project_keys) or '*' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select unnest(source_fact_35_values) as project union all select unnest(source_fact_36_values) as project union all select unnest(source_fact_37_values) as project union all select unnest(source_fact_38_values) as project union all select unnest(source_fact_39_values) as project union all select unnest(source_fact_40_values) as project union all select unnest(source_fact_41_values) as project union all select unnest(source_fact_42_values) as project union all select unnest(source_fact_43_values) as project union all select unnest(source_fact_44_values) as project union all select unnest(source_fact_45_values) as project) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not ((t.issue_key is not null) and not source_3_present)) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) or copy_pending then
  if exists (select from (select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select source_fact_50_parties as parties where source_fact_50_required union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select source_fact_50_parties as parties where source_fact_50_required union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select source_fact_50_parties as parties where source_fact_50_required union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not ((t.issue_key is not null) and not source_3_present)))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.issue_key is not null) and not source_3_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.issue_key is not null) and not source_3_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.issue_key is not null) and not source_3_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_24_exists union all select source_fact_25_parties as parties where source_fact_25_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_24_exists union all select source_fact_25_parties as parties where source_fact_25_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_24_exists union all select source_fact_25_parties as parties where source_fact_25_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_26_project)::text as project, (source_fact_26_owner)::text as owner, (source_fact_26_parties)::text[] as parties, (case when source_fact_26_project is null and source_fact_26_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_26_project is null and source_fact_26_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_26_present union all select 1 as place, (source_fact_27_project)::text as project, (source_fact_27_owner)::text as owner, (source_fact_27_parties)::text[] as parties, (case when source_fact_27_project is null and source_fact_27_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_27_project is null and source_fact_27_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_27_present union all select 2 as place, (source_fact_28_project)::text as project, (source_fact_28_owner)::text as owner, (source_fact_28_parties)::text[] as parties, (case when source_fact_28_project is null and source_fact_28_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_28_project is null and source_fact_28_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_28_present union all select 3 as place, (source_fact_29_project)::text as project, (source_fact_29_owner)::text as owner, (source_fact_29_parties)::text[] as parties, (case when source_fact_29_project is null and source_fact_29_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_29_project is null and source_fact_29_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_29_present union all select 4 as place, (source_fact_30_project)::text as project, (source_fact_30_owner)::text as owner, (source_fact_30_parties)::text[] as parties, (case when source_fact_30_project is null and source_fact_30_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_30_project is null and source_fact_30_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_30_present union all select 5 as place, (source_fact_31_project)::text as project, (source_fact_31_owner)::text as owner, (source_fact_31_parties)::text[] as parties, (case when source_fact_31_project is null and source_fact_31_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_31_project is null and source_fact_31_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_31_present union all select 6 as place, (source_fact_32_project)::text as project, (source_fact_32_owner)::text as owner, (source_fact_32_parties)::text[] as parties, (case when source_fact_32_project is null and source_fact_32_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_32_project is null and source_fact_32_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_32_present union all select 7 as place, (source_fact_33_project)::text as project, (source_fact_33_owner)::text as owner, (source_fact_33_parties)::text[] as parties, (case when source_fact_33_project is null and source_fact_33_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_33_project is null and source_fact_33_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_33_present union all select 8 as place, (source_fact_34_project)::text as project, (source_fact_34_owner)::text as owner, (source_fact_34_parties)::text[] as parties, (case when source_fact_34_project is null and source_fact_34_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_34_project is null and source_fact_34_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_34_present union all select 9 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 10 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties, (false)::boolean as writer_decides, ('parent')::text as writer_origin where (t.issue_key is not null) and not source_3_present union all select 11 as place, (null::text)::text as project, (case t.actor ->> 'kind' when 'session' then coalesce('session:' || nullif(t.actor ->> 'id', ''), 'person:' || nullif(t.actor ->> 'owner', ''), 'session:' || (t.actor ->> 'id')) when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.actor ->> 'kind' when 'session' then coalesce('session:' || nullif(t.actor ->> 'id', ''), 'person:' || nullif(t.actor ->> 'owner', ''), 'session:' || (t.actor ->> 'id')) when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not ((t.issue_key is not null) and not source_3_present)))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.issue_key is not null) and not source_3_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_35_values) as project union all select unnest(source_fact_36_values) as project union all select unnest(source_fact_37_values) as project union all select unnest(source_fact_38_values) as project union all select unnest(source_fact_39_values) as project union all select unnest(source_fact_40_values) as project union all select unnest(source_fact_41_values) as project union all select unnest(source_fact_42_values) as project union all select unnest(source_fact_43_values) as project union all select unnest(source_fact_44_values) as project union all select unnest(source_fact_45_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.issue_key is not null) and not source_3_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_35_values) as project union all select unnest(source_fact_36_values) as project union all select unnest(source_fact_37_values) as project union all select unnest(source_fact_38_values) as project union all select unnest(source_fact_39_values) as project union all select unnest(source_fact_40_values) as project union all select unnest(source_fact_41_values) as project union all select unnest(source_fact_42_values) as project union all select unnest(source_fact_43_values) as project union all select unnest(source_fact_44_values) as project union all select unnest(source_fact_45_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.issue_key is not null) and not source_3_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_35_values) as project union all select unnest(source_fact_36_values) as project union all select unnest(source_fact_37_values) as project union all select unnest(source_fact_38_values) as project union all select unnest(source_fact_39_values) as project union all select unnest(source_fact_40_values) as project union all select unnest(source_fact_41_values) as project union all select unnest(source_fact_42_values) as project union all select unnest(source_fact_43_values) as project union all select unnest(source_fact_44_values) as project union all select unnest(source_fact_45_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_24_exists union all select source_fact_25_parties as parties where source_fact_25_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select source_fact_50_parties as parties where source_fact_50_required union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_24_exists union all select source_fact_25_parties as parties where source_fact_25_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select source_fact_50_parties as parties where source_fact_50_required union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_24_exists union all select source_fact_25_parties as parties where source_fact_25_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select source_fact_50_parties as parties where source_fact_50_required union all select source_fact_51_parties as parties where source_fact_51_required union all select source_fact_52_parties as parties where source_fact_52_required union all select source_fact_53_parties as parties where source_fact_53_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_26_project)::text as project, (source_fact_26_owner)::text as owner, (source_fact_26_parties)::text[] as parties, (case when source_fact_26_project is null and source_fact_26_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_26_project is null and source_fact_26_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_26_present union all select 1 as place, (source_fact_27_project)::text as project, (source_fact_27_owner)::text as owner, (source_fact_27_parties)::text[] as parties, (case when source_fact_27_project is null and source_fact_27_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_27_project is null and source_fact_27_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_27_present union all select 2 as place, (source_fact_28_project)::text as project, (source_fact_28_owner)::text as owner, (source_fact_28_parties)::text[] as parties, (case when source_fact_28_project is null and source_fact_28_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_28_project is null and source_fact_28_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_28_present union all select 3 as place, (source_fact_29_project)::text as project, (source_fact_29_owner)::text as owner, (source_fact_29_parties)::text[] as parties, (case when source_fact_29_project is null and source_fact_29_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_29_project is null and source_fact_29_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_29_present union all select 4 as place, (source_fact_30_project)::text as project, (source_fact_30_owner)::text as owner, (source_fact_30_parties)::text[] as parties, (case when source_fact_30_project is null and source_fact_30_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_30_project is null and source_fact_30_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_30_present union all select 5 as place, (source_fact_31_project)::text as project, (source_fact_31_owner)::text as owner, (source_fact_31_parties)::text[] as parties, (case when source_fact_31_project is null and source_fact_31_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_31_project is null and source_fact_31_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_31_present union all select 6 as place, (source_fact_32_project)::text as project, (source_fact_32_owner)::text as owner, (source_fact_32_parties)::text[] as parties, (case when source_fact_32_project is null and source_fact_32_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_32_project is null and source_fact_32_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_32_present union all select 7 as place, (source_fact_33_project)::text as project, (source_fact_33_owner)::text as owner, (source_fact_33_parties)::text[] as parties, (case when source_fact_33_project is null and source_fact_33_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_33_project is null and source_fact_33_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_33_present union all select 8 as place, (source_fact_34_project)::text as project, (source_fact_34_owner)::text as owner, (source_fact_34_parties)::text[] as parties, (case when source_fact_34_project is null and source_fact_34_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_34_project is null and source_fact_34_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_34_present union all select 9 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 10 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties, (false)::boolean as writer_decides, ('parent')::text as writer_origin where (t.issue_key is not null) and not source_3_present union all select 11 as place, (null::text)::text as project, (case t.actor ->> 'kind' when 'session' then coalesce('session:' || nullif(t.actor ->> 'id', ''), 'person:' || nullif(t.actor ->> 'owner', ''), 'session:' || (t.actor ->> 'id')) when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.actor ->> 'kind' when 'session' then coalesce('session:' || nullif(t.actor ->> 'id', ''), 'person:' || nullif(t.actor ->> 'owner', ''), 'session:' || (t.actor ->> 'id')) when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
t.subject_project := old.subject_project;
t.owner := old.owner;
t.parties := old.parties;
t.writer_decides := old.writer_decides;
t.writer_origin := old.writer_origin;
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not ((t.issue_key is not null) and not source_3_present)))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.issue_key is not null) and not source_3_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!') or exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.issue_key is not null) and not source_3_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '*')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '*'::text as project where (marked_every_project) union all select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.issue_key is not null) and not source_3_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_24_exists union all select source_fact_25_parties as parties where source_fact_25_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_24_exists union all select source_fact_25_parties as parties where source_fact_25_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_24_exists union all select source_fact_25_parties as parties where source_fact_25_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 1 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 2 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 3 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 4 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 5 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 6 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 7 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 8 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 9 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 10 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties, (false)::boolean as writer_decides, ('parent')::text as writer_origin where (t.issue_key is not null) and not source_3_present union all select 11 as place, (null::text)::text as project, (case t.actor ->> 'kind' when 'session' then coalesce('session:' || nullif(t.actor ->> 'id', ''), 'person:' || nullif(t.actor ->> 'owner', ''), 'session:' || (t.actor ->> 'id')) when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.actor ->> 'kind' when 'session' then coalesce('session:' || nullif(t.actor ->> 'id', ''), 'person:' || nullif(t.actor ->> 'owner', ''), 'session:' || (t.actor ->> 'id')) when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.subject_project := k.key_subject_project;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.writer_decides := k.key_writer_decides;
new.writer_origin := k.key_writer_origin;
if awaited and (new.subject_project is null or new.writer_decides) and current_setting('dispatch.key_fill', true) is distinct from 'events' then
  if not exists (select from public.key_fills fill where fill.table_name = 'events' and fill.started_at is not null) then
    new.subject_project := null;
    new.writer_decides := null;
    new.owner := null;
    new.parties := null;
    if (case t.actor ->> 'kind' when 'session' then coalesce('session:' || nullif(t.actor ->> 'id', ''), 'person:' || nullif(t.actor ->> 'owner', ''), 'session:' || (t.actor ->> 'id')) when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text like 'session:_%' then new.writer_origin := 'conversation'; end if;
  end if;
end if;
return new;
end
$$;
revoke all on function public.events_row_security_stamp() from public;
create or replace function public.going_events_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.going_events%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_8_exists boolean := false;
source_fact_14_exists boolean := false;
source_1_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_15_exists boolean := false;
source_fact_25_required boolean := false; source_fact_25_parties text[] := '{}'::text[];
source_2_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_21_exists boolean := false;
source_3_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_4_values text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_16_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_26_required boolean := false; source_fact_26_parties text[] := '{}'::text[];
source_fact_27_required boolean := false; source_fact_27_parties text[] := '{}'::text[];
source_4_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_7_values text[] := '{}'::text[];
source_fact_12_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_22_exists boolean := false;
source_fact_23_exists boolean := false;
source_fact_28_required boolean := false; source_fact_28_parties text[] := '{}'::text[];
source_fact_29_required boolean := false; source_fact_29_parties text[] := '{}'::text[];
source_5_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_13_exists boolean := false;
source_fact_24_required boolean := false; source_fact_24_parties text[] := '{}'::text[];
source_fact_30_present boolean := false; source_fact_30_project text; source_fact_30_owner text; source_fact_30_parties text[];

begin
if tg_op = 'UPDATE' then replacing := (new.request_id is distinct from old.request_id or new.name is distinct from old.name or new.data is distinct from old.data); copy_replacing := (new.name is distinct from old.name or new.data -> 'kind' is distinct from old.data -> 'kind' or new.data -> 'id' is distinct from old.data -> 'id'); was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
if tg_op = 'UPDATE' and copy_replacing then
  new.copied_project_keys := null;
  new.copied_owner_required := null;
  new.copied_parties := null;
end if;
t := new;
t := new;
if true then
if (t.name = 'item') and ((t.data ->> 'kind') = 'issue') and ((t.data ->> 'id')) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = (t.data ->> 'id')) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p), exists (select from source_rows p where p.project_key is null) into source_0_present, source_fact_1_values, source_fact_8_exists, source_fact_14_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.data is distinct from old.data or new.name is distinct from old.name) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) then
if (t.name = 'item') and ((t.data ->> 'kind') = 'document') and ((t.data ->> 'id')) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.data is distinct from old.data or new.name is distinct from old.name) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
    perform 1 from public.artifacts p where (p.id::text = (t.data ->> 'id')) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id::text = (t.data ->> 'id')) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_1_present, source_fact_2_values, source_fact_9_exists, source_fact_15_exists, source_fact_25_required, source_fact_25_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.data is distinct from old.data or new.name is distinct from old.name) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) then
if (t.name = 'item') and ((t.data ->> 'kind') = 'ask') and ((t.data ->> 'id')) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.data is distinct from old.data or new.name is distinct from old.name) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
    perform 1 from public.asks p where (p.id::text = (t.data ->> 'id')) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = (t.data ->> 'id')) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p), exists (select from source_rows p where p.project_key is null), exists (select from source_rows p where (p.project_key is null) or p.project_key = '!') into source_2_present, source_fact_5_values, source_fact_11_exists, source_fact_17_exists, source_fact_21_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.data is distinct from old.data or new.name is distinct from old.name) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) then
if (t.name = 'item') and ((t.data ->> 'kind') = 'comment') and ((t.data ->> 'id')) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.data is distinct from old.data or new.name is distinct from old.name) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
    perform 1 from public.comments p where (p.id::text = (t.data ->> 'id')) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = (t.data ->> 'id')) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or p.project_key = '!'), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_3_values, source_fact_4_values, source_fact_10_exists, source_fact_16_exists, source_fact_19_exists, source_fact_20_exists, source_fact_26_required, source_fact_26_parties, source_fact_27_required, source_fact_27_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.data is distinct from old.data or new.name is distinct from old.name) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) then
if (t.name = 'item') and ((t.data ->> 'kind') = 'message') and ((t.data ->> 'id')) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.data is distinct from old.data or new.name is distinct from old.name) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
    perform 1 from public.comments p where (p.id::text = (t.data ->> 'id')) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = (t.data ->> 'id')) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or p.project_key = '!'), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_4_present, source_fact_6_values, source_fact_7_values, source_fact_12_exists, source_fact_18_exists, source_fact_22_exists, source_fact_23_exists, source_fact_28_required, source_fact_28_parties, source_fact_29_required, source_fact_29_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.request_id is distinct from old.request_id)) then
if (t.request_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.request_id is distinct from old.request_id) then
    perform 1 from public.going_requests p where (p.id = t.request_id) order by p.id for key share;
  end if;
  select true, array(select (unnest(p.target_project_keys))::text), coalesce(((p.project_key is null and p.owner is null) or p.target_project_keys is null), false), coalesce((p.target_owner_required), false), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), true, (p.project_key)::text, (p.owner)::text, (p.parties)::text[] into source_5_present, source_fact_0_values, source_fact_13_exists, source_fact_24_required, source_fact_24_parties, source_fact_30_present, source_fact_30_project, source_fact_30_owner, source_fact_30_parties from public.going_requests p where (p.id = t.request_id);
  if not found then source_5_present := false; source_fact_0_values := '{}'::text[]; source_fact_13_exists := false; source_fact_24_required := false; source_fact_24_parties := '{}'::text[]; source_fact_30_present := false; end if;
end if;
end if;
copy_pending := ('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not ((not source_fact_14_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_15_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_17_exists and not source_fact_22_exists and not source_fact_23_exists) and (t.name <> 'item' or (source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists))) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) or copy_pending then
  if exists (select from (select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_13_exists and not source_fact_14_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_18_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_14_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_15_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_17_exists and not source_fact_22_exists and not source_fact_23_exists) and (t.name <> 'item' or (source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists))))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select '!'::text as project where (true) and not source_5_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not (t.name <> 'item' or (source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select '!'::text as project where (true) and not source_5_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not (t.name <> 'item' or (source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_30_project)::text as project, (source_fact_30_owner)::text as owner, (source_fact_30_parties)::text[] as parties where source_fact_30_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_5_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_13_exists and not source_fact_14_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_18_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_14_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_15_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_17_exists and not source_fact_22_exists and not source_fact_23_exists) and (t.name <> 'item' or (source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists))))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select '!'::text as project where (true) and not source_5_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not (t.name <> 'item' or (source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists))) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select '!'::text as project where (true) and not source_5_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not (t.name <> 'item' or (source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists))) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_30_project)::text as project, (source_fact_30_owner)::text as owner, (source_fact_30_parties)::text[] as parties where source_fact_30_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_5_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_13_exists and not source_fact_14_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_18_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_14_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_15_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_17_exists and not source_fact_22_exists and not source_fact_23_exists) and (t.name <> 'item' or (source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists))))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select '!'::text as project where (true) and not source_5_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not (t.name <> 'item' or (source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select '!'::text as project where (true) and not source_5_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not (t.name <> 'item' or (source_fact_8_exists or source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_30_project)::text as project, (source_fact_30_owner)::text as owner, (source_fact_30_parties)::text[] as parties where source_fact_30_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_5_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.going_events_row_security_stamp() from public;
create or replace function public.going_request_posts_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.going_request_posts%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_values text[] := '{}'::text[];
source_fact_2_exists boolean := false;
source_fact_3_exists boolean := false;
source_fact_4_exists boolean := false;
source_fact_5_exists boolean := false;
source_fact_6_required boolean := false; source_fact_6_parties text[] := '{}'::text[];
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_1_present boolean := false;
source_fact_8_present boolean := false; source_fact_8_project text; source_fact_8_owner text; source_fact_8_parties text[];

begin
if tg_op = 'UPDATE' then replacing := (new.request_id is distinct from old.request_id or new.comment_id is distinct from old.comment_id); copy_replacing := (new.comment_id is distinct from old.comment_id); was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
if tg_op = 'UPDATE' and copy_replacing then
  new.copied_project_keys := null;
  new.copied_owner_required := null;
  new.copied_parties := null;
end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) then
if (t.comment_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
    perform 1 from public.comments p where (p.id = t.comment_id) order by p.created_at, p.id for key share;
  end if;
  select true, array(select (p.project_key)::text), array(select (unnest(p.target_project_keys))::text), coalesce(((p.project_key is null and p.owner is null) or p.target_project_keys is null), false), coalesce((((p.project_key is null and p.owner is null) or p.target_project_keys is null) or p.project_key = '!'), false), coalesce((((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), false), true, coalesce((p.project_key is null and p.owner is not null), false), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce((p.target_owner_required), false), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_values, source_fact_1_values, source_fact_2_exists, source_fact_3_exists, source_fact_4_exists, source_fact_5_exists, source_fact_6_required, source_fact_6_parties, source_fact_7_required, source_fact_7_parties from public.comments p where (p.id = t.comment_id);
  if not found then source_0_present := false; source_fact_0_values := '{}'::text[]; source_fact_1_values := '{}'::text[]; source_fact_2_exists := false; source_fact_3_exists := false; source_fact_4_exists := false; source_fact_5_exists := false; source_fact_6_required := false; source_fact_6_parties := '{}'::text[]; source_fact_7_required := false; source_fact_7_parties := '{}'::text[]; end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.request_id is distinct from old.request_id)) then
if (t.request_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.request_id is distinct from old.request_id) then
    perform 1 from public.going_requests p where (p.id = t.request_id) order by p.id for key share;
  end if;
  select true, true, (p.project_key)::text, (p.owner)::text, (p.parties)::text[] into source_1_present, source_fact_8_present, source_fact_8_project, source_fact_8_owner, source_fact_8_parties from public.going_requests p where (p.id = t.request_id);
  if not found then source_1_present := false; source_fact_8_present := false; end if;
end if;
end if;
copy_pending := ('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not ((not source_fact_3_exists and not source_fact_4_exists and not ((t.comment_id is not null) and not source_0_present)) and ((source_fact_5_exists))) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) or copy_pending then
  if exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_2_exists and not source_fact_2_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_3_exists and not source_fact_4_exists and not ((t.comment_id is not null) and not source_0_present)) and ((source_fact_5_exists))))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (true) and not source_1_present or (t.comment_id is not null) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (true) and not source_1_present or (t.comment_id is not null) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_8_project)::text as project, (source_fact_8_owner)::text as owner, (source_fact_8_parties)::text[] as parties where source_fact_8_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_1_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_2_exists and not source_fact_2_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_3_exists and not source_fact_4_exists and not ((t.comment_id is not null) and not source_0_present)) and ((source_fact_5_exists))))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (true) and not source_1_present or (t.comment_id is not null) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (true) and not source_1_present or (t.comment_id is not null) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_8_project)::text as project, (source_fact_8_owner)::text as owner, (source_fact_8_parties)::text[] as parties where source_fact_8_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_1_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_2_exists and not source_fact_2_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_3_exists and not source_fact_4_exists and not ((t.comment_id is not null) and not source_0_present)) and ((source_fact_5_exists))))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (true) and not source_1_present or (t.comment_id is not null) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (true) and not source_1_present or (t.comment_id is not null) and not source_0_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_6_parties as parties where source_fact_6_required union all select source_fact_7_parties as parties where source_fact_7_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_8_project)::text as project, (source_fact_8_owner)::text as owner, (source_fact_8_parties)::text[] as parties where source_fact_8_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_1_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.going_request_posts_row_security_stamp() from public;
create or replace function public.going_request_sources_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.going_request_sources%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
marked_nobody boolean := false;
source_0_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_15_exists boolean := false;
source_fact_22_exists boolean := false;
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_9_exists boolean := false;
source_fact_16_exists boolean := false;
source_2_present boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_14_exists boolean := false;
source_fact_21_exists boolean := false;
source_fact_33_exists boolean := false;
source_fact_34_required boolean := false; source_fact_34_parties text[] := '{}'::text[];
source_3_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_10_exists boolean := false;
source_fact_17_exists boolean := false;
source_fact_28_required boolean := false; source_fact_28_parties text[] := '{}'::text[];
source_4_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_12_exists boolean := false;
source_fact_19_exists boolean := false;
source_fact_25_exists boolean := false;
source_5_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_3_values text[] := '{}'::text[];
source_fact_11_exists boolean := false;
source_fact_18_exists boolean := false;
source_fact_23_exists boolean := false;
source_fact_24_exists boolean := false;
source_fact_29_required boolean := false; source_fact_29_parties text[] := '{}'::text[];
source_fact_30_required boolean := false; source_fact_30_parties text[] := '{}'::text[];
source_6_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_6_values text[] := '{}'::text[];
source_fact_13_exists boolean := false;
source_fact_20_exists boolean := false;
source_fact_26_exists boolean := false;
source_fact_27_exists boolean := false;
source_fact_31_required boolean := false; source_fact_31_parties text[] := '{}'::text[];
source_fact_32_required boolean := false; source_fact_32_parties text[] := '{}'::text[];
source_7_present boolean := false;
source_fact_35_present boolean := false; source_fact_35_project text; source_fact_35_owner text; source_fact_35_parties text[];

begin
if tg_op = 'UPDATE' then replacing := (new.request_id is distinct from old.request_id or new.kind is distinct from old.kind or new.item_id is distinct from old.item_id); copy_replacing := (new.kind is distinct from old.kind or new.item_id is distinct from old.item_id); was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
if tg_op = 'UPDATE' and copy_replacing then
  new.copied_project_keys := null;
  new.copied_owner_required := null;
  new.copied_parties := null;
end if;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) and (t.kind = 'session' and t.item_id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.item_id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.item_id));
  end if;
end if;
t := new;
marked_nobody := coalesce((t.kind = 'issue' and not exists (select from public.going_request_sources agent where agent.request_id = t.request_id and agent.kind = 'session')
  and case when t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null
    then exists (select from public.issues held where held.key = t.item_id and held.claimed_by ->> 'kind' = 'session')
    else t.target_project_keys is null or '!' = any(t.target_project_keys) end), false);
if tg_op = 'UPDATE' and not was_unfilled then was_unfilled := ('!' = any(old.target_project_keys)) and not marked_nobody; end if;
if tg_op = 'UPDATE' then
  t.target_project_keys := old.target_project_keys;
  t.copied_project_keys := case when not copy_replacing then old.copied_project_keys end;
elsif new.target_project_keys is null then
  t.copied_project_keys := null;
end if;
t := new;
t := new;
if true then
if (t.kind = 'project') and (t.item_id) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.item_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_8_values, source_fact_15_exists, source_fact_22_exists;
end if;
end if;
if true then
if (t.kind = 'issue') and (t.item_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.item_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p), exists (select from source_rows p where p.project_key is null) into source_1_present, source_fact_0_values, source_fact_9_exists, source_fact_16_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) then
if (t.kind = 'session') and (t.item_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
    perform 1 from public.agent_sessions p where (p.id = t.item_id) order by p.id for key share;
  end if;
  select true, array(select (p.project_key)::text), coalesce((p.project_key is not null), false), coalesce((p.project_key is null and p.owner is null), false), true, coalesce((p.project_key is null and p.owner is not null), false), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_7_values, source_fact_14_exists, source_fact_21_exists, source_fact_33_exists, source_fact_34_required, source_fact_34_parties from public.agent_sessions p where (p.id = t.item_id);
  if not found then source_2_present := false; source_fact_7_values := '{}'::text[]; source_fact_14_exists := false; source_fact_21_exists := false; source_fact_33_exists := false; source_fact_34_required := false; source_fact_34_parties := '{}'::text[]; end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) then
if (t.kind = 'document') and (t.item_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
    perform 1 from public.artifacts p where (p.id::text = t.item_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id::text = t.item_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_1_values, source_fact_10_exists, source_fact_17_exists, source_fact_28_required, source_fact_28_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) then
if (t.kind = 'ask') and (t.item_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
    perform 1 from public.asks p where (p.id::text = t.item_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.item_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p), exists (select from source_rows p where p.project_key is null), exists (select from source_rows p where (p.project_key is null) or p.project_key = '!') into source_4_present, source_fact_4_values, source_fact_12_exists, source_fact_19_exists, source_fact_25_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) then
if (t.kind = 'comment') and (t.item_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
    perform 1 from public.comments p where (p.id::text = t.item_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = t.item_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or p.project_key = '!'), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_5_present, source_fact_2_values, source_fact_3_values, source_fact_11_exists, source_fact_18_exists, source_fact_23_exists, source_fact_24_exists, source_fact_29_required, source_fact_29_parties, source_fact_30_required, source_fact_30_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) then
if (t.kind = 'message') and (t.item_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
    perform 1 from public.comments p where (p.id::text = t.item_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = t.item_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or p.project_key = '!'), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_6_present, source_fact_5_values, source_fact_6_values, source_fact_13_exists, source_fact_20_exists, source_fact_26_exists, source_fact_27_exists, source_fact_31_required, source_fact_31_parties, source_fact_32_required, source_fact_32_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.request_id is distinct from old.request_id)) then
if (t.request_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.request_id is distinct from old.request_id) then
    perform 1 from public.going_requests p where (p.id = t.request_id) order by p.id for key share;
  end if;
  select true, true, (p.project_key)::text, (p.owner)::text, (p.parties)::text[] into source_7_present, source_fact_35_present, source_fact_35_project, source_fact_35_owner, source_fact_35_parties from public.going_requests p where (p.id = t.request_id);
  if not found then source_7_present := false; source_fact_35_present := false; end if;
end if;
end if;
copy_pending := ('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not ((not source_fact_16_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_17_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_19_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_21_exists and not source_fact_22_exists) and ((source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists or source_fact_15_exists))) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) or copy_pending then
  if exists (select from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_34_parties as parties where source_fact_34_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_34_parties as parties where source_fact_34_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_34_parties as parties where source_fact_34_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_16_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_16_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_17_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_19_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_21_exists and not source_fact_22_exists) and ((source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists or source_fact_15_exists))))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select '!'::text as project where (marked_nobody) union all select '!'::text as project where (true) and not source_7_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not ((source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists or source_fact_15_exists))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select '!'::text as project where (marked_nobody) union all select '!'::text as project where (true) and not source_7_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not ((source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists or source_fact_15_exists))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select '{}'::text[] as parties where (t.kind = 'session' and t.item_id is not null) and not source_fact_33_exists union all select source_fact_34_parties as parties where source_fact_34_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select '{}'::text[] as parties where (t.kind = 'session' and t.item_id is not null) and not source_fact_33_exists union all select source_fact_34_parties as parties where source_fact_34_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select '{}'::text[] as parties where (t.kind = 'session' and t.item_id is not null) and not source_fact_33_exists union all select source_fact_34_parties as parties where source_fact_34_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_35_project)::text as project, (source_fact_35_owner)::text as owner, (source_fact_35_parties)::text[] as parties where source_fact_35_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_7_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_16_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_16_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_17_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_19_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_21_exists and not source_fact_22_exists) and ((source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists or source_fact_15_exists))))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select '!'::text as project where (marked_nobody) union all select '!'::text as project where (true) and not source_7_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not ((source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists or source_fact_15_exists))) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select '!'::text as project where (marked_nobody) union all select '!'::text as project where (true) and not source_7_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not ((source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists or source_fact_15_exists))) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select '{}'::text[] as parties where (t.kind = 'session' and t.item_id is not null) and not source_fact_33_exists union all select source_fact_34_parties as parties where source_fact_34_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_34_parties as parties where source_fact_34_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select '{}'::text[] as parties where (t.kind = 'session' and t.item_id is not null) and not source_fact_33_exists union all select source_fact_34_parties as parties where source_fact_34_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_34_parties as parties where source_fact_34_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select '{}'::text[] as parties where (t.kind = 'session' and t.item_id is not null) and not source_fact_33_exists union all select source_fact_34_parties as parties where source_fact_34_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_34_parties as parties where source_fact_34_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_35_project)::text as project, (source_fact_35_owner)::text as owner, (source_fact_35_parties)::text[] as parties where source_fact_35_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_7_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_16_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not ((not source_fact_16_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_17_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_19_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_21_exists and not source_fact_22_exists) and ((source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists or source_fact_15_exists))))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select '!'::text as project where (marked_nobody) union all select '!'::text as project where (true) and not source_7_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not ((source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists or source_fact_15_exists))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select '!'::text as project where (marked_nobody) union all select '!'::text as project where (true) and not source_7_present or (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (not ((source_fact_9_exists or source_fact_10_exists or source_fact_11_exists or source_fact_12_exists or source_fact_13_exists or source_fact_14_exists or source_fact_15_exists))) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select '{}'::text[] as parties where (t.kind = 'session' and t.item_id is not null) and not source_fact_33_exists union all select source_fact_34_parties as parties where source_fact_34_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select '{}'::text[] as parties where (t.kind = 'session' and t.item_id is not null) and not source_fact_33_exists union all select source_fact_34_parties as parties where source_fact_34_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select '{}'::text[] as parties where (t.kind = 'session' and t.item_id is not null) and not source_fact_33_exists union all select source_fact_34_parties as parties where source_fact_34_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_35_project)::text as project, (source_fact_35_owner)::text as owner, (source_fact_35_parties)::text[] as parties where source_fact_35_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (true) and not source_7_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.going_request_sources_row_security_stamp() from public;
create or replace function public.going_requests_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.going_requests%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
  awaited boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_4_present boolean := false; source_fact_4_project text; source_fact_4_owner text; source_fact_4_parties text[];
source_1_present boolean := false;
source_fact_1_exists boolean := false;
source_fact_3_exists boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_2_present boolean := false;
source_fact_0_exists boolean := false;
source_fact_2_exists boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := (new.author is distinct from old.author or new.project is distinct from old.project or new.words is distinct from old.words or new.writer_origin is distinct from old.writer_origin or new.writer_person is distinct from old.writer_person or new.writer_project is distinct from old.writer_project or new.writer_recorded is distinct from old.writer_recorded); copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if tg_op = 'INSERT' or replacing then
  new.writer_origin := null;
  if nullif(current_setting('dispatch.viewer_open', true), '') is not null then
    new.writer_project := public.dispatch_viewer_project();
    new.writer_person := public.dispatch_viewer_person();
    new.writer_recorded := true;
  else
    new.writer_project := (t.author)->>'project';
    new.writer_person := case when (t.author)->>'kind' = 'user' then (t.author)->>'id' end;
    new.writer_recorded := false;
  end if;
else
  new.writer_origin := old.writer_origin;
end if;
t := new;
if tg_op = 'INSERT' or replacing or was_unfilled or new.writer_project_known is null then
  select * into recorded_writer from public.dispatch_writer_keys((t.author)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text, (null::text)::text, t.writer_origin);
  awaited := recorded_writer.awaited;
end if;
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := recorded_writer.writer_project;
  new.writer_project_known := recorded_writer.writer_project_known;
  new.recipient_project := recorded_writer.recipient_project;
end if;
t := new;
if true then
if (t.project) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.project) and ((nullif(current_setting('dispatch.viewer_open', true), '') is null or p.key = any((select public.dispatch_viewer_projects())::text[]))) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_4.present, false), source_home_4.project, source_home_4.owner, source_home_4.parties into source_0_present, source_fact_4_present, source_fact_4_project, source_fact_4_owner, source_fact_4_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_4 on true;
end if;
end if;
if true then
if (t.id) is not null then
  with source_rows as materialized (select p.owner, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.going_request_sources p where (p.request_id = t.id)) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where '!' = any(p.target_project_keys)), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_1_present, source_fact_1_exists, source_fact_3_exists, source_fact_6_values, source_fact_8_required, source_fact_8_parties;
end if;
end if;
if true then
if (t.id) is not null then
  with source_rows as materialized (select p.owner, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.going_request_posts p where (p.request_id = t.id)) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where '!' = any(p.target_project_keys)), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_2_present, source_fact_0_exists, source_fact_2_exists, source_fact_5_values, source_fact_7_required, source_fact_7_parties;
end if;
end if;
copy_pending := ('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (true) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (not source_fact_2_exists and not source_fact_3_exists) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (true) or copy_pending then
  if exists (select from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_2_exists and not source_fact_3_exists))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (source_fact_0_exists or source_fact_1_exists) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (source_fact_0_exists or source_fact_1_exists) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_4_project)::text as project, (source_fact_4_owner)::text as owner, (source_fact_4_parties)::text[] as parties, (case when source_fact_4_project is null and source_fact_4_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_4_project is null and source_fact_4_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_4_present union all select 1 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 2 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_2_exists and not source_fact_3_exists))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (source_fact_0_exists or source_fact_1_exists) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (source_fact_0_exists or source_fact_1_exists) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_4_project)::text as project, (source_fact_4_owner)::text as owner, (source_fact_4_parties)::text[] as parties, (case when source_fact_4_project is null and source_fact_4_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_4_project is null and source_fact_4_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_4_present union all select 1 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 2 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
t.project_key := old.project_key;
t.owner := old.owner;
t.parties := old.parties;
t.writer_decides := old.writer_decides;
t.writer_origin := old.writer_origin;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_2_exists and not source_fact_3_exists))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (source_fact_0_exists or source_fact_1_exists) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (source_fact_0_exists or source_fact_1_exists) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_4_project)::text as project, (source_fact_4_owner)::text as owner, (source_fact_4_parties)::text[] as parties, (case when source_fact_4_project is null and source_fact_4_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_4_project is null and source_fact_4_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_4_present and (t.writer_decides is distinct from true) union all select 1 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 2 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.writer_decides := k.key_writer_decides;
new.writer_origin := k.key_writer_origin;
if awaited and (new.project_key is null or new.writer_decides) and current_setting('dispatch.key_fill', true) is distinct from 'going_requests' then
  if not exists (select from public.key_fills fill where fill.table_name = 'going_requests' and fill.started_at is not null) then
    new.project_key := null;
    new.writer_decides := null;
    new.owner := null;
    new.parties := null;
    if (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text like 'session:_%' then new.writer_origin := 'conversation'; end if;
  end if;
end if;
return new;
end
$$;
revoke all on function public.going_requests_row_security_stamp() from public;
create or replace function public.item_person_mentions_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.item_person_mentions%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_2_exists boolean := false;
source_fact_5_present boolean := false; source_fact_5_project text; source_fact_5_owner text; source_fact_5_parties text[];
source_1_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_3_required boolean := false; source_fact_3_parties text[] := '{}'::text[];
source_fact_4_present boolean := false; source_fact_4_project text; source_fact_4_owner text; source_fact_4_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id)) then
if (t.ask_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id) then
    perform 1 from public.asks p where (p.id = t.ask_id) order by p.id for key share;
  end if;
  select true, coalesce((p.project_key is null), false), true, (p.project_key)::text, (null::text)::text, (null::text[])::text[] into source_0_present, source_fact_2_exists, source_fact_5_present, source_fact_5_project, source_fact_5_owner, source_fact_5_parties from public.asks p where (p.id = t.ask_id);
  if not found then source_0_present := false; source_fact_2_exists := false; source_fact_5_present := false; end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id)) then
if (t.comment_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) then
    perform 1 from public.comments p where (p.id = t.comment_id) order by p.created_at, p.id for key share;
  end if;
  select true, array(select (unnest(p.target_project_keys))::text), coalesce(((p.project_key is null and p.owner is null) or p.target_project_keys is null), false), coalesce((p.target_owner_required), false), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), true, (p.project_key)::text, (p.owner)::text, (p.parties)::text[] into source_1_present, source_fact_0_values, source_fact_1_exists, source_fact_3_required, source_fact_3_parties, source_fact_4_present, source_fact_4_project, source_fact_4_owner, source_fact_4_parties from public.comments p where (p.id = t.comment_id);
  if not found then source_1_present := false; source_fact_0_values := '{}'::text[]; source_fact_1_exists := false; source_fact_3_required := false; source_fact_3_parties := '{}'::text[]; source_fact_4_present := false; end if;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select null::text as project where false) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_1_exists and not source_fact_2_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (t.comment_id is not null) and not source_1_present or (t.ask_id is not null) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select '!'::text as project where (t.comment_id is not null) and not source_1_present or (t.ask_id is not null) and not source_0_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_3_parties as parties where source_fact_3_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_3_parties as parties where source_fact_3_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_3_parties as parties where source_fact_3_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_4_project)::text as project, (source_fact_4_owner)::text as owner, (source_fact_4_parties)::text[] as parties where source_fact_4_present union all select 1 as place, (source_fact_5_project)::text as project, (source_fact_5_owner)::text as owner, (source_fact_5_parties)::text[] as parties where source_fact_5_present union all select 2 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.comment_id is not null) and not source_1_present or (t.ask_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.item_person_mentions_row_security_stamp() from public;
create or replace function public.kept_delivery_expiries_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.kept_delivery_expiries%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_2_exists boolean := false;
source_fact_4_required boolean := false; source_fact_4_parties text[] := '{}'::text[];
source_fact_6_present boolean := false; source_fact_6_project text; source_fact_6_owner text; source_fact_6_parties text[];
source_1_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_5_required boolean := false; source_fact_5_parties text[] := '{}'::text[];
source_fact_7_present boolean := false; source_fact_7_project text; source_fact_7_owner text; source_fact_7_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.post_id is distinct from old.post_id or new.post_kind is distinct from old.post_kind)) then
if (t.post_kind = 'comment') and (t.post_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.post_id is distinct from old.post_id or new.post_kind is distinct from old.post_kind) then
    perform 1 from public.comments p where (p.id = t.post_id) order by p.created_at, p.id for key share;
  end if;
  select true, array(select (unnest(p.target_project_keys))::text), coalesce(((p.project_key is null and p.owner is null) or p.target_project_keys is null), false), coalesce((p.target_owner_required), false), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), true, (p.project_key)::text, (p.owner)::text, (p.parties)::text[] into source_0_present, source_fact_0_values, source_fact_2_exists, source_fact_4_required, source_fact_4_parties, source_fact_6_present, source_fact_6_project, source_fact_6_owner, source_fact_6_parties from public.comments p where (p.id = t.post_id);
  if not found then source_0_present := false; source_fact_0_values := '{}'::text[]; source_fact_2_exists := false; source_fact_4_required := false; source_fact_4_parties := '{}'::text[]; source_fact_6_present := false; end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.post_id is distinct from old.post_id or new.post_kind is distinct from old.post_kind)) then
if (t.post_kind in ('message', 'broadcast')) and (t.post_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.post_id is distinct from old.post_id or new.post_kind is distinct from old.post_kind) then
    perform 1 from public.comments p where (p.id = t.post_id) order by p.created_at, p.id for key share;
  end if;
  select true, array(select (unnest(p.target_project_keys))::text), coalesce(((p.project_key is null and p.owner is null) or p.target_project_keys is null), false), coalesce((p.target_owner_required), false), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), true, (p.project_key)::text, (p.owner)::text, (p.parties)::text[] into source_1_present, source_fact_1_values, source_fact_3_exists, source_fact_5_required, source_fact_5_parties, source_fact_7_present, source_fact_7_project, source_fact_7_owner, source_fact_7_parties from public.comments p where (p.id = t.post_id);
  if not found then source_1_present := false; source_fact_1_values := '{}'::text[]; source_fact_3_exists := false; source_fact_5_required := false; source_fact_5_parties := '{}'::text[]; source_fact_7_present := false; end if;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select null::text as project where false) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_6_project)::text as project, (source_fact_6_owner)::text as owner, (source_fact_6_parties)::text[] as parties where source_fact_6_present union all select 1 as place, (source_fact_7_project)::text as project, (source_fact_7_owner)::text as owner, (source_fact_7_parties)::text[] as parties where source_fact_7_present union all select 2 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.post_kind = 'comment') and not source_0_present or (t.post_kind in ('message', 'broadcast')) and not source_1_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.kept_delivery_expiries_row_security_stamp() from public;
create or replace function public.post_body_history_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.post_body_history%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_exists boolean := false;
source_fact_1_exists boolean := false;
source_fact_2_present boolean := false; source_fact_2_project text; source_fact_2_owner text; source_fact_2_parties text[];
source_fact_3_values text[] := '{}'::text[];
source_fact_4_required boolean := false; source_fact_4_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := (new.comment_id is distinct from old.comment_id or new.body is distinct from old.body); copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null or old.project_key = '!'; end if;
t := new;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.comment_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.comments p where (p.id = t.comment_id) order by p.created_at, p.id for key share;
  end if;
  select true, coalesce((((p.project_key is null and p.owner is null) or p.target_project_keys is null) or p.project_key = '!'), false), coalesce((((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), false), true, (p.project_key)::text, (p.owner)::text, (p.parties)::text[], array(select (unnest(p.target_project_keys))::text), coalesce((p.target_owner_required), false), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_0_present, source_fact_0_exists, source_fact_1_exists, source_fact_2_present, source_fact_2_project, source_fact_2_owner, source_fact_2_parties, source_fact_3_values, source_fact_4_required, source_fact_4_parties from public.comments p where (p.id = t.comment_id);
  if not found then source_0_present := false; source_fact_0_exists := false; source_fact_1_exists := false; source_fact_2_present := false; source_fact_3_values := '{}'::text[]; source_fact_4_required := false; source_fact_4_parties := '{}'::text[]; end if;
end if;
end if;
copy_pending := ('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select unnest(source_fact_3_values) as project) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (not source_fact_0_exists and not source_fact_1_exists and not ((t.comment_id is not null) and not source_0_present)) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) or copy_pending then
  if exists (select from (select source_fact_4_parties as parties where source_fact_4_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_4_parties as parties where source_fact_4_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_4_parties as parties where source_fact_4_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not ((t.comment_id is not null) and not source_0_present)))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_2_project)::text as project, (source_fact_2_owner)::text as owner, (source_fact_2_parties)::text[] as parties where source_fact_2_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.comment_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not ((t.comment_id is not null) and not source_0_present)))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_3_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_3_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_4_parties as parties where source_fact_4_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_4_parties as parties where source_fact_4_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_4_parties as parties where source_fact_4_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_2_project)::text as project, (source_fact_2_owner)::text as owner, (source_fact_2_parties)::text[] as parties where source_fact_2_present union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.comment_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
t.project_key := old.project_key;
t.owner := old.owner;
t.parties := old.parties;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not ((t.comment_id is not null) and not source_0_present)))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.comment_id is not null) and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 1 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.comment_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.post_body_history_row_security_stamp() from public;
create or replace function public.request_keys_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.request_keys%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_10_exists boolean := false;
source_fact_44_present boolean := false; source_fact_44_project text; source_fact_44_owner text; source_fact_44_parties text[];
source_1_present boolean := false;
source_fact_21_exists boolean := false;
source_fact_55_present boolean := false; source_fact_55_project text; source_fact_55_owner text; source_fact_55_parties text[];
source_2_present boolean := false;
source_fact_9_exists boolean := false;
source_fact_43_present boolean := false; source_fact_43_project text; source_fact_43_owner text; source_fact_43_parties text[];
source_3_present boolean := false;
source_fact_20_exists boolean := false;
source_fact_54_present boolean := false; source_fact_54_project text; source_fact_54_owner text; source_fact_54_parties text[];
source_4_present boolean := false;
source_fact_34_exists boolean := false;
source_fact_66_values text[] := '{}'::text[];
source_5_present boolean := false;
source_fact_5_exists boolean := false;
source_fact_39_present boolean := false; source_fact_39_project text; source_fact_39_owner text; source_fact_39_parties text[];
source_6_present boolean := false;
source_fact_6_exists boolean := false;
source_fact_40_present boolean := false; source_fact_40_project text; source_fact_40_owner text; source_fact_40_parties text[];
source_7_present boolean := false;
source_fact_11_exists boolean := false;
source_fact_45_present boolean := false; source_fact_45_project text; source_fact_45_owner text; source_fact_45_parties text[];
source_8_present boolean := false;
source_fact_12_exists boolean := false;
source_fact_27_exists boolean := false;
source_fact_46_present boolean := false; source_fact_46_project text; source_fact_46_owner text; source_fact_46_parties text[];
source_9_present boolean := false;
source_fact_2_exists boolean := false;
source_fact_22_exists boolean := false;
source_fact_36_present boolean := false; source_fact_36_project text; source_fact_36_owner text; source_fact_36_parties text[];
source_fact_56_values text[] := '{}'::text[];
source_fact_67_required boolean := false; source_fact_67_parties text[] := '{}'::text[];
source_10_present boolean := false;
source_fact_3_exists boolean := false;
source_fact_23_exists boolean := false;
source_fact_37_present boolean := false; source_fact_37_project text; source_fact_37_owner text; source_fact_37_parties text[];
source_fact_57_values text[] := '{}'::text[];
source_fact_68_required boolean := false; source_fact_68_parties text[] := '{}'::text[];
source_11_present boolean := false;
source_fact_15_exists boolean := false;
source_fact_30_exists boolean := false;
source_fact_49_present boolean := false; source_fact_49_project text; source_fact_49_owner text; source_fact_49_parties text[];
source_fact_62_values text[] := '{}'::text[];
source_fact_73_required boolean := false; source_fact_73_parties text[] := '{}'::text[];
source_12_present boolean := false;
source_fact_14_exists boolean := false;
source_fact_29_exists boolean := false;
source_fact_48_present boolean := false; source_fact_48_project text; source_fact_48_owner text; source_fact_48_parties text[];
source_fact_61_values text[] := '{}'::text[];
source_fact_72_required boolean := false; source_fact_72_parties text[] := '{}'::text[];
source_13_present boolean := false;
source_fact_19_exists boolean := false;
source_fact_33_exists boolean := false;
source_fact_53_present boolean := false; source_fact_53_project text; source_fact_53_owner text; source_fact_53_parties text[];
source_14_present boolean := false;
source_fact_8_exists boolean := false;
source_fact_26_exists boolean := false;
source_fact_42_present boolean := false; source_fact_42_project text; source_fact_42_owner text; source_fact_42_parties text[];
source_15_present boolean := false;
source_fact_7_exists boolean := false;
source_fact_25_exists boolean := false;
source_fact_41_present boolean := false; source_fact_41_project text; source_fact_41_owner text; source_fact_41_parties text[];
source_fact_59_values text[] := '{}'::text[];
source_fact_70_required boolean := false; source_fact_70_parties text[] := '{}'::text[];
source_16_present boolean := false;
source_fact_16_exists boolean := false;
source_fact_31_exists boolean := false;
source_fact_50_present boolean := false; source_fact_50_project text; source_fact_50_owner text; source_fact_50_parties text[];
source_fact_63_values text[] := '{}'::text[];
source_fact_74_required boolean := false; source_fact_74_parties text[] := '{}'::text[];
source_17_present boolean := false;
source_fact_17_exists boolean := false;
source_fact_32_exists boolean := false;
source_fact_51_present boolean := false; source_fact_51_project text; source_fact_51_owner text; source_fact_51_parties text[];
source_fact_64_values text[] := '{}'::text[];
source_fact_75_required boolean := false; source_fact_75_parties text[] := '{}'::text[];
source_18_present boolean := false;
source_fact_18_exists boolean := false;
source_fact_52_present boolean := false; source_fact_52_project text; source_fact_52_owner text; source_fact_52_parties text[];
source_fact_65_values text[] := '{}'::text[];
source_fact_76_required boolean := false; source_fact_76_parties text[] := '{}'::text[];
source_19_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_35_required boolean := false; source_fact_35_parties text[] := '{}'::text[];
source_20_present boolean := false;
source_fact_4_exists boolean := false;
source_fact_24_exists boolean := false;
source_fact_38_present boolean := false; source_fact_38_project text; source_fact_38_owner text; source_fact_38_parties text[];
source_fact_58_values text[] := '{}'::text[];
source_fact_69_required boolean := false; source_fact_69_parties text[] := '{}'::text[];
source_21_present boolean := false;
source_fact_13_exists boolean := false;
source_fact_28_exists boolean := false;
source_fact_47_present boolean := false; source_fact_47_project text; source_fact_47_owner text; source_fact_47_parties text[];
source_fact_60_values text[] := '{}'::text[];
source_fact_71_required boolean := false; source_fact_71_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := (new.recovery is distinct from old.recovery or new.source_relation is distinct from old.source_relation or new.source_id is distinct from old.source_id); copy_replacing := false; was_unfilled := (old.subject_project is null and old.owner is null) or old.target_project_keys is null or old.owner is not distinct from 'deployment'; end if;
t := new;
t := new;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
if (t.recovery -> 'answer' ->> 'project') is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.recovery -> 'answer' ->> 'project') order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.key is null), coalesce(source_home_44.present, false), source_home_44.project, source_home_44.owner, source_home_44.parties into source_0_present, source_fact_10_exists, source_fact_44_present, source_fact_44_project, source_fact_44_owner, source_fact_44_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_44 on true;
end if;
end if;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
if (t.source_relation = 'projects') and (t.source_id) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.source_id) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.key is null), coalesce(source_home_55.present, false), source_home_55.project, source_home_55.owner, source_home_55.parties into source_1_present, source_fact_21_exists, source_fact_55_present, source_fact_55_project, source_fact_55_owner, source_fact_55_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_55 on true;
end if;
end if;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
if true then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.recovery -> 'issue' ->> 'key' or p.key = t.recovery -> 'answer' ->> 'issue' or p.key = t.recovery -> 'answer' -> 'issue' ->> 'key' or p.key = t.recovery ->> 'admission_issue') order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_43.present, false), source_home_43.project, source_home_43.owner, source_home_43.parties into source_2_present, source_fact_9_exists, source_fact_43_present, source_fact_43_project, source_fact_43_owner, source_fact_43_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_43 on true;
end if;
end if;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
if (t.source_relation = 'issues') and (t.source_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.source_id) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_54.present, false), source_home_54.project, source_home_54.owner, source_home_54.parties into source_3_present, source_fact_20_exists, source_fact_54_present, source_fact_54_project, source_fact_54_owner, source_fact_54_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_54 on true;
end if;
end if;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) then
if true then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = any(array(select entry ->> 'key' from jsonb_array_elements(case when jsonb_typeof(t.recovery -> 'answer' -> 'changed') = 'array' then t.recovery -> 'answer' -> 'changed' else '[]'::jsonb end) entry))) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), array(select (p.project_key)::text from source_rows p) into source_4_present, source_fact_34_exists, source_fact_66_values;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.recovery is distinct from old.recovery) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.recovery ->> 'artifact_id') is not null and (t.recovery ->> 'version') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.recovery is distinct from old.recovery) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.artifact_versions p where (p.artifact_id::text = t.recovery ->> 'artifact_id') and (p.artifact_id = (case when (t.recovery ->> 'artifact_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.recovery ->> 'artifact_id')::uuid end)) and (p.number::text = t.recovery ->> 'version') and (p.number = (case when (t.recovery ->> 'version') ~ '^-?[0-9]{1,18}$' then (t.recovery ->> 'version')::bigint end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.artifact_versions p where (p.artifact_id::text = t.recovery ->> 'artifact_id') and (p.artifact_id = (case when (t.recovery ->> 'artifact_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.recovery ->> 'artifact_id')::uuid end)) and (p.number::text = t.recovery ->> 'version') and (p.number = (case when (t.recovery ->> 'version') ~ '^-?[0-9]{1,18}$' then (t.recovery ->> 'version')::bigint end)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null and p.owner is null), coalesce(source_home_39.present, false), source_home_39.project, source_home_39.owner, source_home_39.parties into source_5_present, source_fact_5_exists, source_fact_39_present, source_fact_39_project, source_fact_39_owner, source_fact_39_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_39 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.recovery is distinct from old.recovery) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.recovery ->> 'artifact_id') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.recovery is distinct from old.recovery) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.artifacts p where (p.id::text = t.recovery ->> 'artifact_id') order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id::text = t.recovery ->> 'artifact_id') order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.subject_project is null and p.owner is null), coalesce(source_home_40.present, false), source_home_40.project, source_home_40.owner, source_home_40.parties into source_6_present, source_fact_6_exists, source_fact_40_present, source_fact_40_project, source_fact_40_owner, source_fact_40_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_40 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.source_relation = 'artifacts') and (t.source_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.artifacts p where (p.id::text = t.source_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id::text = t.source_id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.subject_project is null and p.owner is null), coalesce(source_home_45.present, false), source_home_45.project, source_home_45.owner, source_home_45.parties into source_7_present, source_fact_11_exists, source_fact_45_present, source_fact_45_project, source_fact_45_owner, source_fact_45_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_45 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.source_relation = 'asks') and (t.source_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.asks p where (p.id::text = t.source_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.source_id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null) or p.project_key = '!'), exists (select from source_rows p where p.project_key is null), coalesce(source_home_46.present, false), source_home_46.project, source_home_46.owner, source_home_46.parties into source_8_present, source_fact_12_exists, source_fact_27_exists, source_fact_46_present, source_fact_46_project, source_fact_46_owner, source_fact_46_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_46 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.recovery is distinct from old.recovery) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.recovery ->> 'message_id') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.recovery is distinct from old.recovery) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.comments p where (p.id::text = t.recovery ->> 'message_id') order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = t.recovery ->> 'message_id') order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or p.project_key = '!'), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), coalesce(source_home_36.present, false), source_home_36.project, source_home_36.owner, source_home_36.parties, array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_9_present, source_fact_2_exists, source_fact_22_exists, source_fact_36_present, source_fact_36_project, source_fact_36_owner, source_fact_36_parties, source_fact_56_values, source_fact_67_required, source_fact_67_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_36 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.recovery is distinct from old.recovery) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.recovery ->> 'comment_id') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.recovery is distinct from old.recovery) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.comments p where (p.id::text = t.recovery ->> 'comment_id') order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = t.recovery ->> 'comment_id') order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or p.project_key = '!'), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), coalesce(source_home_37.present, false), source_home_37.project, source_home_37.owner, source_home_37.parties, array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_10_present, source_fact_3_exists, source_fact_23_exists, source_fact_37_present, source_fact_37_project, source_fact_37_owner, source_fact_37_parties, source_fact_57_values, source_fact_68_required, source_fact_68_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_37 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.source_relation = 'comments') and (t.source_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.comments p where (p.id::text = t.source_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = t.source_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or p.project_key = '!'), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), coalesce(source_home_49.present, false), source_home_49.project, source_home_49.owner, source_home_49.parties, array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_11_present, source_fact_15_exists, source_fact_30_exists, source_fact_49_present, source_fact_49_project, source_fact_49_owner, source_fact_49_parties, source_fact_62_values, source_fact_73_required, source_fact_73_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_49 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.source_relation = 'check_results') and (t.source_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.check_results p where (p.id::text = t.source_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.check_results p where (p.id::text = t.source_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where ((p.project_key is null) or p.target_project_keys is null) or p.project_key = '!'), exists (select from source_rows p where ((p.project_key is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), coalesce(source_home_48.present, false), source_home_48.project, source_home_48.owner, source_home_48.parties, array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_12_present, source_fact_14_exists, source_fact_29_exists, source_fact_48_present, source_fact_48_project, source_fact_48_owner, source_fact_48_parties, source_fact_61_values, source_fact_72_required, source_fact_72_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_48 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.source_relation = 'handoffs') and (t.source_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.handoffs p where (p.id::text = t.source_id) and (p.id = (case when (t.source_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.source_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.source_id) and (p.id = (case when (t.source_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.source_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null) or p.project_key = '!'), exists (select from source_rows p where p.project_key is null), coalesce(source_home_53.present, false), source_home_53.project, source_home_53.owner, source_home_53.parties into source_13_present, source_fact_19_exists, source_fact_33_exists, source_fact_53_present, source_fact_53_project, source_fact_53_owner, source_fact_53_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_53 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.recovery is distinct from old.recovery) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.recovery ->> 'receipt') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.recovery is distinct from old.recovery) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.workflow_run_reports p where (p.id::text = t.recovery ->> 'receipt') and (p.id = (case when (t.recovery ->> 'receipt') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.recovery ->> 'receipt')::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.workflow_run_reports p where (p.id::text = t.recovery ->> 'receipt') and (p.id = (case when (t.recovery ->> 'receipt') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.recovery ->> 'receipt')::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null) or p.project_key = '!'), exists (select from source_rows p where p.project_key is null), coalesce(source_home_42.present, false), source_home_42.project, source_home_42.owner, source_home_42.parties into source_14_present, source_fact_8_exists, source_fact_26_exists, source_fact_42_present, source_fact_42_project, source_fact_42_owner, source_fact_42_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_42 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.recovery is distinct from old.recovery) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.recovery ->> 'definition_id') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.recovery is distinct from old.recovery) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.definitions p where (p.id::text = t.recovery ->> 'definition_id') and (p.id = (case when (t.recovery ->> 'definition_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.recovery ->> 'definition_id')::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project, p.target_owner_required, p.target_parties, p.target_project_keys from public.definitions p where (p.id::text = t.recovery ->> 'definition_id') and (p.id = (case when (t.recovery ->> 'definition_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.recovery ->> 'definition_id')::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where ((p.subject_project is null and p.owner is null) or p.target_project_keys is null) or p.subject_project = '!'), exists (select from source_rows p where ((p.subject_project is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), coalesce(source_home_41.present, false), source_home_41.project, source_home_41.owner, source_home_41.parties, array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_15_present, source_fact_7_exists, source_fact_25_exists, source_fact_41_present, source_fact_41_project, source_fact_41_owner, source_fact_41_parties, source_fact_59_values, source_fact_70_required, source_fact_70_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_41 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.source_relation = 'definitions') and (t.source_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.definitions p where (p.id::text = t.source_id) and (p.id = (case when (t.source_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.source_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project, p.target_owner_required, p.target_parties, p.target_project_keys from public.definitions p where (p.id::text = t.source_id) and (p.id = (case when (t.source_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.source_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where ((p.subject_project is null and p.owner is null) or p.target_project_keys is null) or p.subject_project = '!'), exists (select from source_rows p where ((p.subject_project is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), coalesce(source_home_50.present, false), source_home_50.project, source_home_50.owner, source_home_50.parties, array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_16_present, source_fact_16_exists, source_fact_31_exists, source_fact_50_present, source_fact_50_project, source_fact_50_owner, source_fact_50_parties, source_fact_63_values, source_fact_74_required, source_fact_74_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_50 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.source_relation = 'going_requests') and (t.source_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.going_requests p where (p.id::text = t.source_id) and (p.id = (case when (t.source_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.source_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.going_requests p where (p.id::text = t.source_id) and (p.id = (case when (t.source_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.source_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), coalesce(source_home_51.present, false), source_home_51.project, source_home_51.owner, source_home_51.parties, array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_17_present, source_fact_17_exists, source_fact_32_exists, source_fact_51_present, source_fact_51_project, source_fact_51_owner, source_fact_51_parties, source_fact_64_values, source_fact_75_required, source_fact_75_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_51 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.source_relation = 'going_runs') and (t.source_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.going_runs p where (p.id::text = t.source_id) and (p.id = (case when (t.source_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.source_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.going_runs p where (p.id::text = t.source_id) and (p.id = (case when (t.source_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.source_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), coalesce(source_home_52.present, false), source_home_52.project, source_home_52.owner, source_home_52.parties, array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_18_present, source_fact_18_exists, source_fact_52_present, source_fact_52_project, source_fact_52_owner, source_fact_52_parties, source_fact_65_values, source_fact_76_required, source_fact_76_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_52 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.idempotency_key is distinct from old.idempotency_key or new.login is distinct from old.login)) then
if (t.login) is not null and (t.idempotency_key) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.idempotency_key is distinct from old.idempotency_key or new.login is distinct from old.login) then
    perform 1 from public.request_key_steps p where (p.login = t.login) and (p.idempotency_key = t.idempotency_key) order by p.login, p.idempotency_key, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.request_key_steps p where (p.login = t.login) and (p.idempotency_key = t.idempotency_key) order by p.login, p.idempotency_key, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_19_present, source_fact_0_values, source_fact_1_exists, source_fact_35_required, source_fact_35_parties;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.recovery is distinct from old.recovery) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.recovery ->> 'broadcast_id') is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.recovery is distinct from old.recovery) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.broadcasts p where (p.id::text = t.recovery ->> 'broadcast_id') and (p.id = (case when (t.recovery ->> 'broadcast_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.recovery ->> 'broadcast_id')::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.broadcasts p where (p.id::text = t.recovery ->> 'broadcast_id') and (p.id = (case when (t.recovery ->> 'broadcast_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.recovery ->> 'broadcast_id')::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), coalesce(source_home_38.present, false), source_home_38.project, source_home_38.owner, source_home_38.parties, array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_20_present, source_fact_4_exists, source_fact_24_exists, source_fact_38_present, source_fact_38_project, source_fact_38_owner, source_fact_38_parties, source_fact_58_values, source_fact_69_required, source_fact_69_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_38 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.source_relation = 'broadcasts') and (t.source_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_id is distinct from old.source_id or new.source_relation is distinct from old.source_relation) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.broadcasts p where (p.id::text = t.source_id) and (p.id = (case when (t.source_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.source_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.broadcasts p where (p.id::text = t.source_id) and (p.id = (case when (t.source_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.source_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), coalesce(source_home_47.present, false), source_home_47.project, source_home_47.owner, source_home_47.parties, array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_21_present, source_fact_13_exists, source_fact_28_exists, source_fact_47_present, source_fact_47_project, source_fact_47_owner, source_fact_47_parties, source_fact_60_values, source_fact_71_required, source_fact_71_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_47 on true;
end if;
end if;
copy_pending := ('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (replacing) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select unnest(source_fact_56_values) as project union all select unnest(source_fact_57_values) as project union all select unnest(source_fact_58_values) as project union all select unnest(source_fact_59_values) as project union all select unnest(source_fact_60_values) as project union all select unnest(source_fact_61_values) as project union all select unnest(source_fact_62_values) as project union all select unnest(source_fact_63_values) as project union all select unnest(source_fact_64_values) as project union all select unnest(source_fact_65_values) as project union all select unnest(source_fact_66_values) as project) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (not source_fact_2_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_18_exists and not source_fact_33_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_34_exists) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (replacing) or copy_pending then
  if exists (select from (select source_fact_67_parties as parties where source_fact_67_required union all select source_fact_68_parties as parties where source_fact_68_required union all select source_fact_69_parties as parties where source_fact_69_required union all select source_fact_70_parties as parties where source_fact_70_required union all select source_fact_71_parties as parties where source_fact_71_required union all select source_fact_72_parties as parties where source_fact_72_required union all select source_fact_73_parties as parties where source_fact_73_required union all select source_fact_74_parties as parties where source_fact_74_required union all select source_fact_75_parties as parties where source_fact_75_required union all select source_fact_76_parties as parties where source_fact_76_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_67_parties as parties where source_fact_67_required union all select source_fact_68_parties as parties where source_fact_68_required union all select source_fact_69_parties as parties where source_fact_69_required union all select source_fact_70_parties as parties where source_fact_70_required union all select source_fact_71_parties as parties where source_fact_71_required union all select source_fact_72_parties as parties where source_fact_72_required union all select source_fact_73_parties as parties where source_fact_73_required union all select source_fact_74_parties as parties where source_fact_74_required union all select source_fact_75_parties as parties where source_fact_75_required union all select source_fact_76_parties as parties where source_fact_76_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_67_parties as parties where source_fact_67_required union all select source_fact_68_parties as parties where source_fact_68_required union all select source_fact_69_parties as parties where source_fact_69_required union all select source_fact_70_parties as parties where source_fact_70_required union all select source_fact_71_parties as parties where source_fact_71_required union all select source_fact_72_parties as parties where source_fact_72_required union all select source_fact_73_parties as parties where source_fact_73_required union all select source_fact_74_parties as parties where source_fact_74_required union all select source_fact_75_parties as parties where source_fact_75_required union all select source_fact_76_parties as parties where source_fact_76_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_2_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_18_exists and not source_fact_33_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_34_exists))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_35_parties as parties where source_fact_35_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_35_parties as parties where source_fact_35_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_35_parties as parties where source_fact_35_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_36_project)::text as project, (source_fact_36_owner)::text as owner, (source_fact_36_parties)::text[] as parties where source_fact_36_present union all select 1 as place, (source_fact_37_project)::text as project, (source_fact_37_owner)::text as owner, (source_fact_37_parties)::text[] as parties where source_fact_37_present union all select 2 as place, (source_fact_38_project)::text as project, (source_fact_38_owner)::text as owner, (source_fact_38_parties)::text[] as parties where source_fact_38_present union all select 3 as place, (source_fact_39_project)::text as project, (source_fact_39_owner)::text as owner, (source_fact_39_parties)::text[] as parties where source_fact_39_present union all select 4 as place, (source_fact_40_project)::text as project, (source_fact_40_owner)::text as owner, (source_fact_40_parties)::text[] as parties where source_fact_40_present union all select 5 as place, (source_fact_41_project)::text as project, (source_fact_41_owner)::text as owner, (source_fact_41_parties)::text[] as parties where source_fact_41_present union all select 6 as place, (source_fact_42_project)::text as project, (source_fact_42_owner)::text as owner, (source_fact_42_parties)::text[] as parties where source_fact_42_present union all select 7 as place, (source_fact_43_project)::text as project, (source_fact_43_owner)::text as owner, (source_fact_43_parties)::text[] as parties where source_fact_43_present union all select 8 as place, (source_fact_44_project)::text as project, (source_fact_44_owner)::text as owner, (source_fact_44_parties)::text[] as parties where source_fact_44_present union all select 9 as place, (source_fact_45_project)::text as project, (source_fact_45_owner)::text as owner, (source_fact_45_parties)::text[] as parties where source_fact_45_present union all select 10 as place, (source_fact_46_project)::text as project, (source_fact_46_owner)::text as owner, (source_fact_46_parties)::text[] as parties where source_fact_46_present union all select 11 as place, (source_fact_47_project)::text as project, (source_fact_47_owner)::text as owner, (source_fact_47_parties)::text[] as parties where source_fact_47_present union all select 12 as place, (source_fact_48_project)::text as project, (source_fact_48_owner)::text as owner, (source_fact_48_parties)::text[] as parties where source_fact_48_present union all select 13 as place, (source_fact_49_project)::text as project, (source_fact_49_owner)::text as owner, (source_fact_49_parties)::text[] as parties where source_fact_49_present union all select 14 as place, (source_fact_50_project)::text as project, (source_fact_50_owner)::text as owner, (source_fact_50_parties)::text[] as parties where source_fact_50_present union all select 15 as place, (source_fact_51_project)::text as project, (source_fact_51_owner)::text as owner, (source_fact_51_parties)::text[] as parties where source_fact_51_present union all select 16 as place, (source_fact_52_project)::text as project, (source_fact_52_owner)::text as owner, (source_fact_52_parties)::text[] as parties where source_fact_52_present union all select 17 as place, (source_fact_53_project)::text as project, (source_fact_53_owner)::text as owner, (source_fact_53_parties)::text[] as parties where source_fact_53_present union all select 18 as place, (source_fact_54_project)::text as project, (source_fact_54_owner)::text as owner, (source_fact_54_parties)::text[] as parties where source_fact_54_present union all select 19 as place, (source_fact_55_project)::text as project, (source_fact_55_owner)::text as owner, (source_fact_55_parties)::text[] as parties where source_fact_55_present union all select 20 as place, (null::text)::text as project, ('deployment')::text as owner, (array(select distinct person from unnest(array[('deployment')::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_2_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_18_exists and not source_fact_33_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_34_exists))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_56_values) as project union all select unnest(source_fact_57_values) as project union all select unnest(source_fact_58_values) as project union all select unnest(source_fact_59_values) as project union all select unnest(source_fact_60_values) as project union all select unnest(source_fact_61_values) as project union all select unnest(source_fact_62_values) as project union all select unnest(source_fact_63_values) as project union all select unnest(source_fact_64_values) as project union all select unnest(source_fact_65_values) as project union all select unnest(source_fact_66_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_56_values) as project union all select unnest(source_fact_57_values) as project union all select unnest(source_fact_58_values) as project union all select unnest(source_fact_59_values) as project union all select unnest(source_fact_60_values) as project union all select unnest(source_fact_61_values) as project union all select unnest(source_fact_62_values) as project union all select unnest(source_fact_63_values) as project union all select unnest(source_fact_64_values) as project union all select unnest(source_fact_65_values) as project union all select unnest(source_fact_66_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_35_parties as parties where source_fact_35_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_67_parties as parties where source_fact_67_required union all select source_fact_68_parties as parties where source_fact_68_required union all select source_fact_69_parties as parties where source_fact_69_required union all select source_fact_70_parties as parties where source_fact_70_required union all select source_fact_71_parties as parties where source_fact_71_required union all select source_fact_72_parties as parties where source_fact_72_required union all select source_fact_73_parties as parties where source_fact_73_required union all select source_fact_74_parties as parties where source_fact_74_required union all select source_fact_75_parties as parties where source_fact_75_required union all select source_fact_76_parties as parties where source_fact_76_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_35_parties as parties where source_fact_35_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_67_parties as parties where source_fact_67_required union all select source_fact_68_parties as parties where source_fact_68_required union all select source_fact_69_parties as parties where source_fact_69_required union all select source_fact_70_parties as parties where source_fact_70_required union all select source_fact_71_parties as parties where source_fact_71_required union all select source_fact_72_parties as parties where source_fact_72_required union all select source_fact_73_parties as parties where source_fact_73_required union all select source_fact_74_parties as parties where source_fact_74_required union all select source_fact_75_parties as parties where source_fact_75_required union all select source_fact_76_parties as parties where source_fact_76_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select source_fact_35_parties as parties where source_fact_35_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_67_parties as parties where source_fact_67_required union all select source_fact_68_parties as parties where source_fact_68_required union all select source_fact_69_parties as parties where source_fact_69_required union all select source_fact_70_parties as parties where source_fact_70_required union all select source_fact_71_parties as parties where source_fact_71_required union all select source_fact_72_parties as parties where source_fact_72_required union all select source_fact_73_parties as parties where source_fact_73_required union all select source_fact_74_parties as parties where source_fact_74_required union all select source_fact_75_parties as parties where source_fact_75_required union all select source_fact_76_parties as parties where source_fact_76_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_36_project)::text as project, (source_fact_36_owner)::text as owner, (source_fact_36_parties)::text[] as parties where source_fact_36_present union all select 1 as place, (source_fact_37_project)::text as project, (source_fact_37_owner)::text as owner, (source_fact_37_parties)::text[] as parties where source_fact_37_present union all select 2 as place, (source_fact_38_project)::text as project, (source_fact_38_owner)::text as owner, (source_fact_38_parties)::text[] as parties where source_fact_38_present union all select 3 as place, (source_fact_39_project)::text as project, (source_fact_39_owner)::text as owner, (source_fact_39_parties)::text[] as parties where source_fact_39_present union all select 4 as place, (source_fact_40_project)::text as project, (source_fact_40_owner)::text as owner, (source_fact_40_parties)::text[] as parties where source_fact_40_present union all select 5 as place, (source_fact_41_project)::text as project, (source_fact_41_owner)::text as owner, (source_fact_41_parties)::text[] as parties where source_fact_41_present union all select 6 as place, (source_fact_42_project)::text as project, (source_fact_42_owner)::text as owner, (source_fact_42_parties)::text[] as parties where source_fact_42_present union all select 7 as place, (source_fact_43_project)::text as project, (source_fact_43_owner)::text as owner, (source_fact_43_parties)::text[] as parties where source_fact_43_present union all select 8 as place, (source_fact_44_project)::text as project, (source_fact_44_owner)::text as owner, (source_fact_44_parties)::text[] as parties where source_fact_44_present union all select 9 as place, (source_fact_45_project)::text as project, (source_fact_45_owner)::text as owner, (source_fact_45_parties)::text[] as parties where source_fact_45_present union all select 10 as place, (source_fact_46_project)::text as project, (source_fact_46_owner)::text as owner, (source_fact_46_parties)::text[] as parties where source_fact_46_present union all select 11 as place, (source_fact_47_project)::text as project, (source_fact_47_owner)::text as owner, (source_fact_47_parties)::text[] as parties where source_fact_47_present union all select 12 as place, (source_fact_48_project)::text as project, (source_fact_48_owner)::text as owner, (source_fact_48_parties)::text[] as parties where source_fact_48_present union all select 13 as place, (source_fact_49_project)::text as project, (source_fact_49_owner)::text as owner, (source_fact_49_parties)::text[] as parties where source_fact_49_present union all select 14 as place, (source_fact_50_project)::text as project, (source_fact_50_owner)::text as owner, (source_fact_50_parties)::text[] as parties where source_fact_50_present union all select 15 as place, (source_fact_51_project)::text as project, (source_fact_51_owner)::text as owner, (source_fact_51_parties)::text[] as parties where source_fact_51_present union all select 16 as place, (source_fact_52_project)::text as project, (source_fact_52_owner)::text as owner, (source_fact_52_parties)::text[] as parties where source_fact_52_present union all select 17 as place, (source_fact_53_project)::text as project, (source_fact_53_owner)::text as owner, (source_fact_53_parties)::text[] as parties where source_fact_53_present union all select 18 as place, (source_fact_54_project)::text as project, (source_fact_54_owner)::text as owner, (source_fact_54_parties)::text[] as parties where source_fact_54_present union all select 19 as place, (source_fact_55_project)::text as project, (source_fact_55_owner)::text as owner, (source_fact_55_parties)::text[] as parties where source_fact_55_present union all select 20 as place, (null::text)::text as project, ('deployment')::text as owner, (array(select distinct person from unnest(array[('deployment')::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
t.subject_project := old.subject_project;
t.owner := old.owner;
t.parties := old.parties;
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_2_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_14_exists and not source_fact_15_exists and not source_fact_16_exists and not source_fact_17_exists and not source_fact_18_exists and not source_fact_19_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_9_exists and not source_fact_10_exists and not source_fact_11_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_18_exists and not source_fact_33_exists and not source_fact_20_exists and not source_fact_21_exists and not source_fact_34_exists))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_35_parties as parties where source_fact_35_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_35_parties as parties where source_fact_35_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_35_parties as parties where source_fact_35_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 1 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 2 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 3 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 4 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 5 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 6 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 7 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 8 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 9 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 10 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 11 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 12 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 13 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 14 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 15 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 16 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 17 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 18 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 19 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties  union all select 20 as place, (null::text)::text as project, ('deployment')::text as owner, (array(select distinct person from unnest(array[('deployment')::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.subject_project := k.key_subject_project;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.request_keys_row_security_stamp() from public;
create or replace function public.search_items_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.search_items%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_2_exists boolean := false;
source_fact_9_present boolean := false; source_fact_9_project text; source_fact_9_owner text; source_fact_9_parties text[];
source_1_present boolean := false;
source_fact_3_exists boolean := false;
source_fact_10_present boolean := false; source_fact_10_project text; source_fact_10_owner text; source_fact_10_parties text[];
source_2_present boolean := false;
source_fact_5_exists boolean := false;
source_fact_12_present boolean := false; source_fact_12_project text; source_fact_12_owner text; source_fact_12_parties text[];
source_3_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_4_exists boolean := false;
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_11_present boolean := false; source_fact_11_project text; source_fact_11_owner text; source_fact_11_parties text[];
source_4_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_6_exists boolean := false;
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_fact_13_present boolean := false; source_fact_13_project text; source_fact_13_owner text; source_fact_13_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.subject_project is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if true then
if (t.kind = 'issue') and (t.id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.id) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_9.present, false), source_home_9.project, source_home_9.owner, source_home_9.parties into source_0_present, source_fact_2_exists, source_fact_9_present, source_fact_9_project, source_fact_9_owner, source_fact_9_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_9 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'document') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.artifacts p where (p.id::text = t.id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id::text = t.id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.subject_project is null and p.owner is null), coalesce(source_home_10.present, false), source_home_10.project, source_home_10.owner, source_home_10.parties into source_1_present, source_fact_3_exists, source_fact_10_present, source_fact_10_project, source_fact_10_owner, source_fact_10_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_10 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'ask') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.asks p where (p.id::text = t.id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.id) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_12.present, false), source_home_12.project, source_home_12.owner, source_home_12.parties into source_2_present, source_fact_5_exists, source_fact_12_present, source_fact_12_project, source_fact_12_owner, source_fact_12_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_12 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'comment') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.comments p where (p.id::text = t.id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = t.id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_11.present, false), source_home_11.project, source_home_11.owner, source_home_11.parties into source_3_present, source_fact_0_values, source_fact_4_exists, source_fact_7_required, source_fact_7_parties, source_fact_11_present, source_fact_11_project, source_fact_11_owner, source_fact_11_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_11 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'message') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.comments p where (p.id::text = t.id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = t.id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_13.present, false), source_home_13.project, source_home_13.owner, source_home_13.parties into source_4_present, source_fact_1_values, source_fact_6_exists, source_fact_8_required, source_fact_8_parties, source_fact_13_present, source_fact_13_project, source_fact_13_owner, source_fact_13_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_13 on true;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select null::text as project where false) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_2_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_9_project)::text as project, (source_fact_9_owner)::text as owner, (source_fact_9_parties)::text[] as parties where source_fact_9_present union all select 1 as place, (source_fact_10_project)::text as project, (source_fact_10_owner)::text as owner, (source_fact_10_parties)::text[] as parties where source_fact_10_present union all select 2 as place, (source_fact_11_project)::text as project, (source_fact_11_owner)::text as owner, (source_fact_11_parties)::text[] as parties where source_fact_11_present union all select 3 as place, (source_fact_12_project)::text as project, (source_fact_12_owner)::text as owner, (source_fact_12_parties)::text[] as parties where source_fact_12_present union all select 4 as place, (source_fact_13_project)::text as project, (source_fact_13_owner)::text as owner, (source_fact_13_parties)::text[] as parties where source_fact_13_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.subject_project := k.key_subject_project;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.search_items_row_security_stamp() from public;
create or replace function public.search_text_versions_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.search_text_versions%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
marked_nobody boolean := false;
source_0_present boolean := false;
source_fact_6_present boolean := false; source_fact_6_project text; source_fact_6_owner text; source_fact_6_parties text[];
source_1_present boolean := false;
source_fact_7_present boolean := false; source_fact_7_project text; source_fact_7_owner text; source_fact_7_parties text[];
source_2_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_5_required boolean := false; source_fact_5_parties text[] := '{}'::text[];
source_fact_8_present boolean := false; source_fact_8_project text; source_fact_8_owner text; source_fact_8_parties text[];
source_3_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_2_exists boolean := false;
source_fact_4_required boolean := false; source_fact_4_parties text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.subject_project is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
marked_nobody := coalesce((t.project_key = '' and not (exists (select from public.asks p where t.kind = 'ask' and p.id::text = t.id) or exists (select from public.comments p where t.kind = 'comment' and p.id::text = t.id))), false);
t := new;
t := new;
if true then
if (t.project_key) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.project_key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_6.present, false), source_home_6.project, source_home_6.owner, source_home_6.parties into source_0_present, source_fact_6_present, source_fact_6_project, source_fact_6_owner, source_fact_6_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_6 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'ask') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.asks p where (p.id::text = t.id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_7.present, false), source_home_7.project, source_home_7.owner, source_home_7.parties into source_1_present, source_fact_7_present, source_fact_7_project, source_fact_7_owner, source_fact_7_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_7 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'comment') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.comments p where (p.id::text = t.id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = t.id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), coalesce(source_home_8.present, false), source_home_8.project, source_home_8.owner, source_home_8.parties into source_2_present, source_fact_1_values, source_fact_3_exists, source_fact_5_required, source_fact_5_parties, source_fact_8_present, source_fact_8_project, source_fact_8_owner, source_fact_8_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_8 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind)) then
if (t.kind = 'message') and (t.id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.id is distinct from old.id or new.kind is distinct from old.kind) then
    perform 1 from public.comments p where (p.id::text = t.id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = t.id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_0_values, source_fact_2_exists, source_fact_4_required, source_fact_4_parties;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select null::text as project where false) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (marked_nobody) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select '!'::text as project where (marked_nobody) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_6_project)::text as project, (source_fact_6_owner)::text as owner, (source_fact_6_parties)::text[] as parties where source_fact_6_present union all select 1 as place, (source_fact_7_project)::text as project, (source_fact_7_owner)::text as owner, (source_fact_7_parties)::text[] as parties where source_fact_7_present union all select 2 as place, (source_fact_8_project)::text as project, (source_fact_8_owner)::text as owner, (source_fact_8_parties)::text[] as parties where source_fact_8_present union all select 3 as place, (null::text)::text as project, (case when t.project_key = '' then 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case when t.project_key = '' then 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.subject_project := k.key_subject_project;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.search_text_versions_row_security_stamp() from public;
create or replace function public.user_threads_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.user_threads%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_9_present boolean := false; source_fact_9_project text; source_fact_9_owner text; source_fact_9_parties text[];
source_1_present boolean := false;
source_fact_6_present boolean := false; source_fact_6_project text; source_fact_6_owner text; source_fact_6_parties text[];
source_2_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_3_exists boolean := false;
source_fact_5_required boolean := false; source_fact_5_parties text[] := '{}'::text[];
source_fact_7_present boolean := false; source_fact_7_project text; source_fact_7_owner text; source_fact_7_parties text[];
source_3_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_2_exists boolean := false;
source_fact_4_required boolean := false; source_fact_4_parties text[] := '{}'::text[];
source_fact_8_present boolean := false; source_fact_8_project text; source_fact_8_owner text; source_fact_8_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.subject_project is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
t := new;
if true then
if (t.project_key) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.project_key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_9.present, false), source_home_9.project, source_home_9.owner, source_home_9.parties into source_0_present, source_fact_9_present, source_fact_9_project, source_fact_9_owner, source_fact_9_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_9 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.thread_id is distinct from old.thread_id)) then
if (t.kind = 'ask') and (t.thread_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.thread_id is distinct from old.thread_id) then
    perform 1 from public.asks p where (p.id = t.thread_id) order by p.id for key share;
  end if;
  select true, true, (p.project_key)::text, (null::text)::text, (null::text[])::text[] into source_1_present, source_fact_6_present, source_fact_6_project, source_fact_6_owner, source_fact_6_parties from public.asks p where (p.id = t.thread_id);
  if not found then source_1_present := false; source_fact_6_present := false; end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.thread_id is distinct from old.thread_id)) then
if (t.kind = 'comment') and (t.thread_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.thread_id is distinct from old.thread_id) then
    perform 1 from public.comments p where (p.id = t.thread_id) order by p.created_at, p.id for key share;
  end if;
  select true, array(select (unnest(p.target_project_keys))::text), coalesce(((p.project_key is null and p.owner is null) or p.target_project_keys is null), false), coalesce((p.target_owner_required), false), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), true, (p.project_key)::text, (p.owner)::text, (p.parties)::text[] into source_2_present, source_fact_1_values, source_fact_3_exists, source_fact_5_required, source_fact_5_parties, source_fact_7_present, source_fact_7_project, source_fact_7_owner, source_fact_7_parties from public.comments p where (p.id = t.thread_id);
  if not found then source_2_present := false; source_fact_1_values := '{}'::text[]; source_fact_3_exists := false; source_fact_5_required := false; source_fact_5_parties := '{}'::text[]; source_fact_7_present := false; end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.thread_id is distinct from old.thread_id)) then
if (t.kind = 'message') and (t.thread_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.kind is distinct from old.kind or new.thread_id is distinct from old.thread_id) then
    perform 1 from public.comments p where (p.id = t.thread_id) order by p.created_at, p.id for key share;
  end if;
  select true, array(select (unnest(p.target_project_keys))::text), coalesce(((p.project_key is null and p.owner is null) or p.target_project_keys is null), false), coalesce((p.target_owner_required), false), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), true, (p.project_key)::text, (p.owner)::text, (p.parties)::text[] into source_3_present, source_fact_0_values, source_fact_2_exists, source_fact_4_required, source_fact_4_parties, source_fact_8_present, source_fact_8_project, source_fact_8_owner, source_fact_8_parties from public.comments p where (p.id = t.thread_id);
  if not found then source_3_present := false; source_fact_0_values := '{}'::text[]; source_fact_2_exists := false; source_fact_4_required := false; source_fact_4_parties := '{}'::text[]; source_fact_8_present := false; end if;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select null::text as project where false) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_2_exists and not source_fact_3_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_4_parties as parties where source_fact_4_required union all select source_fact_5_parties as parties where source_fact_5_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_6_project)::text as project, (source_fact_6_owner)::text as owner, (source_fact_6_parties)::text[] as parties where source_fact_6_present union all select 1 as place, (source_fact_7_project)::text as project, (source_fact_7_owner)::text as owner, (source_fact_7_parties)::text[] as parties where source_fact_7_present union all select 2 as place, (source_fact_8_project)::text as project, (source_fact_8_owner)::text as owner, (source_fact_8_parties)::text[] as parties where source_fact_8_present union all select 3 as place, (source_fact_9_project)::text as project, (source_fact_9_owner)::text as owner, (source_fact_9_parties)::text[] as parties where source_fact_9_present union all select 4 as place, (null::text)::text as project, ('person:' || t.login)::text as owner, (array(select distinct person from unnest(array[('person:' || t.login)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.subject_project := k.key_subject_project;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.user_threads_row_security_stamp() from public;
create or replace function public.write_suggestions_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.write_suggestions%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_22_exists boolean := false;
source_1_present boolean := false;
source_fact_14_values text[] := '{}'::text[];
source_fact_35_exists boolean := false;
source_2_present boolean := false;
source_fact_50_present boolean := false; source_fact_50_project text; source_fact_50_owner text; source_fact_50_parties text[];
source_3_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_21_exists boolean := false;
source_4_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_23_exists boolean := false;
source_5_present boolean := false;
source_fact_15_values text[] := '{}'::text[];
source_fact_36_exists boolean := false;
source_fact_43_exists boolean := false;
source_fact_44_required boolean := false; source_fact_44_parties text[] := '{}'::text[];
source_6_present boolean := false;
source_fact_51_present boolean := false; source_fact_51_project text; source_fact_51_owner text; source_fact_51_parties text[];
source_7_present boolean := false;
source_fact_3_values text[] := '{}'::text[];
source_fact_24_exists boolean := false;
source_fact_37_required boolean := false; source_fact_37_parties text[] := '{}'::text[];
source_8_present boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_25_exists boolean := false;
source_fact_38_required boolean := false; source_fact_38_parties text[] := '{}'::text[];
source_9_present boolean := false;
source_fact_52_present boolean := false; source_fact_52_project text; source_fact_52_owner text; source_fact_52_parties text[];
source_10_present boolean := false;
source_fact_7_values text[] := '{}'::text[];
source_fact_28_exists boolean := false;
source_11_present boolean := false;
source_fact_8_values text[] := '{}'::text[];
source_fact_29_exists boolean := false;
source_12_present boolean := false;
source_fact_5_values text[] := '{}'::text[];
source_fact_16_values text[] := '{}'::text[];
source_fact_26_exists boolean := false;
source_fact_39_required boolean := false; source_fact_39_parties text[] := '{}'::text[];
source_fact_45_required boolean := false; source_fact_45_parties text[] := '{}'::text[];
source_13_present boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_fact_17_values text[] := '{}'::text[];
source_fact_27_exists boolean := false;
source_fact_40_required boolean := false; source_fact_40_parties text[] := '{}'::text[];
source_fact_46_required boolean := false; source_fact_46_parties text[] := '{}'::text[];
source_14_present boolean := false;
source_fact_9_values text[] := '{}'::text[];
source_fact_18_values text[] := '{}'::text[];
source_fact_30_exists boolean := false;
source_fact_41_required boolean := false; source_fact_41_parties text[] := '{}'::text[];
source_fact_47_required boolean := false; source_fact_47_parties text[] := '{}'::text[];
source_15_present boolean := false;
source_fact_10_values text[] := '{}'::text[];
source_fact_19_values text[] := '{}'::text[];
source_fact_31_exists boolean := false;
source_fact_42_required boolean := false; source_fact_42_parties text[] := '{}'::text[];
source_fact_48_required boolean := false; source_fact_48_parties text[] := '{}'::text[];
source_16_present boolean := false;
source_fact_11_values text[] := '{}'::text[];
source_fact_20_values text[] := '{}'::text[];
source_fact_32_exists boolean := false;
source_fact_49_required boolean := false; source_fact_49_parties text[] := '{}'::text[];
source_17_present boolean := false;
source_fact_12_values text[] := '{}'::text[];
source_fact_33_exists boolean := false;
source_18_present boolean := false;
source_fact_13_values text[] := '{}'::text[];
source_fact_34_exists boolean := false;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) and (t.suggested_kind = 'session' and t.suggested_id is not null) then
  perform 1 from public.agent_sessions named where named.id = t.suggested_id for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext(t.suggested_id));
  end if;
end if;
t := new;
t := new;
if true then
if (t.suggested_project_key) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.suggested_project_key) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_0_present, source_fact_1_values, source_fact_22_exists;
end if;
end if;
if true then
if (t.suggested_kind = 'project') and (t.suggested_id) is not null then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.suggested_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.key)::text from source_rows p), exists (select from source_rows p where p.key is null) into source_1_present, source_fact_14_values, source_fact_35_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing) then
if (t.source_issue_key) is not null then
  if tg_op = 'INSERT' or replacing then
    perform 1 from public.issues p where (p.key = t.source_issue_key) order by p.key for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.source_issue_key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_50.present, false), source_home_50.project, source_home_50.owner, source_home_50.parties into source_2_present, source_fact_50_present, source_fact_50_project, source_fact_50_owner, source_fact_50_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_50 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing) then
if (t.suggested_issue_key) is not null then
  if tg_op = 'INSERT' or replacing then
    perform 1 from public.issues p where (p.key = t.suggested_issue_key) order by p.key for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.suggested_issue_key) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_3_present, source_fact_0_values, source_fact_21_exists;
end if;
end if;
if true then
if (t.suggested_kind = 'issue') and (t.suggested_id) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.suggested_id) order by p.key) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_4_present, source_fact_2_values, source_fact_23_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'session') and (t.suggested_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.agent_sessions p where (p.id = t.suggested_id) order by p.id for key share;
  end if;
  select true, array(select (p.project_key)::text), coalesce((p.project_key is null and p.owner is null), false), true, coalesce((p.project_key is null and p.owner is not null), false), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_5_present, source_fact_15_values, source_fact_36_exists, source_fact_43_exists, source_fact_44_required, source_fact_44_parties from public.agent_sessions p where (p.id = t.suggested_id);
  if not found then source_5_present := false; source_fact_15_values := '{}'::text[]; source_fact_36_exists := false; source_fact_43_exists := false; source_fact_44_required := false; source_fact_44_parties := '{}'::text[]; end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_artifact_id is distinct from old.source_artifact_id)) then
if (t.source_artifact_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_artifact_id is distinct from old.source_artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.source_artifact_id) order by p.id for key share;
  end if;
  select true, true, (p.subject_project)::text, (p.owner)::text, (p.parties)::text[] into source_6_present, source_fact_51_present, source_fact_51_project, source_fact_51_owner, source_fact_51_parties from public.artifacts p where (p.id = t.source_artifact_id);
  if not found then source_6_present := false; source_fact_51_present := false; end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind in ('artifact', 'document')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.artifacts p where ((p.ref_key = t.suggested_id or p.id::text = t.suggested_id)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where ((p.ref_key = t.suggested_id or p.id::text = t.suggested_id)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_7_present, source_fact_3_values, source_fact_24_exists, source_fact_37_required, source_fact_37_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block')) then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.artifacts p where (p.ref_key = split_part(t.suggested_id, '#', 1)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.ref_key = split_part(t.suggested_id, '#', 1)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.subject_project)::text from source_rows p), exists (select from source_rows p where p.subject_project is null and p.owner is null), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_8_present, source_fact_4_values, source_fact_25_exists, source_fact_38_required, source_fact_38_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.source_ask_id is distinct from old.source_ask_id)) then
if (t.source_ask_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.source_ask_id is distinct from old.source_ask_id) then
    perform 1 from public.asks p where (p.id = t.source_ask_id) order by p.id for key share;
  end if;
  select true, true, (p.project_key)::text, (null::text)::text, (null::text[])::text[] into source_9_present, source_fact_52_present, source_fact_52_project, source_fact_52_owner, source_fact_52_parties from public.asks p where (p.id = t.source_ask_id);
  if not found then source_9_present := false; source_fact_52_present := false; end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'ask') and (t.suggested_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.asks p where (p.id::text = t.suggested_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = t.suggested_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_10_present, source_fact_7_values, source_fact_28_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.suggested_id like 'ask/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.asks p where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_11_present, source_fact_8_values, source_fact_29_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'comment') and (t.suggested_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.comments p where (p.id::text = t.suggested_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = t.suggested_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_12_present, source_fact_5_values, source_fact_16_values, source_fact_26_exists, source_fact_39_required, source_fact_39_parties, source_fact_45_required, source_fact_45_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.suggested_id like 'comment/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.comments p where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_13_present, source_fact_6_values, source_fact_17_values, source_fact_27_exists, source_fact_40_required, source_fact_40_parties, source_fact_46_required, source_fact_46_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'message') and (t.suggested_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.comments p where (p.id::text = t.suggested_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = t.suggested_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_14_present, source_fact_9_values, source_fact_18_values, source_fact_30_exists, source_fact_41_required, source_fact_41_parties, source_fact_47_required, source_fact_47_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block')) and (t.suggested_id like 'message/%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.comments p where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_15_present, source_fact_10_values, source_fact_19_values, source_fact_31_exists, source_fact_42_required, source_fact_42_parties, source_fact_48_required, source_fact_48_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'result') and (t.suggested_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.check_results p where (p.id::text = t.suggested_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.check_results p where (p.id::text = t.suggested_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from source_rows p where (p.project_key is null) or p.target_project_keys is null), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_16_present, source_fact_11_values, source_fact_20_values, source_fact_32_exists, source_fact_49_required, source_fact_49_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'component') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.components p where (p.project_key || '/' || p.id = t.suggested_id) order by p.project_key, p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.components p where (p.project_key || '/' || p.id = t.suggested_id) order by p.project_key, p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_17_present, source_fact_12_values, source_fact_33_exists;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind)) then
if (t.suggested_kind = 'handoff') and (t.suggested_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.suggested_id is distinct from old.suggested_id or new.suggested_kind is distinct from old.suggested_kind) then
    perform 1 from public.handoffs p where (p.id::text = t.suggested_id) and (p.id = (case when (t.suggested_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.suggested_id)::uuid end)) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.handoffs p where (p.id::text = t.suggested_id) and (p.id = (case when (t.suggested_id) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.suggested_id)::uuid end)) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null) into source_18_present, source_fact_13_values, source_fact_34_exists;
end if;
end if;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select null::text as project where false) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (true) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  if exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when (not (not source_fact_21_exists and not source_fact_22_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists and not source_fact_34_exists and not source_fact_35_exists and not source_fact_36_exists and not source_fact_23_exists and not source_fact_24_exists and not source_fact_25_exists and not source_fact_26_exists and not source_fact_27_exists and not source_fact_28_exists and not source_fact_29_exists and not source_fact_30_exists and not source_fact_31_exists and not source_fact_32_exists and not source_fact_33_exists and not source_fact_34_exists and not source_fact_35_exists and not source_fact_36_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (true))) and not (exists (select from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(source_fact_20_values) as project union all select '!'::text as project where (t.source_issue_key is not null) and not source_2_present or (t.source_artifact_id is not null) and not source_6_present or (t.source_ask_id is not null) and not source_9_present or (t.suggested_issue_key is not null) and not source_3_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(source_fact_1_values) as project union all select unnest(source_fact_2_values) as project union all select unnest(source_fact_3_values) as project union all select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project union all select unnest(source_fact_7_values) as project union all select unnest(source_fact_8_values) as project union all select unnest(source_fact_9_values) as project union all select unnest(source_fact_10_values) as project union all select unnest(source_fact_11_values) as project union all select unnest(source_fact_12_values) as project union all select unnest(source_fact_13_values) as project union all select unnest(source_fact_14_values) as project union all select unnest(source_fact_15_values) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(source_fact_20_values) as project union all select '!'::text as project where (t.source_issue_key is not null) and not source_2_present or (t.source_artifact_id is not null) and not source_6_present or (t.source_ask_id is not null) and not source_9_present or (t.suggested_issue_key is not null) and not source_3_present union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select '{}'::text[] as parties where (t.suggested_kind = 'session' and t.suggested_id is not null) and not source_fact_43_exists union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select '{}'::text[] as parties where (t.suggested_kind = 'session' and t.suggested_id is not null) and not source_fact_43_exists union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_38_parties as parties where source_fact_38_required union all select source_fact_39_parties as parties where source_fact_39_required union all select source_fact_40_parties as parties where source_fact_40_required union all select source_fact_41_parties as parties where source_fact_41_required union all select source_fact_42_parties as parties where source_fact_42_required union all select '{}'::text[] as parties where (t.suggested_kind = 'session' and t.suggested_id is not null) and not source_fact_43_exists union all select source_fact_44_parties as parties where source_fact_44_required union all select source_fact_45_parties as parties where source_fact_45_required union all select source_fact_46_parties as parties where source_fact_46_required union all select source_fact_47_parties as parties where source_fact_47_required union all select source_fact_48_parties as parties where source_fact_48_required union all select source_fact_49_parties as parties where source_fact_49_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_50_project)::text as project, (source_fact_50_owner)::text as owner, (source_fact_50_parties)::text[] as parties where source_fact_50_present union all select 1 as place, (source_fact_51_project)::text as project, (source_fact_51_owner)::text as owner, (source_fact_51_parties)::text[] as parties where source_fact_51_present union all select 2 as place, (source_fact_52_project)::text as project, (source_fact_52_owner)::text as owner, (source_fact_52_parties)::text[] as parties where source_fact_52_present union all select 3 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.source_issue_key is not null) and not source_2_present or (t.source_artifact_id is not null) and not source_6_present or (t.source_ask_id is not null) and not source_9_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
return new;
end
$$;
revoke all on function public.write_suggestions_row_security_stamp() from public;
create or replace function public.comments_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare started text[]; passed bigint;
begin
if tg_op = 'INSERT' then
update public.broadcasts p set "project_key" = p."project_key" from (select (new).*) t where p.id = t.broadcast_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_broadcasts', (coalesce(nullif(current_setting('dispatch.keys_passed_broadcasts', true), ''), '0')::bigint + passed)::text, true);
end if;
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then return null; end if;
  if (old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null)) or (old.target_project_keys is null and new.target_project_keys is not null and new.project_key is not distinct from old.project_key and new.owner is not distinct from old.owner and new.parties is not distinct from old.parties and new.id is not distinct from old.id and new.broadcast_id is not distinct from old.broadcast_id) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
    if not (started && array['comments', 'going_request_sources', 'going_request_posts', 'search_text_versions', 'broadcasts', 'embeddings', 'comment_acceptances', 'comment_block_state', 'comment_block_texts', 'comment_blocks', 'comment_fallback_copies', 'comment_mentions', 'comment_send_request_keys', 'comment_thread_follows', 'embedding_window_states', 'going_events', 'item_person_mentions', 'kept_delivery_expiries', 'search_items', 'user_agent_comment_thread_dismissed', 'user_threads', 'write_suggestions']) then return null; end if;
  end if;
  perform 1 from public.comments held where held.ctid = new.ctid for update;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from (select t.* from public.going_request_sources t, (select (new).*) p where (t.kind = 'comment' and p.id::text = t.item_id) or (t.kind = 'message' and p.id::text = t.item_id)) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from (select t.* from public.going_request_sources t, (select (old).*) p where (t.kind = 'comment' and p.id::text = t.item_id) or (t.kind = 'message' and p.id::text = t.item_id)) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from (select t.* from public.going_request_posts t, (select (new).*) p where p.id = t.comment_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from (select t.* from public.going_request_posts t, (select (old).*) p where p.id = t.comment_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'comments' = any(started)) then
if current_setting('dispatch.key_fill', true) is distinct from 'comments' then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.comments p, (select (new).*) t where (p.direct_session_id is not null and p.project_key is null and (p.answers = t.id or p.answers is null and p.reply_to = t.id)) and not ((p.project_key is null and p.owner is null) or p.target_project_keys is null) order by p.created_at, p.id for update of p;
end if;
update public.comments p set "project_key" = p."project_key" from (select (new).*) t where (p.direct_session_id is not null and p.project_key is null and (p.answers = t.id or p.answers is null and p.reply_to = t.id)) and not ((p.project_key is null and p.owner is null) or p.target_project_keys is null);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comments', (coalesce(nullif(current_setting('dispatch.keys_passed_comments', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'comments' = any(started)) then
if current_setting('dispatch.key_fill', true) is distinct from 'comments' then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.comments p, (select (old).*) t where (p.direct_session_id is not null and p.project_key is null and (p.answers = t.id or p.answers is null and p.reply_to = t.id)) and not ((p.project_key is null and p.owner is null) or p.target_project_keys is null) order by p.created_at, p.id for update of p;
end if;
update public.comments p set "project_key" = p."project_key" from (select (old).*) t where (p.direct_session_id is not null and p.project_key is null and (p.answers = t.id or p.answers is null and p.reply_to = t.id)) and not ((p.project_key is null and p.owner is null) or p.target_project_keys is null);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comments', (coalesce(nullif(current_setting('dispatch.keys_passed_comments', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (new).*) p where (t.kind = 'comment' and p.id::text = t.item_id) or (t.kind = 'message' and p.id::text = t.item_id);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_going_request_sources', (coalesce(nullif(current_setting('dispatch.keys_passed_going_request_sources', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (old).*) p where (t.kind = 'comment' and p.id::text = t.item_id) or (t.kind = 'message' and p.id::text = t.item_id);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_going_request_sources', (coalesce(nullif(current_setting('dispatch.keys_passed_going_request_sources', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
update public.going_request_posts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_going_request_posts', (coalesce(nullif(current_setting('dispatch.keys_passed_going_request_posts', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
update public.going_request_posts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_going_request_posts', (coalesce(nullif(current_setting('dispatch.keys_passed_going_request_posts', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'search_text_versions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.search_text_versions t, (select (new).*) p where (t.kind = 'comment' and p.id::text = t.id) or (t.kind = 'message' and p.id::text = t.id) order by t.kind, t.id, t.event_seq for update of t;
end if;
update public.search_text_versions t set "subject_project" = t."subject_project" from (select (new).*) p where (t.kind = 'comment' and p.id::text = t.id) or (t.kind = 'message' and p.id::text = t.id);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_search_text_versions', (coalesce(nullif(current_setting('dispatch.keys_passed_search_text_versions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_text_versions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.search_text_versions t, (select (old).*) p where (t.kind = 'comment' and p.id::text = t.id) or (t.kind = 'message' and p.id::text = t.id) order by t.kind, t.id, t.event_seq for update of t;
end if;
update public.search_text_versions t set "subject_project" = t."subject_project" from (select (old).*) p where (t.kind = 'comment' and p.id::text = t.id) or (t.kind = 'message' and p.id::text = t.id);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_search_text_versions', (coalesce(nullif(current_setting('dispatch.keys_passed_search_text_versions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.broadcast_id is distinct from old.broadcast_id) and (started is null or 'broadcasts' = any(started)) then
update public.broadcasts p set "project_key" = p."project_key" from (select (new).*) t where p.id = t.broadcast_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_broadcasts', (coalesce(nullif(current_setting('dispatch.keys_passed_broadcasts', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.broadcast_id is distinct from old.broadcast_id) and (started is null or 'broadcasts' = any(started)) then
update public.broadcasts p set "project_key" = p."project_key" from (select (old).*) t where p.id = t.broadcast_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_broadcasts', (coalesce(nullif(current_setting('dispatch.keys_passed_broadcasts', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.embeddings t, (select (new).*) p where split_part(t.id, '#', 1) = 'comment/' || p.id::text and t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "subject_project" = t."subject_project" from (select (new).*) p where split_part(t.id, '#', 1) = 'comment/' || p.id::text and t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_embeddings', (coalesce(nullif(current_setting('dispatch.keys_passed_embeddings', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.embeddings t, (select (old).*) p where split_part(t.id, '#', 1) = 'comment/' || p.id::text and t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "subject_project" = t."subject_project" from (select (old).*) p where split_part(t.id, '#', 1) = 'comment/' || p.id::text and t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_embeddings', (coalesce(nullif(current_setting('dispatch.keys_passed_embeddings', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'comment_acceptances' = any(started)) then
update public.comment_acceptances t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_acceptances', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_acceptances', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_acceptances' = any(started)) then
update public.comment_acceptances t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_acceptances', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_acceptances', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'comment_block_state' = any(started)) then
update public.comment_block_state t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_block_state', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_block_state', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_block_state' = any(started)) then
update public.comment_block_state t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_block_state', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_block_state', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'comment_block_texts' = any(started)) then
update public.comment_block_texts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_block_texts', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_block_texts', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_block_texts' = any(started)) then
update public.comment_block_texts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_block_texts', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_block_texts', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'comment_blocks' = any(started)) then
update public.comment_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_blocks', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_blocks', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_blocks' = any(started)) then
update public.comment_blocks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_blocks', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_blocks', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'comment_fallback_copies' = any(started)) then
update public.comment_fallback_copies t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_fallback_copies', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_fallback_copies', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_fallback_copies' = any(started)) then
update public.comment_fallback_copies t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_fallback_copies', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_fallback_copies', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'comment_mentions' = any(started)) then
update public.comment_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_mentions', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_mentions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_mentions' = any(started)) then
update public.comment_mentions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_mentions', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_mentions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'comment_send_request_keys' = any(started)) then
update public.comment_send_request_keys t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_send_request_keys', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_send_request_keys', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_send_request_keys' = any(started)) then
update public.comment_send_request_keys t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_send_request_keys', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_send_request_keys', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'comment_thread_follows' = any(started)) then
update public.comment_thread_follows t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_thread_follows', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_thread_follows', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_thread_follows' = any(started)) then
update public.comment_thread_follows t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_thread_follows', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_thread_follows', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.owner_key = 'comment/' || p.id::text and t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_embedding_window_states', (coalesce(nullif(current_setting('dispatch.keys_passed_embedding_window_states', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (old).*) p where t.owner_key = 'comment/' || p.id::text and t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_embedding_window_states', (coalesce(nullif(current_setting('dispatch.keys_passed_embedding_window_states', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where (t.name = 'item' and (t.data ->> 'kind') = 'comment' and p.id::text = (t.data ->> 'id')) or (t.name = 'item' and (t.data ->> 'kind') = 'message' and p.id::text = (t.data ->> 'id'));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_going_events', (coalesce(nullif(current_setting('dispatch.keys_passed_going_events', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (old).*) p where (t.name = 'item' and (t.data ->> 'kind') = 'comment' and p.id::text = (t.data ->> 'id')) or (t.name = 'item' and (t.data ->> 'kind') = 'message' and p.id::text = (t.data ->> 'id'));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_going_events', (coalesce(nullif(current_setting('dispatch.keys_passed_going_events', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_item_person_mentions', (coalesce(nullif(current_setting('dispatch.keys_passed_item_person_mentions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_item_person_mentions', (coalesce(nullif(current_setting('dispatch.keys_passed_item_person_mentions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'kept_delivery_expiries' = any(started)) then
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (new).*) p where (t.post_kind = 'comment' and p.id = t.post_id) or (t.post_kind in ('message', 'broadcast') and p.id = t.post_id);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_kept_delivery_expiries', (coalesce(nullif(current_setting('dispatch.keys_passed_kept_delivery_expiries', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'kept_delivery_expiries' = any(started)) then
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (old).*) p where (t.post_kind = 'comment' and p.id = t.post_id) or (t.post_kind in ('message', 'broadcast') and p.id = t.post_id);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_kept_delivery_expiries', (coalesce(nullif(current_setting('dispatch.keys_passed_kept_delivery_expiries', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where (t.kind = 'comment' and p.id::text = t.id) or (t.kind = 'message' and p.id::text = t.id);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_search_items', (coalesce(nullif(current_setting('dispatch.keys_passed_search_items', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (old).*) p where (t.kind = 'comment' and p.id::text = t.id) or (t.kind = 'message' and p.id::text = t.id);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_search_items', (coalesce(nullif(current_setting('dispatch.keys_passed_search_items', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'user_agent_comment_thread_dismissed' = any(started)) then
update public.user_agent_comment_thread_dismissed t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_user_agent_comment_thread_dismissed', (coalesce(nullif(current_setting('dispatch.keys_passed_user_agent_comment_thread_dismissed', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_agent_comment_thread_dismissed' = any(started)) then
update public.user_agent_comment_thread_dismissed t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_user_agent_comment_thread_dismissed', (coalesce(nullif(current_setting('dispatch.keys_passed_user_agent_comment_thread_dismissed', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (new).*) p where (t.kind = 'comment' and p.id = t.thread_id) or (t.kind = 'message' and p.id = t.thread_id);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_user_threads', (coalesce(nullif(current_setting('dispatch.keys_passed_user_threads', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (old).*) p where (t.kind = 'comment' and p.id = t.thread_id) or (t.kind = 'message' and p.id = t.thread_id);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_user_threads', (coalesce(nullif(current_setting('dispatch.keys_passed_user_threads', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where (t.suggested_kind = 'comment' and p.id::text = t.suggested_id) or (split_part(t.suggested_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.suggested_id collate "C" >= 'comment/' || p.id::text and t.suggested_id collate "C" < 'comment/' || p.id::text || '0' and t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) or (t.suggested_kind = 'message' and p.id::text = t.suggested_id) or (split_part(t.suggested_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.suggested_id collate "C" >= 'message/' || p.id::text and t.suggested_id collate "C" < 'message/' || p.id::text || '0' and t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'message/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_write_suggestions', (coalesce(nullif(current_setting('dispatch.keys_passed_write_suggestions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where (t.suggested_kind = 'comment' and p.id::text = t.suggested_id) or (split_part(t.suggested_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.suggested_id collate "C" >= 'comment/' || p.id::text and t.suggested_id collate "C" < 'comment/' || p.id::text || '0' and t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2)) or (t.suggested_kind = 'message' and p.id::text = t.suggested_id) or (split_part(t.suggested_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.suggested_id collate "C" >= 'message/' || p.id::text and t.suggested_id collate "C" < 'message/' || p.id::text || '0' and t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'message/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_write_suggestions', (coalesce(nullif(current_setting('dispatch.keys_passed_write_suggestions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
end if;
return null;
end
$$;
revoke all on function public.comments_row_security_propagate() from public;
create or replace function public.messages_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[]; passed bigint;
begin
if tg_op = 'INSERT' then
update public.broadcasts p set "project_key" = p."project_key" from (select (new).*) t where p.id = t.broadcast_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_broadcasts', (coalesce(nullif(current_setting('dispatch.keys_passed_broadcasts', true), ''), '0')::bigint + passed)::text, true);
end if;
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then return null; end if;
  if (old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null)) or (old.target_project_keys is null and new.target_project_keys is not null and new.project_key is not distinct from old.project_key and new.owner is not distinct from old.owner and new.parties is not distinct from old.parties and new.id is not distinct from old.id and new.broadcast_id is not distinct from old.broadcast_id) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
    if not (started && array['messages', 'broadcasts', 'message_block_state', 'message_blocks', 'message_send_request_keys', 'user_agent_thread_dismissed']) then return null; end if;
  end if;
  perform 1 from public.messages held where held.ctid = new.ctid for update;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'messages' = any(started)) then
if current_setting('dispatch.key_fill', true) is distinct from 'messages' then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.messages p, (select (new).*) t where (p.in_reply_to = t.id and p.project_key is null) and not ((p.project_key is null and p.owner is null) or p.target_project_keys is null) order by p.created_at, p.id for update of p;
end if;
update public.messages p set "project_key" = p."project_key" from (select (new).*) t where (p.in_reply_to = t.id and p.project_key is null) and not ((p.project_key is null and p.owner is null) or p.target_project_keys is null);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_messages', (coalesce(nullif(current_setting('dispatch.keys_passed_messages', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'messages' = any(started)) then
if current_setting('dispatch.key_fill', true) is distinct from 'messages' then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.messages p, (select (old).*) t where (p.in_reply_to = t.id and p.project_key is null) and not ((p.project_key is null and p.owner is null) or p.target_project_keys is null) order by p.created_at, p.id for update of p;
end if;
update public.messages p set "project_key" = p."project_key" from (select (old).*) t where (p.in_reply_to = t.id and p.project_key is null) and not ((p.project_key is null and p.owner is null) or p.target_project_keys is null);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_messages', (coalesce(nullif(current_setting('dispatch.keys_passed_messages', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
end if;
if (new.broadcast_id is distinct from old.broadcast_id) and (started is null or 'broadcasts' = any(started)) then
update public.broadcasts p set "project_key" = p."project_key" from (select (new).*) t where p.id = t.broadcast_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_broadcasts', (coalesce(nullif(current_setting('dispatch.keys_passed_broadcasts', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.broadcast_id is distinct from old.broadcast_id) and (started is null or 'broadcasts' = any(started)) then
update public.broadcasts p set "project_key" = p."project_key" from (select (old).*) t where p.id = t.broadcast_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_broadcasts', (coalesce(nullif(current_setting('dispatch.keys_passed_broadcasts', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'message_block_state' = any(started)) then
update public.message_block_state t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_message_block_state', (coalesce(nullif(current_setting('dispatch.keys_passed_message_block_state', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'message_block_state' = any(started)) then
update public.message_block_state t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_message_block_state', (coalesce(nullif(current_setting('dispatch.keys_passed_message_block_state', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'message_blocks' = any(started)) then
update public.message_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_message_blocks', (coalesce(nullif(current_setting('dispatch.keys_passed_message_blocks', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'message_blocks' = any(started)) then
update public.message_blocks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_message_blocks', (coalesce(nullif(current_setting('dispatch.keys_passed_message_blocks', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'message_send_request_keys' = any(started)) then
update public.message_send_request_keys t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_message_send_request_keys', (coalesce(nullif(current_setting('dispatch.keys_passed_message_send_request_keys', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'message_send_request_keys' = any(started)) then
update public.message_send_request_keys t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_message_send_request_keys', (coalesce(nullif(current_setting('dispatch.keys_passed_message_send_request_keys', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'user_agent_thread_dismissed' = any(started)) then
update public.user_agent_thread_dismissed t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_user_agent_thread_dismissed', (coalesce(nullif(current_setting('dispatch.keys_passed_user_agent_thread_dismissed', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_agent_thread_dismissed' = any(started)) then
update public.user_agent_thread_dismissed t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_user_agent_thread_dismissed', (coalesce(nullif(current_setting('dispatch.keys_passed_user_agent_thread_dismissed', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
end if;
return null;
end
$$;
revoke all on function public.messages_row_security_propagate() from public;
create or replace function public.comments_direct_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.comments%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
  facts_kept boolean := false;
  awaited boolean := false; recipient_awaited boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_2_exists boolean := false;
source_fact_6_values text[] := '{}'::text[];
source_1_present boolean := false;
source_fact_0_exists boolean := false;
source_fact_1_exists boolean := false;
source_fact_4_values text[] := '{}'::text[];
source_fact_5_values text[] := '{}'::text[];
source_fact_7_required boolean := false; source_fact_7_parties text[] := '{}'::text[];
source_fact_8_required boolean := false; source_fact_8_parties text[] := '{}'::text[];
source_2_present boolean := false;
source_fact_3_values text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := (new.author is distinct from old.author or new.body is distinct from old.body or new.direct_session_id is distinct from old.direct_session_id or new.answers is distinct from old.answers or new.reply_to is distinct from old.reply_to or new.replies_to_quote is distinct from old.replies_to_quote or new.replies_to_block is distinct from old.replies_to_block or new.writer_origin is distinct from old.writer_origin or new.writer_person is distinct from old.writer_person or new.writer_project is distinct from old.writer_project or new.writer_recorded is distinct from old.writer_recorded); copy_replacing := (new.answers is distinct from old.answers or new.reply_to is distinct from old.reply_to or new.replies_to_quote is distinct from old.replies_to_quote or new.replies_to_block is distinct from old.replies_to_block); was_unfilled := (old.project_key is null and old.owner is null) or old.target_project_keys is null; end if;
if tg_op = 'UPDATE' and old.moved and current_setting('dispatch.key_fill', true) is distinct from 'comments' then
  new.writer_project := old.writer_project;
  new.writer_person := old.writer_person;
  new.writer_recorded := old.writer_recorded;
  new.writer_decides := old.writer_decides;
  new.writer_project_known := old.writer_project_known;
  new.writer_origin := old.writer_origin;
  new.recipient_project := old.recipient_project;
  new.recipient_person := old.recipient_person;
  new.recipient_decided := old.recipient_decided;
  if was_unfilled then
    new.project_key := old.project_key;
    new.owner := old.owner;
    new.parties := old.parties;
    new.target_project_keys := old.target_project_keys;
    new.target_owner_required := old.target_owner_required;
    new.target_parties := old.target_parties;
    new.copied_project_keys := old.copied_project_keys;
    new.copied_owner_required := old.copied_owner_required;
    new.copied_parties := old.copied_parties;
    return new;
  end if;
  facts_kept := true;
  replacing := false;
end if;
t := new;
if not facts_kept then
t := new;
if tg_op = 'INSERT' or replacing then
  new.writer_origin := null;
  if nullif(current_setting('dispatch.viewer_open', true), '') is not null then
    new.writer_project := public.dispatch_viewer_project();
    new.writer_person := public.dispatch_viewer_person();
    new.writer_recorded := true;
  else
    new.writer_project := (t.author)->>'project';
    new.writer_person := case when (t.author)->>'kind' = 'user' then (t.author)->>'id' end;
    new.writer_recorded := false;
  end if;
else
  new.writer_origin := old.writer_origin;
end if;
if tg_op = 'INSERT' or (new.direct_session_id is distinct from old.direct_session_id) then
  select named.recipient_project, named.recipient_person, named.recipient_sight, named.awaited into new.recipient_project, new.recipient_person, new.recipient_decided, recipient_awaited from public.dispatch_recipient_keys(('session:' || t.direct_session_id)::text, true) named;
  if new.recipient_decided = 'unseen' then
    select named.recipient_project, named.recipient_person into new.recipient_project, new.recipient_person from public.dispatch_recipient_keys(('session:' || t.direct_session_id)::text, false) named;
  end if;
elsif old.recipient_decided is not null then
  new.recipient_project := old.recipient_project;
  new.recipient_person := old.recipient_person;
  new.recipient_decided := old.recipient_decided;
else
  select named.recipient_project, named.recipient_person, named.recipient_sight, named.awaited into new.recipient_project, new.recipient_person, new.recipient_decided, recipient_awaited from public.dispatch_recipient_keys(('session:' || t.direct_session_id)::text, false) named;
end if;
t := new;
if tg_op = 'INSERT' or replacing or was_unfilled or new.writer_project_known is null then
  select * into recorded_writer from public.dispatch_writer_keys((t.author)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text, ('session:' || t.direct_session_id)::text, t.recipient_decided is not null, case when t.recipient_decided is distinct from 'unseen' then t.recipient_project end, case when t.recipient_decided is distinct from 'unseen' then t.recipient_person end, t.writer_origin);
  awaited := recorded_writer.awaited or recorded_writer.project_key is null and recipient_awaited;
end if;
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := recorded_writer.writer_project;
  new.writer_project_known := recorded_writer.writer_project_known;
end if;
end if;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id or new.author is distinct from old.author or new.body is distinct from old.body or new.direct_session_id is distinct from old.direct_session_id or new.issue_key is distinct from old.issue_key) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.direct_session_id is not null) and (t.issue_key is null) and (t.artifact_id is null) and (t.author ->> 'kind' = 'system') and (t.author ->> 'id' = 'dispatch-reviewer') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id or new.author is distinct from old.author or new.body is distinct from old.body or new.direct_session_id is distinct from old.direct_session_id or new.issue_key is distinct from old.issue_key) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.asks p where (p.id = substring(t.body from '([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}) again, so that')::uuid) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id = substring(t.body from '([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}) again, so that')::uuid) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null) or p.project_key = '!'), array(select (p.project_key)::text from source_rows p) into source_0_present, source_fact_2_exists, source_fact_6_values;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null))) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.answers is distinct from old.answers or new.artifact_id is distinct from old.artifact_id or new.direct_session_id is distinct from old.direct_session_id or new.issue_key is distinct from old.issue_key or new.replies_to_block is distinct from old.replies_to_block or new.replies_to_quote is distinct from old.replies_to_quote or new.reply_to is distinct from old.reply_to) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null) then
if (t.direct_session_id is not null) and (t.issue_key is null) and (t.artifact_id is null) and ((t.replies_to_quote is not null or t.replies_to_block is not null)) and (coalesce(t.answers, t.reply_to)) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.answers is distinct from old.answers or new.artifact_id is distinct from old.artifact_id or new.direct_session_id is distinct from old.direct_session_id or new.issue_key is distinct from old.issue_key or new.replies_to_block is distinct from old.replies_to_block or new.replies_to_quote is distinct from old.replies_to_quote or new.reply_to is distinct from old.reply_to) or (('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null)) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null then
    perform 1 from public.comments p where (p.id = coalesce(t.answers, t.reply_to)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id = coalesce(t.answers, t.reply_to)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), exists (select from source_rows p where ((p.project_key is null and p.owner is null) or p.target_project_keys is null) or '!' = any(p.target_project_keys)), array(select (p.project_key)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_1_present, source_fact_0_exists, source_fact_1_exists, source_fact_4_values, source_fact_5_values, source_fact_7_required, source_fact_7_parties, source_fact_8_required, source_fact_8_parties;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.answers is distinct from old.answers or new.artifact_id is distinct from old.artifact_id or new.direct_session_id is distinct from old.direct_session_id or new.issue_key is distinct from old.issue_key or new.reply_to is distinct from old.reply_to)) then
if (t.direct_session_id is not null) and (t.issue_key is null) and (t.artifact_id is null) and (coalesce(t.answers, t.reply_to)) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.answers is distinct from old.answers or new.artifact_id is distinct from old.artifact_id or new.direct_session_id is distinct from old.direct_session_id or new.issue_key is distinct from old.issue_key or new.reply_to is distinct from old.reply_to) then
    perform 1 from public.comments p where (p.id = coalesce(t.answers, t.reply_to)) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.parties, p.project_key from public.comments p where (p.id = coalesce(t.answers, t.reply_to)) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (unnest(p.parties))::text from source_rows p where p.project_key is null) into source_2_present, source_fact_3_values;
end if;
end if;
copy_pending := ('!' = any(new.target_project_keys)) and (new.copied_project_keys is null or array_position(new.copied_project_keys, null) is not null);
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) or copy_pending then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project) source where project <> '!') copied where project is not null and project <> '' order by project);
  if not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_2_exists and not ((t.direct_session_id is not null and t.issue_key is null and t.artifact_id is null and t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_0_present)) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) or copy_pending then
  if exists (select from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select new.copied_parties as parties where new.copied_owner_required) copied) then
    new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
    new.copied_owner_required := true;
  else
    new.copied_parties := '{}'::text[];
    new.copied_owner_required := false;
  end if;
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
if array_position(t.copied_project_keys, null) is null then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then array(select distinct person from (select unnest(home.parties) as person union all select unnest(source_fact_3_values) as person union all select unnest(array['conversation:session:' || substring('session:' || t.direct_session_id from 9), coalesce('conversation:project:' || t.recipient_project, 'person:' || t.recipient_person)]) as person where t.recipient_decided = 'unseen') thread where (person like 'person:%' or person like 'conversation:%') order by person) end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_2_exists and not ((t.direct_session_id is not null and t.issue_key is null and t.artifact_id is null and t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_0_present)))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.direct_session_id is not null and t.issue_key is null and t.artifact_id is null and t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.direct_session_id is not null and t.issue_key is null and t.artifact_id is null and t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 1 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then array(select distinct person from (select unnest(home.parties) as person union all select unnest(source_fact_3_values) as person union all select unnest(array['conversation:session:' || substring('session:' || t.direct_session_id from 9), coalesce('conversation:project:' || t.recipient_project, 'person:' || t.recipient_person)]) as person where t.recipient_decided = 'unseen') thread where (person like 'person:%' or person like 'conversation:%') order by person) end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_2_exists and not ((t.direct_session_id is not null and t.issue_key is null and t.artifact_id is null and t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_0_present)))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.direct_session_id is not null and t.issue_key is null and t.artifact_id is null and t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_0_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.direct_session_id is not null and t.issue_key is null and t.artifact_id is null and t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_0_present) union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_4_values) as project union all select unnest(source_fact_5_values) as project union all select unnest(source_fact_6_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_7_parties as parties where source_fact_7_required union all select source_fact_8_parties as parties where source_fact_8_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 1 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
else
t.project_key := old.project_key;
t.owner := old.owner;
t.parties := old.parties;
t.writer_decides := old.writer_decides;
t.writer_origin := old.writer_origin;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then array(select distinct person from (select unnest(home.parties) as person union all select unnest(source_fact_3_values) as person union all select unnest(array['conversation:session:' || substring('session:' || t.direct_session_id from 9), coalesce('conversation:project:' || t.recipient_project, 'person:' || t.recipient_person)]) as person where t.recipient_decided = 'unseen') thread where (person like 'person:%' or person like 'conversation:%') order by person) end as key_parties, case when (not (true) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_0_exists and not source_fact_1_exists and not source_fact_2_exists and not ((t.direct_session_id is not null and t.issue_key is null and t.artifact_id is null and t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_0_present)))) and not (exists (select from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.direct_session_id is not null and t.issue_key is null and t.artifact_id is null and t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' and targets.project = '!')) then null::text[] else array(select distinct targets.project from (select '!'::text as project where (t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and ((t.direct_session_id is not null and t.issue_key is null and t.artifact_id is null and t.author ->> 'kind' = 'system' and t.author ->> 'id' = 'dispatch-reviewer') and not source_0_present) union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select null::text[] as parties where false union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.project_key)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 1 as place, (null::text)::text as project, (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.writer_decides := k.key_writer_decides;
new.writer_origin := k.key_writer_origin;
if awaited and (new.project_key is null or new.writer_decides) and current_setting('dispatch.key_fill', true) is distinct from 'comments' then
  if not exists (select from public.key_fills fill where fill.table_name = 'comments' and fill.started_at is not null) then
    new.project_key := null;
    new.writer_decides := null;
    new.owner := null;
    new.parties := null;
    new.recipient_project := null;
    new.recipient_person := null;
    new.recipient_decided := null;
    if (case t.author ->> 'kind' when 'session' then coalesce('session:' || nullif(t.author ->> 'id', ''), 'person:' || nullif(t.author ->> 'owner', ''), 'session:' || (t.author ->> 'id')) when 'user' then 'person:' || (t.author ->> 'id') else 'deployment' end)::text like 'session:_%' then new.writer_origin := 'conversation'; end if;
  end if;
end if;
return new;
end
$$;
revoke all on function public.comments_direct_row_security_stamp() from public;
create or replace function public.dispatch_lock_going_inputs(
  input_request_id uuid, source_kinds text[], source_ids text[], comment_ids uuid[], message_ids uuid[])
returns void
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $going_inputs$
declare
  lock_input_session_id text;
  names_sessions boolean;
  names_agent_sessions boolean;
  names_artifacts boolean;
  names_asks boolean;
  names_comments boolean;
  names_going_requests boolean;
begin
  select bool_or(input.names_sessions), bool_or(input.names_agent_sessions), bool_or(input.names_artifacts), bool_or(input.names_asks), bool_or(input.names_comments), bool_or(input.names_going_requests)
  into names_sessions, names_agent_sessions, names_artifacts, names_asks, names_comments, names_going_requests
  from (
    select ((t.kind = 'session') and (t.item_id is not null)) as names_sessions,
      ((t.kind = 'session') and t.item_id is not null) as names_agent_sessions,
      ((t.kind = 'document') and t.item_id is not null) as names_artifacts,
      ((t.kind = 'ask') and t.item_id is not null) as names_asks,
      ((t.kind = 'comment') and t.item_id is not null) or ((t.kind = 'message') and t.item_id is not null) as names_comments,
      (t.request_id is not null) as names_going_requests
    from (
select input_request_id as request_id, source.kind, source.item_id
from unnest(source_kinds, source_ids) as source(kind, item_id)
) t
    union all
    select false as names_sessions,
      false as names_agent_sessions,
      false as names_artifacts,
      false as names_asks,
      (t.comment_id is not null) as names_comments,
      (t.request_id is not null) as names_going_requests
    from (
select input_request_id as request_id, post.id as comment_id from unnest(comment_ids || message_ids) as post(id)
) t
  ) input;
  if names_sessions then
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
  end if;
  if names_agent_sessions then
  perform 1 from "public"."agent_sessions" p
  join (
    select distinct "id" from (
select p."id" from (select distinct t."item_id" from (
select input_request_id as request_id, source.kind, source.item_id
from unnest(source_kinds, source_ids) as source(kind, item_id)
) t where ((t.kind = 'session'))) t join "public"."agent_sessions" p on ((p.id = t.item_id))
    ) candidates
  ) lock_input_keys using ("id")
  order by p."id"
  for key share of p;
  end if;
  if names_artifacts then
  perform 1 from "public"."artifacts" p
  join (
    select distinct "id" from (
select p."id" from (select distinct t."item_id" from (
select input_request_id as request_id, source.kind, source.item_id
from unnest(source_kinds, source_ids) as source(kind, item_id)
) t where ((t.kind = 'document'))) t join "public"."artifacts" p on ((p.id::text = t.item_id))
    ) candidates
  ) lock_input_keys using ("id")
  order by p."id"
  for key share of p;
  end if;
  if names_asks then
  perform 1 from "public"."asks" p
  join (
    select distinct "id" from (
select p."id" from (select distinct t."item_id" from (
select input_request_id as request_id, source.kind, source.item_id
from unnest(source_kinds, source_ids) as source(kind, item_id)
) t where ((t.kind = 'ask'))) t join "public"."asks" p on ((p.id::text = t.item_id))
    ) candidates
  ) lock_input_keys using ("id")
  order by p."id"
  for key share of p;
  end if;
  if names_comments then
  perform 1 from "public"."comments" p
  join (
    select distinct "created_at", "id" from (
select p."created_at", p."id" from (select distinct t."item_id" from (
select input_request_id as request_id, source.kind, source.item_id
from unnest(source_kinds, source_ids) as source(kind, item_id)
) t where ((t.kind = 'comment')) or ((t.kind = 'message'))) t join "public"."comments" p on ((p.id::text = t.item_id))
union all
select p."created_at", p."id" from (select distinct t."comment_id" from (
select input_request_id as request_id, post.id as comment_id from unnest(comment_ids || message_ids) as post(id)
) t) t join "public"."comments" p on ((p.id = t.comment_id))
    ) candidates
  ) lock_input_keys using ("created_at", "id")
  order by p."created_at", p."id"
  for key share of p;
  end if;
  if names_going_requests then
  perform 1 from "public"."going_requests" p
  join (
    select distinct "id" from (
select p."id" from (select distinct t."request_id" from (
select input_request_id as request_id, source.kind, source.item_id
from unnest(source_kinds, source_ids) as source(kind, item_id)
) t) t join "public"."going_requests" p on ((p.id = t.request_id))
union all
select p."id" from (select distinct t."request_id" from (
select input_request_id as request_id, post.id as comment_id from unnest(comment_ids || message_ids) as post(id)
) t) t join "public"."going_requests" p on ((p.id = t.request_id))
    ) candidates
  ) lock_input_keys using ("id")
  order by p."id"
  for key share of p;
  end if;
end;
$going_inputs$;
revoke all on function public.dispatch_lock_going_inputs(uuid, text[], text[], uuid[], uuid[]) from public, dispatch_row_limited;
grant execute on function public.dispatch_lock_going_inputs(uuid, text[], text[], uuid[], uuid[]) to dispatch_app;
do $reader$
begin
  if exists (select from pg_roles where rolname = 'dispatch_reader') then
    revoke all on function public.dispatch_lock_going_inputs(uuid, text[], text[], uuid[], uuid[]) from dispatch_reader;
  end if;
end
$reader$;
create or replace function public.dispatch_direct_message_keys(login text) returns table (id uuid)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.comments t
   where t.direct_session_id is not null
     and t.reply_to is null
     and t.author->>'kind' = 'user'
     and lower(t.author->>'id') = login
     and (not (select public.dispatch_request_role()) or ((("t"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."project_key" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))))
$$;
revoke all on function public.dispatch_direct_message_keys(text) from public;
grant execute on function public.dispatch_direct_message_keys(text) to dispatch_app;
