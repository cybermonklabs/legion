-- 20261230200021_owed_records_mirroring_guard.up.sql
--
-- What a comment owes when the bridge makes it from a message (message_comments_make,
-- 20261230200104). The bridge makes it under the mirroring guard, the transaction-local setting
-- dispatch.mirroring = 'on', and copies the marks its message holds: the block state with the ids
-- its blocks have, and the row of each reference queue. So each trigger that owes such a record for
-- a written comment returns while the guard is on, and a comment made from an indexed message owes
-- nothing its message does not owe.
--
-- A comment of no issue and no document is the exception. A message queues its references only on
-- an issue (messages_refs_grammar_owed, messages_refs_forms_owed, messages_block_grammar_owed), so
-- a direct message holds no row to copy, and block_grammar_owe, refs_forms_owe and refs_grammar_owe
-- owe its comment under the guard too, as a write of a direct post does.
--
-- The functions are shared by every kind of item: item_blocks_owe, block_grammar_owe,
-- refs_forms_owe and refs_grammar_owe by the triggers of comments, messages and asks. The guard is
-- on for no write but the bridge's, and the bridge writes no message and no ask under it, so a write
-- outside it owes as before and the release before this one serves on this schema unchanged.
--
-- `create or replace function` takes no lock on any table: each trigger calls the body current when
-- it fires. Half a second, shorter than deadlock_timeout, bounds the catalog writes as every
-- migration of this release does (pgmigrate.RetryLockTimeouts). The rollback is its .down.sql, which
-- puts back each earlier body.
set local lock_timeout = '500ms';

create or replace function item_blocks_owe() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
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

create or replace function block_grammar_owe() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    if new.issue_key is not null or new.artifact_id is not null then
      return null;
    end if;
  end if;
  insert into public.block_grammar_owed (kind, id, enqueued_at) values (tg_argv[0], new.id, pg_catalog.now())
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;

create or replace function refs_forms_owe() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    if new.issue_key is not null or new.artifact_id is not null then
      return null;
    end if;
  end if;
  insert into public.refs_forms_owed (kind, id, enqueued_at) values (tg_argv[0], new.id, pg_catalog.now())
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;

create or replace function refs_grammar_owe() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    if new.issue_key is not null or new.artifact_id is not null then
      return null;
    end if;
  end if;
  insert into public.refs_grammar_owed (kind, id, enqueued_at) values (tg_argv[0], new.id, pg_catalog.now())
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;

create or replace function refs_decisions_forms_owe_inserted_comment_block_refs() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  insert into public.refs_decisions_forms_owed (kind, id)
  select distinct 'comment', fresh.comment_id from fresh
  -- kept for one release: decisions-ref-repair
  where fresh.to_kind = 'artifact' and fresh.to_id like '%/decisions-md'
  on conflict (kind, id) do nothing;
  return null;
end;
$$;
