-- 20261122100121_comments_tuples_owed.up.sql
--
-- The comments an older build wrote that the block-index tick's catch-up owes:
--   comments_tuples_owed   one row for each comment a build before this release inserted, its id,
--                          which the tick's comment pointer pass and its pass over the comments
--                          past the store's bound read and delete once they have stated the
--                          comment's pointers or marked it recorded (graphcensus's
--                          writeCommentPointers and pastBoundComments), as the backfill's own run
--                          of those passes does.
--
-- The block-index tick runs two of the backfill's comment passes, one batch a tick, over the
-- comments a build before this release wrote after the backfill (graphcensus.CatchUpOwedRows), on
-- every tick that owes the object pass: the pointer pass over the comments whose pointers the
-- store does not hold and which name their node, as a build that writes the comment's node itself
-- writes them, and the past-bound pass over those the store keys no pointer of. Each reads in id
-- order the comments with no row of comment_tuples_stored holding their marker (20261116124447),
-- and no index of comments holds those rows alone, so each such tick would read comments whole to
-- find the few owed, or none. Every comment this release writes holds its marker row from before
-- its insert, so the comments those passes owe are an older build's alone; the trigger below
-- queues each one in the statement that inserts it, and the tick reads this queue in id order
-- through its primary key instead, which stays near empty. The backfill reads comments whole, as
-- it always has, and takes each queued comment it marks off the queue.
--
-- The trigger's WHEN is the marker triggers' own (20261116150000, 20261116160000, 20261116170000):
-- every connection of this release's pool carries dispatch.store_marker_writer `on`
-- (store.StoreMarkerWriterSetting), so this release's writers, which mark each comment themselves,
-- never call the function, and the function keeps the same test, so a trigger that calls it
-- without the WHEN still queues only an older build's comment. A repeat of a comment already
-- queued is kept once, and the key cascades a deleted comment's row with it. It writes only the
-- queue, which no other writer takes a lock of before a comments row, so it adds to that build's
-- insert one step after the comments row it inserts, as the tick's catch-up takes the comments
-- rows of its batch before it deletes their queue rows.
--
-- The table is new and holds no row. Its foreign key and `create trigger` each take SHARE ROW
-- EXCLUSIVE on comments for their catalogue writes and hold it until the migration commits, at
-- once, since no other statement of the migration waits on anything: the lock waits only for the
-- writers of comments, and for no reader, and holds off each writer queued behind it for that
-- write alone. No statement takes ACCESS EXCLUSIVE on comments, and none takes a lock of another
-- table but the new one, so the migration closes no cycle with a comment write of the release
-- still serving. Half a second bounds the wait, as 20261116150000 bounds its own: past it the
-- migration fails with 55P03 having applied nothing, the writes go on, and the runner applies it
-- again (pgmigrate.LockTimeoutAttempts). The release before this one never reads the table; each
-- comment it inserts writes one more row through the trigger, and rolling back past this migration
-- is an image rollback alone, after which the queue fills with the comments of the build rolled
-- back to until this release serves again and drains it.
set local lock_timeout = '500ms';

-- kept for one release: inbox-roll-catch-up
create table comments_tuples_owed (
  comment_id uuid primary key references comments (id) on delete cascade
);

-- kept for one release: inbox-roll-catch-up
create function comments_tuples_owed_by_older_writer() returns trigger language plpgsql as $$
begin
  if current_setting('dispatch.store_marker_writer', true) is distinct from 'on' then
    insert into public.comments_tuples_owed (comment_id) values (new.id) on conflict do nothing;
  end if;
  return null;
end;
$$;

-- kept for one release: inbox-roll-catch-up
create trigger comments_tuples_owed after insert on comments
  for each row
  when (current_setting('dispatch.store_marker_writer', true) is distinct from 'on')
  execute function comments_tuples_owed_by_older_writer();
