-- 20270102062105_text_editions_follow_comment_block_texts.up.sql — text_editions follows each new row of comment_block_texts.
--
-- The texts of the parts of a comment that was made from a message come later than its state row.
--
-- At the commit, text_editions_follow makes the rows of the text right, once for all rows that the
-- transaction wrote. The triggers fire in a session with session_replication_role = replica too, such as a
-- restore.
--
-- It changes no answer, and the release before writes comment_block_texts under it as before, so a rollback is
-- an image rollback.
set local lock_timeout = '500ms';

create trigger text_editions_changed
  before insert
  on public.comment_block_texts for each statement execute function public.text_editions_changed();
create constraint trigger text_editions_follow
  after insert
  on public.comment_block_texts deferrable initially deferred for each row execute function public.text_editions_follow_comment_row();
alter table public.comment_block_texts
  enable always trigger text_editions_changed,
  enable always trigger text_editions_follow;
