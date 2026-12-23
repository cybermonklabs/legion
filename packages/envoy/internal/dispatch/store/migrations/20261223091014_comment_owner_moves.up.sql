-- 20261223091014_comment_owner_moves.up.sql
--
-- One row per comment whose owner a trigger set for an earlier build's write: when that build's
-- relay sends a carried post to a role and names the session that took it, the mirror sets the
-- comment's direct_session_id in the same transaction and records the move here, since a trigger
-- writes no graph node. The comment pass of the graph census reads these rows each tick, restates
-- each such comment's node with its conversation's parties, and deletes the row in the same
-- transaction.
--
-- The foreign key to comments deletes the row with its comment. Creating the table takes ACCESS
-- EXCLUSIVE on the new table alone, which no other transaction can see yet, and the foreign key
-- takes SHARE ROW EXCLUSIVE on comments, which holds every write of comments and no read for the
-- moment of the catalog write. Half a second, shorter than deadlock_timeout, makes this migration
-- give up first with 55P03, having applied nothing, and the runner tries it again within its retry
-- budget (internal/pgmigrate/doc.go). The release before this one neither reads nor writes the
-- table. Rolling back past it is an image rollback alone.
set local lock_timeout = '500ms';

create table comment_owner_moves (
  comment_id uuid primary key references comments (id) on delete cascade,
  moved_at timestamptz not null
);
