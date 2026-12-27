-- The schema the release after release 1 of the comment-backed posts leaves, applied over a
-- database at this tree's schema: the mirror's triggers and every function that serves only the
-- message side are dropped, every shared function and view that reads a message table gets a body
-- that reads comments alone, and then the message tables and the columns that name a message are
-- dropped. cmd/dispatch's TestTheHeadServesOnTheDroppedSchema boots this tree's server on it, and
-- TestTheDroppedSchemaReplacesEveryFunctionThatReadsAMessageTable fails on a function or view the
-- catalog still holds whose body names a message table after it runs, so a function a later
-- migration adds that reads one is named there before the deletion release ships.
--
-- The view graph_edges is rebuilt from its own definition with each top-level arm that names a
-- message table left out, so a later arm added to it is kept as it is.

-- The mirror's triggers on the tables that stay. Those on the message tables go with the tables.
drop trigger if exists ask_rewrites_mirror on ask_rewrites;
drop trigger if exists block_grammar_owed_mirror on block_grammar_owed;
drop trigger if exists comment_block_refs_mirror on comment_block_refs;
drop trigger if exists comment_block_state_mirror on comment_block_state;
drop trigger if exists comment_blocks_mirror on comment_blocks;
drop trigger if exists comment_deliveries_mirror on comment_deliveries;
drop trigger if exists comment_mentions_mirror on comment_mentions;
drop trigger if exists comment_send_request_keys_mirror on comment_send_request_keys;
drop trigger if exists comments_mirror on comments;
drop trigger if exists embedding_window_states_mirror on embedding_window_states;
drop trigger if exists embeddings_mirror on embeddings;
drop trigger if exists going_request_posts_mirror on going_request_posts;
drop trigger if exists item_person_mentions_mirror on item_person_mentions;
drop trigger if exists kept_delivery_expiries_mirror on kept_delivery_expiries;
drop trigger if exists outbox_role_undelivered_notes_mirror on outbox_role_undelivered_notes;
drop trigger if exists post_body_history_mirror on post_body_history;
drop trigger if exists refs_decisions_forms_owed_mirror on refs_decisions_forms_owed;
drop trigger if exists refs_decisions_forms_seed_owed_mirror on refs_decisions_forms_seed_owed;
drop trigger if exists refs_forms_owed_mirror on refs_forms_owed;
drop trigger if exists refs_grammar_owed_mirror on refs_grammar_owed;
drop trigger if exists refs_mirror on refs;
drop trigger if exists refs_one_source_owed_mirror on refs_one_source_owed;
drop trigger if exists refs_one_source_seed_owed_mirror on refs_one_source_seed_owed;
drop trigger if exists refs_result_forms_owed_mirror on refs_result_forms_owed;
drop trigger if exists refs_store_forms_owed_mirror on refs_store_forms_owed;
drop trigger if exists request_keys_mirror on request_keys;
drop trigger if exists user_agent_comment_thread_dismissed_mirror on user_agent_comment_thread_dismissed;
drop trigger if exists user_issue_state_mirror on user_issue_state;
drop trigger if exists word_questions_mirror on word_questions;

-- graph_edges, its arms over messages, message_blocks and message_block_refs left out.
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
  union all
  select c.id::text, coalesce(i.project_key, a.project_key), c.author ->> 'kind'
    from owner o join public.comments c on c.id = o.item_id
    left join public.issues i on i.key = c.issue_key
    left join public.artifacts a on a.id = c.artifact_id
   where p_kind = 'comment_block' and o.key = 'comment/' || c.id::text
     and coalesce(i.project_key, a.project_key) is not null and c.deleted_at is null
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
  if tg_table_name = 'issues' then
    v_issue := case when tg_op = 'DELETE' then old.key else new.key end;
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
    v_artifact := case when tg_op = 'DELETE' then old.id else new.id end;
    if tg_op = 'INSERT' then
      perform public.meaning_vectors_queue_owner_if_source('document_block', v_artifact::text);
      return null;
    else
      perform public.meaning_vectors_sync_owner('document_block', v_artifact::text);
    end if;
    if tg_op = 'UPDATE' and old.project_key is not distinct from new.project_key then return null; end if;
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
  v_id := case when tg_op = 'DELETE' then old.id::text else new.id::text end;
  case tg_table_name
    when 'comments' then
      v_kind := 'comment_block'; v_id := 'comment/' || v_id;
      if tg_op = 'UPDATE' then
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

create or replace function item_blocks_owe()
 returns trigger
 language plpgsql
as $function$
begin
  if current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  if tg_argv[0] = 'comment' then
    insert into comment_block_state (comment_id, owed_at, windows_owed_at) values (new.id, now(), now())
    on conflict (comment_id) do update set owed_at = excluded.owed_at, windows_owed_at = excluded.windows_owed_at;
  elsif tg_argv[0] = 'ask' then
    insert into ask_block_state (ask_id, owed_at, windows_owed_at) values (new.id, now(), now())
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
as $function$
begin
  if current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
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
as $function$
begin
  if current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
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
as $function$
begin
  if current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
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
as $function$
begin
  if current_setting('dispatch.mirroring', true) = 'on' then
    insert into refs_one_source_owed (kind, id)
    select gone.kind, gone.id from gone
    where gone.kind = 'comment'
      and exists (select 1 from comments c where c.id = gone.id and c.issue_key is null and c.artifact_id is null)
    on conflict (kind, id) do nothing;
    return null;
  end if;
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

-- The message tables, their side tables, and the columns that name a message.
drop table message_block_refs, message_blocks, message_block_state, message_send_request_keys,
  user_agent_thread_dismissed, message_deliveries, messages cascade;
alter table post_body_history drop column message_id;
alter table going_request_posts drop column message_id;
alter table ask_rewrites drop column question_message;
alter table outbox_role_undelivered_notes drop column message_id;
alter table item_person_mentions drop column message_id;

-- The mirror's functions, and every function that served only the message side. The mirror's
-- enter, leave and window helpers stay: the comment side's key triggers call them.
drop function if exists ask_rewrites_mirror();
drop function if exists comment_block_refs_mirror();
drop function if exists comment_block_state_mirror();
drop function if exists comment_blocks_mirror();
drop function if exists comment_deliveries_mirror();
drop function if exists comment_mentions_mirror();
drop function if exists comment_send_request_keys_mirror();
drop function if exists comments_mirror();
drop function if exists embedding_window_states_mirror();
drop function if exists embeddings_mirror();
drop function if exists going_request_posts_mirror();
drop function if exists item_person_mentions_mirror();
drop function if exists kept_delivery_expiries_mirror();
drop function if exists message_block_refs_mirror();
drop function if exists message_block_state_mirror();
drop function if exists message_blocks_mirror();
drop function if exists message_deliveries_mirror();
drop function if exists message_send_request_keys_mirror();
drop function if exists messages_mirror();
drop function if exists outbox_role_undelivered_notes_mirror();
drop function if exists post_body_history_mirror();
drop function if exists refs_mirror();
drop function if exists request_keys_mirror();
drop function if exists user_agent_comment_thread_dismissed_mirror();
drop function if exists user_agent_thread_dismissed_mirror();
drop function if exists user_issue_state_mirror();
drop function if exists word_questions_mirror();
drop function if exists mirror_owed_queue();
drop function if exists mirror_armed();
drop function if exists mirror_ask_rewrite(uuid, text);
drop function if exists mirror_carried_inserted(uuid);
drop function if exists mirror_carried_revision(uuid, boolean);
drop function if exists mirror_carry_comment(uuid);
drop function if exists mirror_carry_message(uuid);
drop function if exists mirror_comment_block_ref_to_message(uuid, text, text, text, text);
drop function if exists mirror_comment_block_state_to_message(uuid);
drop function if exists mirror_comment_block_to_message(uuid, text);
drop function if exists mirror_comment_delivery_to_message(uuid, text, integer);
drop function if exists mirror_comment_dismissal_to_message(uuid, text);
drop function if exists mirror_comment_history_to_message(uuid, timestamptz, jsonb);
drop function if exists mirror_comment_mentions_to_message(uuid);
drop function if exists mirror_comment_ref_to_message(uuid, text, text);
drop function if exists mirror_comment_send_key_to_message(uuid);
drop function if exists mirror_comment_target(uuid);
drop function if exists mirror_comment_to_message(uuid);
drop function if exists mirror_going_post(uuid, uuid, text);
drop function if exists mirror_issue_pins(text, text, jsonb, jsonb);
drop function if exists mirror_kept_expiry(text, text, text, uuid);
drop function if exists mirror_message_block_ref_to_comment(uuid, text, text, text, text);
drop function if exists mirror_message_block_state_to_comment(uuid);
drop function if exists mirror_message_block_to_comment(uuid, text);
drop function if exists mirror_message_carried_role(uuid);
drop function if exists mirror_message_delivery_to_comment(uuid, integer);
drop function if exists mirror_message_dismissal_to_comment(uuid, text);
drop function if exists mirror_message_history_to_comment(uuid, timestamptz, jsonb);
drop function if exists mirror_message_mention(uuid);
drop function if exists mirror_message_owner(uuid);
drop function if exists mirror_message_ref_to_comment(uuid, text, text);
drop function if exists mirror_message_send_key_to_comment(uuid);
drop function if exists mirror_message_to_comment(uuid);
drop function if exists mirror_move_owner(uuid, text);
drop function if exists mirror_note_block_text(uuid, integer, text, text);
drop function if exists mirror_note_revision_body(uuid, integer, text);
drop function if exists mirror_owed(text, text, uuid);
drop function if exists mirror_person_mention(uuid, text, text);
drop function if exists mirror_request_key(text, text);
drop function if exists mirror_role_note(bigint, text, text);
drop function if exists mirror_thread_head(uuid);
drop function if exists mirror_word_question(text, text);
drop function if exists backlink_mark_message_block_refs();
drop function if exists backlink_mark_message_blocks();
drop function if exists refs_decisions_forms_owe_inserted_message_block_refs();
drop function if exists refs_forms_owe_deleted_message_block_refs();
drop function if exists user_agent_thread_dismissed_clear();
drop function if exists import_post_attempt(uuid, integer);
drop function if exists validate_message_attempt_pair();
drop function if exists messages_scope_marks();
drop function if exists user_threads_message();
