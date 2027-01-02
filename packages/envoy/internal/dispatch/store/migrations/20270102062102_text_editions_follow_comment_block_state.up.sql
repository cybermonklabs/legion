-- 20270102062102_text_editions_follow_comment_block_state.up.sql — text_editions follows each write of comment_block_state.
--
-- Each index of a comment writes this row, and the last write of a deleted comment takes it away. An update
-- of the other columns, which say what work is owed, fires nothing.
--
-- At the commit, text_editions_follow makes the rows of the text right, once for all rows that the
-- transaction wrote. The triggers fire in a session with session_replication_role = replica too, such as a
-- restore.
--
-- It changes no answer, and the release before writes comment_block_state under it as before, so a rollback is
-- an image rollback.
set local lock_timeout = '500ms';

create trigger text_editions_changed
  before insert or delete or update of revision, next_block, body_sha256
  on public.comment_block_state for each statement execute function public.text_editions_changed();
create constraint trigger text_editions_follow
  after insert or delete or update of revision, next_block, body_sha256
  on public.comment_block_state deferrable initially deferred for each row execute function public.text_editions_follow_comment_row();
alter table public.comment_block_state
  enable always trigger text_editions_changed,
  enable always trigger text_editions_follow;
