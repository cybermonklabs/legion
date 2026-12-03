-- 20261203134807_issue_tree_marker_rules.up.sql
--
-- An issue's tree artifact is an artifacts row of kind file that its issue_trees row marks
-- (20261117045607_issue_tree_rooms), and every read of this build answers kind tree for a marked
-- row. Three triggers hold the pair to that form, whichever build writes, so they hold after an
-- image rollback too:
--
--   issue_tree_marks_a_bare_file      on issue_trees, after an insert or an update of artifact_id:
--                                     the marked artifact is of kind file and no version of it holds
--                                     content or sha256, the bytes of an uploaded file.
--   issue_tree_versions_hold_no_file  on artifact_versions, after an insert or an update of
--                                     artifact_id, content or sha256 that leaves content or sha256
--                                     set (its when clause): the version's artifact is no issue's
--                                     tree. The release before stores an upload of a binary file
--                                     under a name its owner holds a file of as that file's next
--                                     version, sha256 always set, so its upload named tree onto a
--                                     converted issue is refused here and stores nothing.
--   issue_tree_kind_stays_file        on artifacts, after an update of kind that changes it: the
--                                     row is no issue's tree.
--
-- Each probes the other table by a key: issue_trees by its unique key on artifact_id, artifacts by
-- its primary key and artifact_versions by the leading column of (artifact_id, number). Each
-- raises check_violation with its own name as the constraint, and its message begins with that
-- name and says the rule. A trigger runs after the statement's rows are written, so it reads a row
-- a sibling of a data-modifying statement wrote, as the create's and the conversion's writes of
-- a tree row, its marker and its version are read.
--
-- Locks. Each create function writes pg_proc and locks no table, so the functions come first. Each
-- create trigger takes SHARE ROW EXCLUSIVE on its table, issue_trees, artifacts and then
-- artifact_versions: no read waits, and each write of those tables waits for this migration's
-- commit, which waits for the writes already in flight. A writer that writes two of these tables in
-- the other order closes a cycle with this transaction, which holds each lock while it waits for the
-- next, so half a second, shorter than deadlock_timeout (1 s by default), makes this migration give
-- up first with 55P03 and nothing applied, and the runner applies it again, as
-- 20261101182522_search_term_queue_triggers does for the same reason.
--
-- Rolling deploy. The release before names neither function nor trigger, and writes no
-- issue_trees row; during a roll it sees no tree row, since a tree row is written only once every
-- live process lists issue_room. After an image rollback the triggers stay: that release's upload
-- of a file under a tree's name is refused, and no write of it changes a tree's kind. No stored row
-- is read or rewritten: a trigger runs only on later writes.
set local lock_timeout = '500ms';

create function issue_tree_marks_a_bare_file() returns trigger
language plpgsql as $$
begin
  if not exists (select 1 from artifacts a where a.id = new.artifact_id and a.kind = 'file') then
    raise exception 'issue_tree_marks_a_bare_file: an issue''s tree artifact is of kind file, and the tree of % names the artifact %, which is not',
      new.issue_key, new.artifact_id
      using errcode = 'check_violation', constraint = 'issue_tree_marks_a_bare_file', table = 'issue_trees';
  end if;
  if exists (
    select 1 from artifact_versions v
    where v.artifact_id = new.artifact_id and (v.content is not null or v.sha256 is not null)
  ) then
    raise exception 'issue_tree_marks_a_bare_file: no version of an issue''s tree artifact holds file bytes, and a version of the artifact %, which the tree of % names, holds content or sha256',
      new.artifact_id, new.issue_key
      using errcode = 'check_violation', constraint = 'issue_tree_marks_a_bare_file', table = 'issue_trees';
  end if;
  return null;
end
$$;

create function issue_tree_versions_hold_no_file() returns trigger
language plpgsql as $$
declare
  tree_of text;
begin
  select t.issue_key into tree_of from issue_trees t where t.artifact_id = new.artifact_id;
  if found then
    raise exception 'issue_tree_versions_hold_no_file: no version of an issue''s tree artifact holds file bytes, and version % of the artifact %, the tree of %, holds content or sha256',
      new.number, new.artifact_id, tree_of
      using errcode = 'check_violation', constraint = 'issue_tree_versions_hold_no_file', table = 'artifact_versions';
  end if;
  return null;
end
$$;

create function issue_tree_kind_stays_file() returns trigger
language plpgsql as $$
declare
  tree_of text;
begin
  select t.issue_key into tree_of from issue_trees t where t.artifact_id = new.id;
  if found then
    raise exception 'issue_tree_kind_stays_file: an issue''s tree artifact stays of kind file, and the artifact %, the tree of %, is given the kind %',
      new.id, tree_of, new.kind
      using errcode = 'check_violation', constraint = 'issue_tree_kind_stays_file', table = 'artifacts';
  end if;
  return null;
end
$$;

create trigger issue_tree_marks_a_bare_file after insert or update of artifact_id on issue_trees
  for each row execute function issue_tree_marks_a_bare_file();

create trigger issue_tree_kind_stays_file after update of kind on artifacts
  for each row when (old.kind is distinct from new.kind) execute function issue_tree_kind_stays_file();

create trigger issue_tree_versions_hold_no_file after insert or update of artifact_id, content, sha256 on artifact_versions
  for each row when (new.content is not null or new.sha256 is not null) execute function issue_tree_versions_hold_no_file();
