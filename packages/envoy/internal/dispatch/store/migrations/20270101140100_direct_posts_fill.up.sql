-- 20270101140100_direct_posts_fill.up.sql: the key fill gives each direct post its keys, however far it had come before this
-- file.
--
-- key_fills gets the row direct_posts, unfinished, so that no build takes the key fill for done before that step has run.
-- A walk can end without coming back to a row that it has passed. So the steps named below begin again, each of them that
-- has begun, in two cases:
--
-- - A direct post without keys is stored already.
-- - A step for the messages has not ended. The release before walks over the comments ahead of the messages, and a message
--   that still waits for its keys gives none to the comment that is made from it.
--
-- A comment that gets its first keys passes them on to the rows below it, but not to those of comment_deliveries,
-- delivery_intents, post_body_history and request_keys, which copy its keys. So the steps of these four are named too, with
-- the two steps for the errors of attempts. The steps of the direct posts are new: they find the broadcasts, the kept
-- answers and the events by the comment.
--
-- A key fill of which a step begins again is paused until somebody lets it go on. Nobody watches one that had ended. One that
-- is under way is run by a server of the release before until the release has replaced it. Past the comments that server
-- would not come back to them in its round, and it would end the steps for their deliveries ahead of those for the messages'.
--
-- The release before has no step direct_posts and takes the key fill for unfinished while the row has no done_at. Rolling
-- back past this file is an image rollback.
set local lock_timeout = '500ms';

insert into key_fills (table_name) values ('direct_posts') on conflict (table_name) do nothing;

do $$
begin
  if not exists (select from comments where direct_session_id is not null and project_key is null and owner is null)
    and not exists (select from unnest(array['message_deliveries', 'message_deliveries_error_author', 'message_deliveries_error_receipts', 'messages']) step
      where not exists (select from key_fills where table_name = step and done_at is not null)) then
    return;
  end if;
  update key_fills set next_block = 0, stale = 0, done_at = null
  where started_at is not null and table_name in ('comment_deliveries', 'comment_deliveries_error_author', 'comment_deliveries_error_receipts', 'comments', 'delivery_intents', 'post_body_history', 'request_keys');
  if found then
    update key_fill_control set paused = true where false;
  end if;
end
$$;
