-- 20261231100100_direct_posts_fill.up.sql: the key fill and a release pass give the direct posts that are stored already their
-- keys.
--
-- key_fills gets the row direct_posts, unfinished, so that no build takes the key fill for done before that step has run.
-- A step that has ended never comes back to a direct post that is stored already. So the step of comments begins again where
-- such a post stands, and a comment that gets its first keys passes them on to the rows below it. The steps of the tables
-- that copy keys from a comment, which no change of the comment stamps again, begin again too, with the two steps for the
-- errors of attempts. The steps of direct posts find the events and the kept answers by the comment. The key fill then waits
-- until somebody lets it go on, because nobody watches one that had ended.
--
-- The release before does not read the row. Rolling back past this file is an image rollback.
set local lock_timeout = '500ms';

insert into key_fills (table_name) values ('direct_posts') on conflict (table_name) do nothing;

do $$
begin
  if not exists (select from key_fills where done_at is not null)
    or not exists (select from comments where direct_session_id is not null and project_key is null and owner is null) then
    return;
  end if;
  update key_fills set next_block = 0, stale = 0, done_at = null
  where done_at is not null and table_name in ('comment_deliveries', 'comment_deliveries_error_author', 'comment_deliveries_error_receipts', 'comments', 'delivery_intents', 'post_body_history', 'request_keys');
  update key_fill_control set paused = true;
end
$$;
