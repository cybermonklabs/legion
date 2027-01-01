-- 20270101140100_direct_posts_fill.up.sql: the key fill and a release pass give the direct posts that are stored already their
-- keys.
--
-- key_fills gets the row direct_posts, unfinished, so that no build takes the key fill for done before that step has run.
-- A walk never comes back to a row that it has passed. So the step of comments begins again in two cases:
--
-- - A direct post is stored already.
-- - A step for the messages has not ended. The release before walks over the comments ahead of the messages, and a message
--   that still waits for its keys gives none to the comment that is made from it.
--
-- A comment that gets its first keys passes them on to the rows below it. The steps of the tables that copy keys from a
-- comment, which no change of the comment stamps again, begin again too, with the two steps for the errors of attempts. The
-- steps of direct posts find the events and the kept answers by the comment.
--
-- A key fill that had ended then waits until somebody lets it go on, because nobody watches it any more. One that is under
-- way goes on by itself, under the pause and the watch that it has. A server names every step in key_fills at its start, so a
-- fill is under way while a row has no done_at.
--
-- The release before does not read the row. Rolling back past this file is an image rollback.
set local lock_timeout = '500ms';

insert into key_fills (table_name) values ('direct_posts') on conflict (table_name) do nothing;

do $$
declare
  ended boolean := not exists (select from key_fills where done_at is null and table_name <> 'direct_posts');
begin
  if not exists (select from comments where direct_session_id is not null and project_key is null and owner is null)
    and not exists (select from unnest(array['message_deliveries', 'message_deliveries_error_author', 'message_deliveries_error_receipts', 'messages']) step
      where not exists (select from key_fills where table_name = step and done_at is not null)) then
    return;
  end if;
  update key_fills set next_block = 0, stale = 0, done_at = null
  where started_at is not null and table_name in ('comment_deliveries', 'comment_deliveries_error_author', 'comment_deliveries_error_receipts', 'comments', 'delivery_intents', 'post_body_history', 'request_keys');
  if found and ended then
    update key_fill_control set paused = true;
  end if;
end
$$;
