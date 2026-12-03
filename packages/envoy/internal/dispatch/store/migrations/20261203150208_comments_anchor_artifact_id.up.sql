-- 20261203150208_comments_anchor_artifact_id.up.sql
--
-- The document a comment's anchor names, kept as a column of its own (dispatch://INFRA-7293, the
-- architect's D6): anchor_artifact_id is anchor->>'artifact_id', null where the comment has no
-- anchor or its anchor names no document. GET /api/v2/issues/{key}/comments?artifact=<document id>
-- reads one page through comments_issue_anchor_artifact_created (20261203150312), an index over
-- this column, with an index-only scan. An index over the expression anchor->>'artifact_id' cannot
-- answer that read alone: PostgreSQL 18 makes no index-only scan of a qual over an index
-- expression (indxpath.c, check_index_only), so on 18.7, through such an index, a page at offset
-- 5,000 of an issue's 7,500 anchored comments read 5,050 of their rows and its total 7,500.
--
-- The trigger below keeps the column on every insert and on every update that writes anchor,
-- whichever build sends it, so a pod of the release before this one keeps it too; it computes the
-- value from the row the statement writes, so no writer sets the column itself. The rows stored
-- before this migration are filled at boot (store.FillCommentAnchorArtifacts,
-- 20261203150231's cursor), in committed batches, before the process serves.
--
-- The column is added with no default, so Postgres writes the catalog alone and rewrites no row.
alter table comments add column anchor_artifact_id text;

-- comments_anchor_artifact_id sets the row's anchor_artifact_id from the anchor it is written
-- with, as a before trigger, so the row is stored with both at once.
create function comments_anchor_artifact_id() returns trigger language plpgsql as $$
begin
  new.anchor_artifact_id := new.anchor->>'artifact_id';
  return new;
end;
$$;

create trigger comments_anchor_artifact_id before insert or update of anchor on comments
  for each row execute function comments_anchor_artifact_id();
