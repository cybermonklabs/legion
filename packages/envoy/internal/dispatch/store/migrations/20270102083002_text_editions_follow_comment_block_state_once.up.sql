-- 20270102083002_text_editions_follow_comment_block_state_once.up.sql — a write of comment_block_state that follows text_editions does not come back.
--
-- text_editions_follow_once does what the trigger text_editions_follow did, and does not fire while
-- dispatch.copy_mirrors is 'on', as it is in text_editions_to_old. A condition of a trigger is read at the
-- write, so it holds for a call that waits for the commit. The trigger before it is stopped and goes with
-- the table, because drop trigger would hold up each read of the table.
--
-- A write of the release before fires the trigger as before, so a rollback is an image rollback.
set local lock_timeout = '500ms';

create constraint trigger text_editions_follow_once
  after insert or delete or update of revision, next_block, body_sha256
  on public.comment_block_state deferrable initially deferred for each row when (coalesce(current_setting('dispatch.copy_mirrors', true), '') <> 'on')
  execute function public.text_editions_follow_comment_row();
alter table public.comment_block_state
  enable always trigger text_editions_follow_once,
  disable trigger text_editions_follow;
