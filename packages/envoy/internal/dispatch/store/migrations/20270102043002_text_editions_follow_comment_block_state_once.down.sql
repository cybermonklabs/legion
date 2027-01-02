-- 20270102043002_text_editions_follow_comment_block_state_once.down.sql — an operator runs this by hand, before the down file of text_editions_to_old. No release
-- asks for it: an image rollback needs no down file.
--
-- The trigger follows each write of comment_block_state again.
-- The last statement deletes the version row.
set local lock_timeout = '500ms';
drop trigger if exists text_editions_follow on public.comment_block_state;
create constraint trigger text_editions_follow
  after insert or delete or update of revision, next_block, body_sha256
  on public.comment_block_state deferrable initially deferred for each row execute function public.text_editions_follow_comment_row();
alter table public.comment_block_state enable always trigger text_editions_follow;
delete from schema_migrations where version = 20270102043002;
