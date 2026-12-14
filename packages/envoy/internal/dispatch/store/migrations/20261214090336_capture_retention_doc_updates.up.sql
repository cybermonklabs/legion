-- 20261214090336_capture_retention_doc_updates.up.sql
--
-- Copies each doc_updates row that a Markdown version still needs into
-- capture_retention_doc_updates before an UPDATE rewrites it or a DELETE removes it
-- (20261214085220_capture_retention_copies says what the copies are for). A version still needs
-- the rows at or below its cursor, doc_update_version, or every row where that cursor is 0, while
-- it holds Markdown and has neither a source row nor a classification row.
--
-- The trigger is the table's, so it covers every statement of every build that serves this
-- database, the release before this one included: compaction's fold, which overwrites the fold
-- point's row with the folded state and class, and its delete of the rows below that point; the
-- delete of the rows above a prune's ceiling, which a prune, a prune's recovery and a room's
-- append each send, the immediate appends of a block-id backfill among them; and the deletes of a
-- document's whole history, a rebuild's and a history delete's (package docs). An UPDATE is copied
-- as the row stood before it.
--
-- Two statement-level triggers, one for each event, since a trigger with a transition table takes
-- one event, read the rows their statement took from that table. A compaction that deletes
-- thousands of rows copies them in one insert, after one read of each document's versions, never
-- row by row. Each runs after its statement, inside its transaction, and takes no lock beyond its
-- insert's, so no update or delete waits on it and nothing is deferred to the commit.
--
-- A version row cannot outlive its artifacts row (artifact_versions' foreign key), so a document
-- whose artifacts row is gone, as a statement that removes a document whole leaves it, has no
-- version that needs a row, and nothing of it is copied.
--
-- The function names artifact_version_sources and version_source_classifications, which the
-- capture record migrations create; PL/pgSQL resolves those names when the trigger runs, not when
-- this migration applies.
--
-- create trigger takes SHARE ROW EXCLUSIVE on doc_updates for this migration's short transaction:
-- an append waits behind it, and a read does not.
create function capture_retain_doc_updates() returns trigger
language plpgsql as $$
begin
  insert into capture_retention_doc_updates (artifact_id, version, update, content_changed, created_at)
  select gone.artifact_id, gone.version, gone.update, gone.content_changed, gone.created_at
  from gone
  join (
    select v.artifact_id, bool_or(v.doc_update_version = 0) as every_row, max(v.doc_update_version) as cursor
    from artifact_versions v
    where v.artifact_id in (select artifact_id from gone)
      and v.markdown is not null
      and not exists (
        select 1 from artifact_version_sources s where s.artifact_id = v.artifact_id and s.version_number = v.number)
      and not exists (
        select 1 from version_source_classifications c where c.artifact_id = v.artifact_id and c.version_number = v.number)
    group by v.artifact_id
  ) needed on needed.artifact_id = gone.artifact_id
  where needed.every_row or gone.version <= needed.cursor
  order by gone.artifact_id, gone.version;
  return null;
end
$$;

create trigger capture_retention_doc_updates_update after update on doc_updates
  referencing old table as gone
  for each statement execute function capture_retain_doc_updates();

create trigger capture_retention_doc_updates_delete after delete on doc_updates
  referencing old table as gone
  for each statement execute function capture_retain_doc_updates();
