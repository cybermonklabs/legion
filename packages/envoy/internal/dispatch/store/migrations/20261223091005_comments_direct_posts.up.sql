-- 20261223091005_comments_direct_posts.up.sql
--
-- A comment can be a post of a direct conversation with a session, and the copy of a broadcast to
-- one of its recipients, as a message is today. These are the columns that say so, and the owner
-- check that admits such a post.
--
--   direct_session_id    the session of a direct conversation, on each of its posts: the root, a
--                        reply, a broadcast's copy, a side question. Null on a comment of an issue
--                        or of a document.
--   broadcast_id         the broadcast a copy was made from, as messages.broadcast_id (0050), with
--                        its foreign key to broadcasts.
--   broadcast_position   the copy's place among the broadcast's recipients, as
--                        messages.broadcast_position (0052).
--   carried_role         `role:<name>` on a message to a role that the copy or the mirror carried
--                        to the comment side, and nothing on any other row. Only they write it,
--                        and it stays once the post has its owner.
--
-- comments_one_owner_or_session admits exactly one of issue_key, artifact_id and
-- direct_session_id, or none of them on a row that carried_role marks: a message to a role that no
-- attempt has brought to a session yet has no owner. comments_one_owner (0009), which admits
-- exactly one of issue_key and artifact_id, is dropped after it. The release before this one
-- writes only a comment of an issue or of a document, which the new check admits too, and names
-- none of the new columns, so it serves on this schema.
--
-- Every statement writes the catalog alone. Each column is nullable with no default and rewrites
-- no row. The foreign key and the check are added `not valid`, so neither reads a stored row:
-- every stored row has a null broadcast_id and exactly one owner. The foreign key takes SHARE ROW
-- EXCLUSIVE on broadcasts, which only a broadcast's send writes. The rest take ACCESS EXCLUSIVE on
-- comments until commit, and every read and write of comments waits behind them. Half a second,
-- shorter than deadlock_timeout, makes this migration give up first with 55P03, having applied
-- nothing, and the runner tries it again within its retry budget (internal/pgmigrate/doc.go).
--
-- Rolling back past this migration is an image rollback while no comment has no issue and no
-- document; once one does, the release before this one does not read it, and the down file's
-- check refuses it.
set local lock_timeout = '500ms';

alter table comments add column direct_session_id text;
alter table comments add column broadcast_id uuid;
-- messages.broadcast_position, whose value a carried copy keeps, is an integer.
-- squawk-ignore prefer-bigint-over-int
alter table comments add column broadcast_position integer;

alter table comments add constraint comments_broadcast_id_fkey
  foreign key (broadcast_id) references broadcasts (id) not valid;

alter table comments add column carried_role text;

alter table comments add constraint comments_one_owner_or_session check (
  num_nonnulls(issue_key, artifact_id, direct_session_id) = 1
  or (carried_role is not null and num_nonnulls(issue_key, artifact_id, direct_session_id) = 0)
) not valid;

-- The check above admits every row this one does.
-- squawk-ignore ban-drop-constraint
alter table comments drop constraint comments_one_owner;
