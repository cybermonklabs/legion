-- 20261230200008_comments_broadcast_id_fkey.up.sql
--
-- The foreign key of comments.broadcast_id (20261230170000) to broadcasts, as messages.broadcast_id
-- has. It is added `not valid`, so it reads no stored row. It has a file of its own because it locks
-- broadcasts too, and a migration that stops the reads of comments locks no other table
-- (busy_tables.txt).
--
-- It takes SHARE ROW EXCLUSIVE on both tables until commit, which holds up their writes and no read.
-- Both locks are asked for at once with nowait, so the migration never holds one table while it
-- waits for the other: where one is held it has applied nothing, and the runner tries it again
-- within its retry budget (pgmigrate.RetryLockTimeouts). Rolling back past it is an image rollback
-- alone: the release before this one writes no broadcast_id.
set local lock_timeout = '500ms';

lock table comments, broadcasts in share row exclusive mode nowait;

alter table comments add constraint comments_broadcast_id_fkey
  foreign key (broadcast_id) references broadcasts (id) not valid;
