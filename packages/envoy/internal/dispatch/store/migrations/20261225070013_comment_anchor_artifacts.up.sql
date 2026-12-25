-- 20261225070013_comment_anchor_artifacts.up.sql
--
-- The document each comment of an issue is anchored in, kept in a table of its own:
-- comment_anchor_artifacts holds one row for each comment whose issue_key is not null and whose
-- anchor->>'artifact_id' is not null, with that issue_key, that artifact_id and the comment's
-- created_at. GET /api/v2/issues/{key}/comments?artifact=<document id> reads one page of ids and
-- its total from comment_anchor_artifacts_issue_artifact_created alone, oldest first and then by
-- id, with the page's limit and offset, so a deep offset passes index entries and reads no
-- comment's row; only the page's rows are read, by comments_pkey. An index over the expression
-- anchor->>'artifact_id' cannot answer that read alone: PostgreSQL 18 makes no index-only scan of a
-- qual over an index expression (indxpath.c, check_index_only), so on 18.7, through such an index,
-- a page at offset 5,000 of an issue's 7,500 anchored comments read 5,050 of their rows and its
-- total 7,500. A column of comments would hold the value, but adding one takes ACCESS EXCLUSIVE on
-- comments, which every request reads.
--
-- The triggers below keep the table on every insert of an anchored comment of an issue and on
-- every update that moves its issue_key, its anchor's artifact_id or its created_at, whichever
-- build sends it, so a pod of the release before this one keeps it too; each computes the row from
-- the comment the statement wrote, so no writer writes the table itself. A comment's delete takes
-- its row with it (the foreign key's cascade). A delete of a comment through the routes only stamps
-- deleted_at, and the lists show a deleted comment, so deleted_at moves no row. The rows of the
-- comments stored before this migration are written by the comment-anchor-artifacts-fill release
-- pass (store.FillCommentAnchorArtifacts, 20261225070014's cursor), in committed batches, which
-- envoy-dispatch migrate or a step-off boot runs before the release serves.
--
-- comments' locks: the foreign key and the two create trigger statements take SHARE ROW EXCLUSIVE
-- on comments, which waits for the transactions that have written a comment and holds back new
-- writes while it waits, under the runner's five-second bound (pgmigrate.LockTimeout), and leaves
-- its reads alone. Every comment written before the triggers exist is committed by then, so the
-- pass's fill, which runs after the migrations, reads it. The index is built with the table, which
-- is empty, so it locks no other table.
create table comment_anchor_artifacts (
  comment_id uuid primary key references comments (id) on delete cascade,
  issue_key text not null,
  artifact_id text not null,
  created_at timestamptz not null
);

create index comment_anchor_artifacts_issue_artifact_created
  on comment_anchor_artifacts (issue_key, artifact_id, created_at, comment_id);

-- comment_anchor_artifacts_keep writes the row of the comment the statement wrote, or deletes it
-- where the comment is no longer an anchored comment of an issue. It is an after trigger, so the
-- row's foreign key finds the comment.
create function comment_anchor_artifacts_keep() returns trigger language plpgsql as $$
begin
  if new.issue_key is null or new.anchor->>'artifact_id' is null then
    delete from comment_anchor_artifacts where comment_id = new.id;
    return null;
  end if;
  insert into comment_anchor_artifacts as kept (comment_id, issue_key, artifact_id, created_at)
    values (new.id, new.issue_key, new.anchor->>'artifact_id', new.created_at)
    on conflict (comment_id) do update
      set issue_key = excluded.issue_key, artifact_id = excluded.artifact_id, created_at = excluded.created_at
      where (kept.issue_key, kept.artifact_id, kept.created_at)
            is distinct from (excluded.issue_key, excluded.artifact_id, excluded.created_at);
  return null;
end;
$$;

create trigger comment_anchor_artifacts_inserted after insert on comments
  for each row when (new.issue_key is not null and new.anchor->>'artifact_id' is not null)
  execute function comment_anchor_artifacts_keep();

create trigger comment_anchor_artifacts_updated after update of issue_key, anchor, created_at on comments
  for each row when ((old.issue_key, old.anchor->>'artifact_id', old.created_at)
                     is distinct from (new.issue_key, new.anchor->>'artifact_id', new.created_at))
  execute function comment_anchor_artifacts_keep();

-- The read role dispatch_reader reads a table a migration adds only once that migration grants it
-- the table's columns by name, and never a credential (store's dispatch_reader_test.go); a
-- deployment whose migration login cannot make roles makes the role first.
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    create role dispatch_reader nologin;
  end if;
exception when duplicate_object or unique_violation then
  null;
end
$$;
grant select (comment_id, issue_key, artifact_id, created_at) on comment_anchor_artifacts to dispatch_reader;
