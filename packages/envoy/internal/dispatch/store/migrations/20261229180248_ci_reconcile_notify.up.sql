-- A committed change to a legacy CI head can move its next read. Notify from the table so
-- writers from the previous release wake the new worker during a rollout. PostgreSQL folds
-- repeat notifications within a transaction. The triggers change only the catalog and take
-- SHARE ROW EXCLUSIVE on pull_request_heads for this migration.
create function ci_reconcile_notify() returns trigger language plpgsql as $$
begin
  perform pg_notify('dispatch_ci_reconcile', '');
  return null;
end $$;

create trigger ci_reconcile_notify_insert after insert on pull_request_heads
  for each row
  execute function ci_reconcile_notify();

create trigger ci_reconcile_notify_update after update on pull_request_heads
  for each row when (
    (old.repo, old.number, old.head_sha, old.state, old.event_at, old.ci_head_version, old.ci_read_version,
     old.ci_read_sha, old.ci_read_whole_sha, old.ci_gave_up_sha, old.ci_record_expires_at, old.read_via)
    is distinct from
    (new.repo, new.number, new.head_sha, new.state, new.event_at, new.ci_head_version, new.ci_read_version,
     new.ci_read_sha, new.ci_read_whole_sha, new.ci_gave_up_sha, new.ci_record_expires_at, new.read_via))
  execute function ci_reconcile_notify();

create trigger ci_reconcile_notify_delete after delete on pull_request_heads
  for each row
  execute function ci_reconcile_notify();
