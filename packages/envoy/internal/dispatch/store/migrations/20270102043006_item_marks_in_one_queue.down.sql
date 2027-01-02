-- 20270102043006_item_marks_in_one_queue.down.sql — an operator runs this by hand, once no server of this release runs. No release
-- asks for it: an image rollback needs no down file.
--
-- It takes the marks for the vectors of comments and questions out of refs_forms_owed. The state tables have them too.
-- The last statement deletes the version row.
set local lock_timeout = '500ms';
drop trigger if exists item_marks_to_state_insert on public.refs_forms_owed;
drop trigger if exists item_marks_to_state_delete on public.refs_forms_owed;
drop function if exists public.item_marks_to_state();
drop function if exists public.item_marks_from_state();
create or replace function public.item_blocks_owe() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
begin
  if tg_argv[0] = 'comment' then
    insert into comment_block_state (comment_id, owed_at, windows_owed_at) values (new.id, now(), now())
    on conflict (comment_id) do update set owed_at = excluded.owed_at, windows_owed_at = excluded.windows_owed_at;
  elsif tg_argv[0] = 'message' then
    insert into message_block_state (message_id, owed_at, windows_owed_at) values (new.id, now(), now())
    on conflict (message_id) do update set owed_at = excluded.owed_at, windows_owed_at = excluded.windows_owed_at;
  elsif tg_argv[0] = 'ask' then
    insert into ask_block_state (ask_id, owed_at, windows_owed_at) values (new.id, now(), now())
    on conflict (ask_id) do update set owed_at = excluded.owed_at, windows_owed_at = excluded.windows_owed_at;
  else
    raise exception 'item_blocks_owe: unknown item kind %', tg_argv[0];
  end if;
  return null;
end;
$$;
delete from public.refs_forms_owed where kind in ('comment_windows', 'ask_windows');
alter table public.refs_forms_owed drop constraint refs_forms_owed_kind_check;
alter table public.refs_forms_owed add constraint refs_forms_owed_kind_check check (kind in ('comment', 'ask', 'message', 'artifact'));
delete from schema_migrations where version = 20270102043006;
