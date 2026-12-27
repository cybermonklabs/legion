-- 20261227170021_owed_records_mirroring_guard.up.sql
--
-- Every trigger that writes or relays an owed record returns while the mirroring guard is on
-- (dispatch.mirroring = 'on', 20261227170020), so a moved post owes an index on one side exactly
-- while it owes it on the other: the writer's own triggers owe, outside the guard, and the pair of
-- each owed-record table (block state, refs_grammar_owed, block_grammar_owed, refs_forms_owed and
-- the three queues its delete relays to, refs_decisions_forms_seed_owed)
-- carries the record and each settle of it to the twin, in the writer's transaction. A mirrored
-- write, which the guard covers, then owes nothing of its own: the mirror's write of a comment from
-- a message does not owe the comment an index its message's own trigger already owed, and the
-- mirror's delete of a twin's references relays nothing the writer's delete already relayed. The
-- copy, which runs under the guard, carries each owed record of a moved post from the message side
-- and writes none of its own.
--
-- A comment of no issue and no document is the exception. main queues a message's references only
-- on an issue (messages_refs_grammar_owed, messages_refs_forms_owed, messages_block_grammar_owed),
-- so a direct message owes no reference queue on its own side, and such a post's queues have no
-- twin (mirror_owed): they are owed on the comment side alone. So under the guard the queue owes
-- (block_grammar_owe, refs_forms_owe, refs_grammar_owe) still owe such a comment, and the relays its
-- block references and its forms queue's deletes feed still relay for it: the mirror's write of the
-- comment from a base write of its message, and the copy's write of it, owe what a write of the
-- comment owes. The block index is no exception: its state is a pair for a post with no issue too
-- (mirror_message_block_state_to_comment), so item_blocks_owe returns under the guard for every kind.
-- That pair carries no mark of owed windows: the mirror's own function marks the side it writes.
--
-- The functions are shared by both kinds: item_blocks_owe, block_grammar_owe, refs_forms_owe and
-- refs_grammar_owe by the comments, messages and asks triggers, the relays of a refs_forms_owed
-- delete and refs_forms_owe_deleted by every kind's row. Each new body is the old one behind one
-- check of the guard, which no build before this one sets, so the base's own writes owe as before.
-- So this migration changes nothing for a write outside the guard, and the release before this one
-- serves on it unchanged.
--
-- `create or replace function` takes no lock on any table: each trigger calls the body current when
-- it fires. Half a second, shorter than deadlock_timeout, bounds the catalog writes as every
-- migration of this release does (internal/pgmigrate/doc.go). The rollback is its .down.sql, which
-- puts back each earlier body.
set local lock_timeout = '500ms';

create or replace function item_blocks_owe() returns trigger language plpgsql as $$
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  if tg_argv[0] = 'comment' then
    insert into public.comment_block_state (comment_id, owed_at, windows_owed_at) values (new.id, pg_catalog.now(), pg_catalog.now())
    on conflict (comment_id) do update set owed_at = excluded.owed_at, windows_owed_at = excluded.windows_owed_at;
  elsif tg_argv[0] = 'message' then
    insert into public.message_block_state (message_id, owed_at, windows_owed_at) values (new.id, pg_catalog.now(), pg_catalog.now())
    on conflict (message_id) do update set owed_at = excluded.owed_at, windows_owed_at = excluded.windows_owed_at;
  elsif tg_argv[0] = 'ask' then
    insert into public.ask_block_state (ask_id, owed_at, windows_owed_at) values (new.id, pg_catalog.now(), pg_catalog.now())
    on conflict (ask_id) do update set owed_at = excluded.owed_at, windows_owed_at = excluded.windows_owed_at;
  else
    raise exception 'item_blocks_owe: unknown item kind %', tg_argv[0];
  end if;
  return null;
end;
$$;

create or replace function block_grammar_owe() returns trigger language plpgsql as $$
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    if tg_argv[0] <> 'comment' then
      return null;
    end if;
    if new.issue_key is not null or new.artifact_id is not null then
      return null;
    end if;
  end if;
  insert into public.block_grammar_owed (kind, id, enqueued_at) values (tg_argv[0], new.id, pg_catalog.now())
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;

create or replace function refs_forms_owe() returns trigger language plpgsql as $$
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    if tg_argv[0] <> 'comment' then
      return null;
    end if;
    if new.issue_key is not null or new.artifact_id is not null then
      return null;
    end if;
  end if;
  insert into public.refs_forms_owed (kind, id, enqueued_at) values (tg_argv[0], new.id, pg_catalog.now())
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;

create or replace function refs_grammar_owe() returns trigger language plpgsql as $$
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    if tg_argv[0] <> 'comment' then
      return null;
    end if;
    if new.issue_key is not null or new.artifact_id is not null then
      return null;
    end if;
  end if;
  insert into public.refs_grammar_owed (kind, id, enqueued_at) values (tg_argv[0], new.id, pg_catalog.now())
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;

create or replace function refs_decisions_forms_owe_inserted_comment_block_refs() returns trigger language plpgsql as $$
begin
  insert into public.refs_decisions_forms_owed (kind, id)
  select distinct 'comment', fresh.comment_id from fresh
  -- kept for one release: decisions-ref-repair
  where fresh.to_kind = 'artifact' and fresh.to_id like '%/decisions-md'
    and (pg_catalog.current_setting('dispatch.mirroring', true) is distinct from 'on'
         or exists (select 1 from public.comments c where c.id = fresh.comment_id and c.issue_key is null and c.artifact_id is null))
  on conflict (kind, id) do nothing;
  return null;
end;
$$;

create or replace function refs_decisions_forms_owe_inserted_message_block_refs() returns trigger language plpgsql as $$
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  insert into public.refs_decisions_forms_owed (kind, id)
  select distinct 'message', fresh.message_id from fresh
  -- kept for one release: decisions-ref-repair
  where fresh.to_kind = 'artifact' and fresh.to_id like '%/decisions-md'
    and exists (select 1 from public.messages m where m.id = fresh.message_id and m.issue_key is not null)
  on conflict (kind, id) do nothing;
  return null;
end;
$$;

create or replace function refs_forms_owe_deleted_comment_block_refs() returns trigger language plpgsql as $$
begin
  insert into public.refs_forms_owed (kind, id)
  select distinct 'comment', gone.comment_id from gone
  where exists (select 1 from public.comments c where c.id = gone.comment_id
                  and (pg_catalog.current_setting('dispatch.mirroring', true) is distinct from 'on'
                       or (c.issue_key is null and c.artifact_id is null)))
  on conflict (kind, id) do nothing;
  return null;
end;
$$;

create or replace function refs_forms_owe_deleted_message_block_refs() returns trigger language plpgsql as $$
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  insert into public.refs_forms_owed (kind, id)
  select distinct 'message', gone.message_id from gone
  where exists (select 1 from public.messages m where m.id = gone.message_id and m.issue_key is not null)
  on conflict (kind, id) do nothing;
  return null;
end;
$$;

create or replace function refs_forms_owe_deleted() returns trigger language plpgsql as $$
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  insert into public.refs_forms_owed (kind, id)
  select distinct gone.from_kind, gone.from_id::uuid from gone
  where gone.from_kind in ('comment', 'ask', 'message', 'artifact')
    and gone.from_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
  on conflict (kind, id) do nothing;
  return null;
end;
$$;

create or replace function refs_decisions_forms_relay() returns trigger language plpgsql as $$
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    insert into public.refs_decisions_forms_owed (kind, id)
    select gone.kind, gone.id from gone
    where gone.kind = 'comment'
      and exists (select 1 from public.comments c where c.id = gone.id and c.issue_key is null and c.artifact_id is null)
    on conflict (kind, id) do nothing;
    return null;
  end if;
  insert into public.refs_decisions_forms_owed (kind, id)
  select gone.kind, gone.id from gone
  where exists (
    select 1 from public.artifacts a where gone.kind = 'artifact' and a.id = gone.id
    union all
    select 1 from public.asks k where gone.kind = 'ask' and k.id = gone.id
    union all
    select 1 from public.comments c where gone.kind = 'comment' and c.id = gone.id
    union all
    select 1 from public.messages m where gone.kind = 'message' and m.issue_key is not null and m.id = gone.id
  )
  on conflict (kind, id) do nothing;
  return null;
end;
$$;

create or replace function refs_result_forms_relay() returns trigger language plpgsql as $$
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    insert into public.refs_result_forms_owed (kind, id)
    select gone.kind, gone.id from gone
    where gone.kind = 'comment'
      and exists (select 1 from public.comments c where c.id = gone.id and c.issue_key is null and c.artifact_id is null)
    on conflict (kind, id) do nothing;
    return null;
  end if;
  insert into public.refs_result_forms_owed (kind, id)
  select gone.kind, gone.id from gone
  where exists (
    select 1 from public.artifacts a where gone.kind = 'artifact' and a.id = gone.id
    union all
    select 1 from public.asks k where gone.kind = 'ask' and k.id = gone.id
    union all
    select 1 from public.comments c where gone.kind = 'comment' and c.id = gone.id
    union all
    select 1 from public.messages m where gone.kind = 'message' and m.issue_key is not null and m.id = gone.id
  )
  on conflict (kind, id) do nothing;
  return null;
end;
$$;

create or replace function refs_store_forms_relay() returns trigger language plpgsql as $$
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    insert into public.refs_store_forms_owed (kind, id)
    select gone.kind, gone.id from gone
    where gone.kind = 'comment'
      and exists (select 1 from public.comments c where c.id = gone.id and c.issue_key is null and c.artifact_id is null)
    on conflict (kind, id) do nothing;
    return null;
  end if;
  insert into public.refs_store_forms_owed (kind, id)
  select gone.kind, gone.id from gone
  where exists (
    select 1 from public.artifacts a where gone.kind = 'artifact' and a.id = gone.id
    union all
    select 1 from public.asks k where gone.kind = 'ask' and k.id = gone.id
    union all
    select 1 from public.comments c where gone.kind = 'comment' and c.id = gone.id
    union all
    select 1 from public.messages m where gone.kind = 'message' and m.issue_key is not null and m.id = gone.id
  )
  on conflict (kind, id) do nothing;
  return null;
end;
$$;
