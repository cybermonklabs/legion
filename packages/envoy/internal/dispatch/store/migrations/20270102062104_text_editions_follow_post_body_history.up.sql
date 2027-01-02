-- 20270102062104_text_editions_follow_post_body_history.up.sql — text_editions follows each new row of post_body_history.
--
-- An edit writes a row here before the index of the new words. A row of a message fires nothing.
--
-- At the commit, text_editions_follow makes the rows of the text right, once for all rows that the
-- transaction wrote. The triggers fire in a session with session_replication_role = replica too, such as a
-- restore.
--
-- It changes no answer, and the release before writes post_body_history under it as before, so a rollback is
-- an image rollback.
set local lock_timeout = '500ms';

create trigger text_editions_changed
  before insert
  on public.post_body_history for each statement execute function public.text_editions_changed();
create constraint trigger text_editions_follow
  after insert
  on public.post_body_history deferrable initially deferred for each row when (new.comment_id is not null) execute function public.text_editions_follow_comment_row();
alter table public.post_body_history
  enable always trigger text_editions_changed,
  enable always trigger text_editions_follow;
