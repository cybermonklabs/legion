-- 20261214090505_capture_retention_request_keys.up.sql
--
-- Copies each committed upload key whose version still needs history into
-- capture_retention_request_keys before a DELETE removes it
-- (20261214085220_capture_retention_copies says what the copies are for). A keyed upload queues
-- its recovery point, {artifact_id, version}, in the transaction that writes the version, and the
-- keyed-request layer sets committed_at in that same transaction (api's queueRequestKeyRecovery
-- and markRequestKeyCommitted): a committed row holding that point binds the upload to that
-- version, whether or not its answer, written by a later statement, was stored. No other route's
-- point holds both members. The version still needs history while it holds Markdown and has
-- neither a source row nor a classification row.
--
-- The trigger is the table's, so it covers both deletes that expire a key in every build that
-- serves this database, the release before this one included: the sweep of every key past its
-- window (api's sweepRequestKeys) and the delete of the one key a repeat found past its window,
-- after which the repeat claims the same primary key again (claimRequestKey). A key deleted before
-- this migration ran was never copied, and nothing here copies a key that is still stored. No
-- UPDATE removes a recovery point: the point is written only where the row holds none.
--
-- One statement-level trigger reads the rows its delete took from its transition table and copies
-- them in one insert, after the delete and inside its transaction, holding no lock beyond the
-- insert's and deferring nothing. A point whose members are not a uuid and an integer is no
-- upload's and is skipped, so no stored value can make the delete fail. A document whose artifacts
-- row is gone has no version left, so nothing of it is copied, and the capture record tables the
-- function names are resolved when the trigger runs.
--
-- create trigger takes SHARE ROW EXCLUSIVE on request_keys for this migration's short
-- transaction: a keyed write's claim waits behind it, and a read does not.
create function capture_retain_request_keys() returns trigger
language plpgsql as $$
begin
  insert into capture_retention_request_keys (
    artifact_id, version_number, recovery, login, idempotency_key, request_digest, method, path,
    attempt, committed_at, created_at, status, headers, response)
  select point.artifact_id, point.version_number, point.recovery, point.login, point.idempotency_key,
         point.request_digest, point.method, point.path, point.attempt, point.committed_at,
         point.created_at, point.status, point.headers, point.response
  from (
    select gone.*,
           case when pg_input_is_valid(gone.recovery ->> 'artifact_id', 'uuid')
                then (gone.recovery ->> 'artifact_id')::uuid end as artifact_id,
           case when pg_input_is_valid(gone.recovery ->> 'version', 'integer')
                then (gone.recovery ->> 'version')::integer end as version_number
    from gone
    where gone.committed_at is not null
  ) point
  where exists (
    select 1 from artifact_versions v
    where v.artifact_id = point.artifact_id
      and v.number = point.version_number
      and v.markdown is not null
      and not exists (
        select 1 from artifact_version_sources s where s.artifact_id = v.artifact_id and s.version_number = v.number)
      and not exists (
        select 1 from version_source_classifications c where c.artifact_id = v.artifact_id and c.version_number = v.number))
  order by point.login, point.idempotency_key;
  return null;
end
$$;

create trigger capture_retention_request_keys_delete after delete on request_keys
  referencing old table as gone
  for each statement execute function capture_retain_request_keys();
