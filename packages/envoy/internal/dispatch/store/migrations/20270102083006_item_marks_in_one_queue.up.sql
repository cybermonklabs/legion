-- 20270102083006_item_marks_in_one_queue.up.sql — refs_forms_owed says which comments and questions are owed an index or vectors.
--
-- This release marks a comment or a question in refs_forms_owed alone: the kind comment or ask says that its
-- index is owed, as before, and the new kinds comment_windows and ask_windows that its vectors are. The
-- release before works from owed_at and windows_owed_at of the two state tables, and serves beside this one
-- while it rolls out and after a rollback. So each place follows the other one.
--
-- A delete from the queue clears the mark in the state table, and a new mark for the vectors sets it there.
-- A mark for the vectors in the state table comes into the queue, and goes with it. owed_at needs no way
-- into the queue, because a trigger of comments and asks queues each change of their words already. So a
-- write that leaves the words as they were sets no mark in the state table any more: nothing would clear it.
--
-- The release before skips a row of a kind that it does not know, and logs it. Its drain finds such rows for
-- as long as both releases run. A rollback is an image rollback: the marks in the state tables are right.
set local lock_timeout = '500ms';

alter table public.refs_forms_owed drop constraint refs_forms_owed_kind_check;
alter table public.refs_forms_owed add constraint refs_forms_owed_kind_check
  check (kind in ('comment', 'ask', 'message', 'artifact', 'comment_windows', 'ask_windows')) not valid;

create or replace function item_blocks_owe() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  if tg_argv[0] = 'comment' then
    if tg_op = 'UPDATE' then
      if new.body is not distinct from old.body then
        return null;
      end if;
    end if;
    insert into public.comment_block_state (comment_id, owed_at, windows_owed_at) values (new.id, pg_catalog.now(), pg_catalog.now())
    on conflict (comment_id) do update set owed_at = excluded.owed_at, windows_owed_at = excluded.windows_owed_at;
  elsif tg_argv[0] = 'message' then
    insert into public.message_block_state (message_id, owed_at, windows_owed_at) values (new.id, pg_catalog.now(), pg_catalog.now())
    on conflict (message_id) do update set owed_at = excluded.owed_at, windows_owed_at = excluded.windows_owed_at;
  elsif tg_argv[0] = 'ask' then
    if tg_op = 'UPDATE' then
      if (new.question, new.options, new.answer) is not distinct from (old.question, old.options, old.answer) then
        return null;
      end if;
    end if;
    insert into public.ask_block_state (ask_id, owed_at, windows_owed_at) values (new.id, pg_catalog.now(), pg_catalog.now())
    on conflict (ask_id) do update set owed_at = excluded.owed_at, windows_owed_at = excluded.windows_owed_at;
  else
    raise exception 'item_blocks_owe: unknown item kind %', tg_argv[0];
  end if;
  return null;
end;
$$;

create function public.item_marks_to_state() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  mirrors text := coalesce(current_setting('dispatch.copy_mirrors', true), '');
begin
  perform set_config('dispatch.copy_mirrors', 'on', true);
  if tg_op = 'INSERT' then
    update public.comment_block_state s set windows_owed_at = now() where new.kind = 'comment_windows' and s.comment_id = new.id and s.windows_owed_at is null;
    update public.ask_block_state s set windows_owed_at = now() where new.kind = 'ask_windows' and s.ask_id = new.id and s.windows_owed_at is null;
  else
    update public.comment_block_state s set owed_at = case when old.kind = 'comment_windows' then s.owed_at end,
      windows_owed_at = case when old.kind = 'comment' then s.windows_owed_at end
    where old.kind in ('comment', 'comment_windows') and s.comment_id = old.id
      and case old.kind when 'comment' then s.owed_at else s.windows_owed_at end is not null;
    update public.ask_block_state s set owed_at = case when old.kind = 'ask_windows' then s.owed_at end,
      windows_owed_at = case when old.kind = 'ask' then s.windows_owed_at end
    where old.kind in ('ask', 'ask_windows') and s.ask_id = old.id
      and case old.kind when 'ask' then s.owed_at else s.windows_owed_at end is not null;
  end if;
  perform set_config('dispatch.copy_mirrors', mirrors, true);
  return null;
end;
$$;

create trigger item_marks_to_state_insert after insert on public.refs_forms_owed
  for each row when (new.kind in ('comment_windows', 'ask_windows') and coalesce(current_setting('dispatch.copy_mirrors', true), '') <> 'on')
  execute function public.item_marks_to_state();
create trigger item_marks_to_state_delete after delete on public.refs_forms_owed
  for each row when (old.kind in ('comment', 'ask', 'comment_windows', 'ask_windows') and coalesce(current_setting('dispatch.copy_mirrors', true), '') <> 'on')
  execute function public.item_marks_to_state();
alter table public.refs_forms_owed enable always trigger item_marks_to_state_insert, enable always trigger item_marks_to_state_delete;

create function public.item_marks_from_state() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  mirrors text := coalesce(current_setting('dispatch.copy_mirrors', true), '');
  of_kind text := tg_argv[0] || '_windows';
  of_id uuid := (to_jsonb(case when tg_op = 'DELETE' then old else new end) ->> (tg_argv[0] || '_id'))::uuid;
begin
  perform set_config('dispatch.copy_mirrors', 'on', true);
  if tg_op = 'DELETE' then
    delete from public.refs_forms_owed o where o.kind = of_kind and o.id = of_id;
  elsif new.windows_owed_at is null then
    delete from public.refs_forms_owed o where o.kind = of_kind and o.id = of_id;
  else
    insert into public.refs_forms_owed (kind, id) values (of_kind, of_id) on conflict (kind, id) do nothing;
  end if;
  perform set_config('dispatch.copy_mirrors', mirrors, true);
  return null;
end;
$$;

-- A comment with no issue and no document never owes vectors, as comment_block_state_owner holds for the state table.
create function public.item_marks_owner() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  if exists (select from public.comments c where c.id = new.id and c.issue_key is null and c.artifact_id is null) then
    return null;
  end if;
  return new;
end;
$$;

create trigger item_marks_owner before insert on public.refs_forms_owed
  for each row when (new.kind = 'comment_windows') execute function public.item_marks_owner();
alter table public.refs_forms_owed enable always trigger item_marks_owner;

revoke execute on function public.item_marks_to_state(), public.item_marks_from_state(), public.item_marks_owner() from public;
