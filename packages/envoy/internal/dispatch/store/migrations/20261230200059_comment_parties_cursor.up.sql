-- 20261230200059_comment_parties_cursor.up.sql
--
-- Where the graph census's comment pass stopped in its walk of the direct posts
-- (graphcensus.WriteOwedObjectNodes, fillDirectPostParties): the direct session, the time and the
-- id of the last post it read, in the order of comments_direct_session_created (20261230170001).
-- A build before this one states the node of a comment naming none with no parties and names it on
-- the row, so no read of the comments naming no node finds it again, and no index finds a node by
-- what it lacks: each tick reads the next batch of direct posts from here, gives the node of each
-- that holds no parties those of its conversation, and moves the row in the same transaction. Past
-- the last post the row goes back to its defaults, which sort before every post, and the next tick
-- starts again from the first.
--
-- One row, written here: the pass reads and writes the row `where singleton`. A new table no
-- earlier release names: nothing existing is read, locked or rewritten, and the release before
-- this one neither reads nor writes it, so the two builds roll together
-- (internal/dispatch/store/README.md); rolling back past it is an image rollback alone.
create table comment_parties_cursor (
  singleton boolean primary key default true check (singleton),
  direct_session_id text not null default '',
  created_at timestamptz not null default '-infinity',
  id uuid not null default '00000000-0000-0000-0000-000000000000'
);
insert into comment_parties_cursor default values;
