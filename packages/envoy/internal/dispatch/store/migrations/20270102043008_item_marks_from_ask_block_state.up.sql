-- 20270102043008_item_marks_from_ask_block_state.up.sql — a mark for the vectors of a question in ask_block_state comes into refs_forms_owed.
--
-- The release before sets and clears windows_owed_at, and this one works from the queue. The marks that stand
-- when this runs come with it.
--
-- The release before needs nothing of this, so a rollback is an image rollback.
set local lock_timeout = '500ms';

create trigger item_marks_from_state after insert or delete or update of windows_owed_at on public.ask_block_state
  for each row when (coalesce(current_setting('dispatch.copy_mirrors', true), '') <> 'on') execute function public.item_marks_from_state('ask');
alter table public.ask_block_state enable always trigger item_marks_from_state;

select set_config('dispatch.copy_mirrors', 'on', true);
insert into public.refs_forms_owed (kind, id) select 'ask_windows', s.ask_id from public.ask_block_state s where s.windows_owed_at is not null
on conflict (kind, id) do nothing;
insert into public.refs_forms_owed (kind, id) select 'ask', s.ask_id from public.ask_block_state s where s.owed_at is not null
on conflict (kind, id) do nothing;
