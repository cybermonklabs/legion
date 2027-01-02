-- 20270102062000_records_of_the_copy_gone.up.sql: drops what is left of the copy that made a comment of each message: how far the
-- copy and its marks for search had come, how far the walk over the direct posts was, whether a build reads a message table, and
-- the row of key_fills for the pass over the writers of the messages.
--
-- It refuses a database where a message table stands, and changes nothing there. The servers of the release before drop those
-- tables, and nothing in this release does.
-- It does not ask whether each old post has its marks for search (moved_posts_copy.windows_cursor). A server without an embedder
-- never marks them, and no row says whether there is one. The upgrade guide says what to wait for.
--
-- The release before runs with these records and without them, so its servers go on beside this migration. One that starts later
-- writes the row of key_fills again, as ended, and nothing waits for that row.
--
-- The three tables are locked at once or not at all. A try that cannot have them ends, and the runner tries again.
--
-- No .down.sql: the release before needs none of these records, and no release below it can come back.
set local lock_timeout = '500ms';
lock table public.comment_parties_cursor, public.moved_posts_copy, public.server_build_announcements in access exclusive mode nowait;

do $refusal$
begin
  if to_regclass('public.messages') is not null then
    raise exception 'the records of the copy of the messages stay, and nothing has changed: the message tables stand. First runs: the release directly before the one that brings 20270102062000_records_of_the_copy_gone, on every live server, until the log of one says "dispatch: the message tables are gone"';
  end if;
end
$refusal$;

-- The release that brings 20270102061000_message_tables_gone runs without moved_posts_copy.
-- squawk-ignore ban-drop-table
drop table public.moved_posts_copy;

-- The release that brings 20270102061000_message_tables_gone stopped using comment_parties_cursor.
-- squawk-ignore ban-drop-table
drop table public.comment_parties_cursor;

alter table public.server_build_announcements
  -- The release that brings 20270102061000_message_tables_gone runs without reads_no_message_table.
  -- squawk-ignore ban-drop-column
  drop column reads_no_message_table;

delete from public.key_fills where table_name = 'moved_post_writers';
