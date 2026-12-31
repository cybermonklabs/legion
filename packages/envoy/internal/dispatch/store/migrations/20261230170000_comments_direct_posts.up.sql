-- 20261230170000_comments_direct_posts.up.sql
--
-- The columns by which a comment can be a post of a direct conversation with a session, or the copy
-- of a broadcast to one of its recipients, as a message is, and the owner check that admits such a
-- post. No code of this release writes the columns. Two reads name them: the comments shadow of a
-- read at a past time answers all three (asof/shadows_posts.go), and a repeated broadcast asks by
-- broadcast_id whether a later release made its copies as comments (api.laterBuildBroadcast). The
-- columns go out one release before the code that writes them, with the indexes on them
-- (20261230170001, 20261230170002, 20261230170100), so that these indexes can stand when that code
-- starts.
--
--   direct_session_id    the session of a direct conversation, on each of its posts: the root, a
--                        reply, a broadcast's copy, a side question. Null on a comment of an issue
--                        or of a document.
--   broadcast_id         the broadcast a copy was made from, as messages.broadcast_id (0050). It has
--                        no foreign key yet.
--   broadcast_position   the copy's place among the broadcast's recipients, as
--                        messages.broadcast_position (0052).
--
-- comments_one_owner_or_session admits exactly one of issue_key, artifact_id and
-- direct_session_id. comments_one_owner (0009), which admits exactly one of issue_key and
-- artifact_id, is dropped after it. A comment that names none of the three is refused as before. The
-- release before this one writes only a comment of an issue or of a document, which the new check
-- admits too. It writes none of the new columns, and reads broadcast_id alone, in
-- api.laterBuildBroadcast, once the catalog shows the column; it finds no copy. So it serves on this
-- schema.
--
-- Every statement writes the catalog alone. Each column is nullable with no default and rewrites
-- no row. The check is added `not valid`, so it reads no stored row: comments_one_owner has held for
-- every stored row. The statements take ACCESS EXCLUSIVE on comments, and on no other table, until
-- commit, and every read and write of comments waits behind them. Half a second, shorter than
-- deadlock_timeout, makes this migration give up first with 55P03, having applied nothing, and the
-- runner tries it again within its retry budget (pgmigrate.RetryLockTimeouts).
--
-- Rolling back past this migration is an image rollback.
set local lock_timeout = '500ms';

alter table comments add column direct_session_id text;
alter table comments add column broadcast_id uuid;
-- squawk-ignore prefer-bigint-over-int
alter table comments add column broadcast_position integer;

alter table comments add constraint comments_one_owner_or_session
  check (num_nonnulls(issue_key, artifact_id, direct_session_id) = 1) not valid;

-- squawk-ignore ban-drop-constraint
alter table comments drop constraint comments_one_owner;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (direct_session_id, broadcast_id, broadcast_position) on comments to dispatch_reader;
  end if;
end
$$;
