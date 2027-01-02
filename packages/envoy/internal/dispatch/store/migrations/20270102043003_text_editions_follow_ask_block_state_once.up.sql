-- 20270102043003_text_editions_follow_ask_block_state_once.up.sql — a write of ask_block_state that follows text_editions does not come back.
--
-- The trigger that calls text_editions_follow fires no more while dispatch.copy_mirrors is 'on', as it is in
-- text_editions_to_old. A condition of a trigger is read at the write, so it holds for a call that waits for
-- the commit.
--
-- A write of the release before fires the trigger as before, so a rollback is an image rollback.
set local lock_timeout = '500ms';

drop trigger text_editions_follow on public.ask_block_state;
create constraint trigger text_editions_follow
  after insert or delete or update of revision, next_block, body_sha256
  on public.ask_block_state deferrable initially deferred for each row when (coalesce(current_setting('dispatch.copy_mirrors', true), '') <> 'on')
  execute function public.text_editions_follow_ask_row();
alter table public.ask_block_state enable always trigger text_editions_follow;
