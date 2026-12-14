-- 20261214092005_capture_retention_doc_snapshots.up.sql
--
-- Copies each doc_snapshots row of a document that holds a Markdown version still needing history
-- into capture_retention_doc_snapshots before an UPDATE overwrites it or a DELETE removes it
-- (20261214085220_capture_retention_copies says what the copies are for). A version still needs
-- history while it holds Markdown and has neither a source row nor a classification row, and while
-- it does, every snapshot of its document is evidence for it.
--
-- The trigger is the table's, so it covers every statement of every build that serves this
-- database, the release before this one included: a named snapshot's capture, whose
-- insert ... on conflict do update overwrites a snapshot of the same name and fires the UPDATE
-- trigger with the row it overwrote, and the deletes of a document's whole history, a rebuild's and
-- a history delete's (package docs). An UPDATE is copied as the row stood before it.
--
-- As capture_retain_doc_updates (20261214090336) does, two statement-level triggers, one for each
-- event, copy the rows their statement took from its transition table in one insert, after the
-- statement and inside its transaction, holding no lock beyond the insert's and deferring nothing.
-- A document whose artifacts row is gone has no version left, so nothing of it is copied, and the
-- capture record tables the function names are resolved when the trigger runs.
--
-- create trigger takes SHARE ROW EXCLUSIVE on doc_snapshots for this migration's short
-- transaction: a snapshot's write waits behind it, and a read does not.
create function capture_retain_doc_snapshots() returns trigger
language plpgsql as $$
begin
  insert into capture_retention_doc_snapshots (artifact_id, name, version, state, created_at)
  select gone.artifact_id, gone.name, gone.version, gone.state, gone.created_at
  from gone
  where exists (
    select 1 from artifact_versions v
    where v.artifact_id = gone.artifact_id
      and v.markdown is not null
      and not exists (
        select 1 from artifact_version_sources s where s.artifact_id = v.artifact_id and s.version_number = v.number)
      and not exists (
        select 1 from version_source_classifications c where c.artifact_id = v.artifact_id and c.version_number = v.number))
  order by gone.artifact_id, gone.name;
  return null;
end
$$;

create trigger capture_retention_doc_snapshots_update after update on doc_snapshots
  referencing old table as gone
  for each statement execute function capture_retain_doc_snapshots();

create trigger capture_retention_doc_snapshots_delete after delete on doc_snapshots
  referencing old table as gone
  for each statement execute function capture_retain_doc_snapshots();
