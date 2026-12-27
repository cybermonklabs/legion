-- 20261227170110_moved_posts_copy.up.sql
--
-- The record of release 1's copy of the moved posts, which carries every message and each row that
-- names one to the comment side after this release's migrations, in committed batches
-- (store.CopyMovedPosts, the release pass moved-posts-copy). moved_posts_copy holds one row: the
-- step the copy is at ('ended' once every step has ended), the key of the last source row its
-- step's batches carried (null before the step's first batch and once it has ended), and whether
-- the copy is done, which readiness reads before a process of this build serves: the pass sets it
-- once every step has ended and its drain of the block texts the copy queued has ended or given
-- up. The cursor holds keys alone (ids, depths, times, logins), never a body or other
-- content of a post, so the release that drops the message tables keeps this table. Each batch
-- takes the row `for update` before any base row and moves it in its own transaction, so a stopped
-- run leaves the next batch to the next run and two runs at once take turns.
-- Once the copy is done, the moved posts' tick of a process of this build marks the copied posts on
-- an issue owed their embedding windows, a small group at a time and only while no embedding waits,
-- so the text written now never waits behind them (docs.ReconcileMovedPosts). windows_cursor is the
-- last post a group reached, the nil uuid, which sorts before every post, until the first, and null
-- once every post has been reached.
--
-- moved_posts_copy_threads is the copy of messages' order: each message a root reaches, with its
-- depth in its thread and its created_at, which the copy fills in one read of messages and then
-- carries by depth, roots first, in batches by (depth, created_at, id), since reply_to and answers
-- are foreign keys that cannot be deferred. The copy empties it in the batch that ends the copy of
-- the messages' threads.
--
-- A database with no messages and no unassigned comment-attempt aliases starts done. The arm
-- precedes this record, so later writers commit complete pairs in their own transactions.
--
-- The release before this one reads neither table; rolling back past this migration is its
-- .down.sql.
set local lock_timeout = '500ms';

create table moved_posts_copy (
  singleton boolean primary key default true check (singleton),
  step text not null default '',
  cursor text[],
  done boolean not null,
  windows_cursor uuid default '00000000-0000-0000-0000-000000000000'
);

insert into moved_posts_copy (done)
select not exists (select from messages)
   and not exists (select from comment_deliveries where post_attempt is null);

create table moved_posts_copy_threads (
  id uuid primary key,
  depth integer not null,
  created_at timestamptz not null
);

create index moved_posts_copy_threads_order on moved_posts_copy_threads (depth, created_at, id);
