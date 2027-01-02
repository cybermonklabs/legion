-- 20270102043005_text_editions_follow_comment_block_texts_once.up.sql — a write of comment_block_texts that follows text_editions does not come back.
--
-- The trigger that calls text_editions_follow fires no more while dispatch.copy_mirrors is 'on', as it is in
-- text_editions_to_old. A condition of a trigger is read at the write, so it holds for a call that waits for
-- the commit.
--
-- A write of the release before fires the trigger as before, so a rollback is an image rollback.
set local lock_timeout = '500ms';

drop trigger text_editions_follow on public.comment_block_texts;
create constraint trigger text_editions_follow
  after insert
  on public.comment_block_texts deferrable initially deferred for each row when (coalesce(current_setting('dispatch.copy_mirrors', true), '') <> 'on')
  execute function public.text_editions_follow_comment_row();
alter table public.comment_block_texts enable always trigger text_editions_follow;
