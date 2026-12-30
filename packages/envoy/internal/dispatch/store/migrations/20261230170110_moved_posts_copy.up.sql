-- 20261230170110_moved_posts_copy.up.sql
--
-- The record of release 1's copy of the messages, which makes each message's comment after this
-- release's migrations, in committed batches (store.CopyMovedPosts, the release pass
-- moved-posts-copy). moved_posts_copy holds one row: the step the copy is at ('ended' once every
-- step has ended), the key of the last source row its step's batches read (null before the step's
-- first batch and once it has ended), and whether the copy is done, which readiness reads before a
-- process of this build serves: the pass sets it once every step has ended and the block texts the
-- copy queued are recorded. The cursor holds keys alone, never a body or other content of a post, so
-- the release that drops the message tables keeps this table. Each batch takes the row `for update`
-- before any other row and moves it in its own transaction, so a stopped run leaves the next batch
-- to the next run and two runs at once take turns.
--
-- Once the copy is done, the moved posts' tick of a process of this build marks the copied posts on
-- an issue owed their embedding windows, a small group at a time and only while no embedding waits,
-- so the text written now never waits behind them (docs.ReconcileMovedPosts). windows_cursor is the
-- last post a group reached, the nil uuid, which sorts before every post, until the first, and null
-- once every post has been reached.
--
-- A database with no messages starts done. The bridge's triggers stand before this record
-- (20261230170104), so a message written after it has its comment at once.
--
-- The release before this one does not read the table; rolling back past this migration is its
-- .down.sql.
set local lock_timeout = '500ms';

create table moved_posts_copy (
  singleton boolean primary key default true check (singleton),
  step text not null default '',
  cursor text[],
  done boolean not null,
  windows_cursor uuid default '00000000-0000-0000-0000-000000000000'
);

insert into moved_posts_copy (done) select not exists (select from messages);
