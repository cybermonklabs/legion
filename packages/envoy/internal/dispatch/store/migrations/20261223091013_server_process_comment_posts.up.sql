-- 20261223091013_server_process_comment_posts.up.sql
--
-- Records each server process of a build that writes every plain-text post as a comment, in a
-- registration table of its own, as server_process_rank_lock_order (20261217112819) records its
-- fact, so this migration takes no lock on server_processes, which every serving process reads and
-- heartbeats through a roll. A server_processes row that is live and has no row here is a process
-- of an earlier build, which still writes messages, so a read can tell whether such a process
-- serves beside this build.
--
-- Admission writes the row in the statement that writes the server_processes row, and
-- deregistration and the prune delete it in the statements that delete that row. An earlier build
-- writes only the server_processes row and needs no change to serve beside this one.
--
-- The table has no foreign key and no backfill, so its creation reads and locks no existing table.
-- Rolling back past it is an image rollback alone.
set local lock_timeout = '500ms';

create table server_process_comment_posts (
  instance uuid primary key,
  registered_at timestamptz not null default now()
);
