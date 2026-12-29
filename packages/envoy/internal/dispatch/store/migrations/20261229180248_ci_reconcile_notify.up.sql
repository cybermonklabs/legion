-- A committed change to a legacy CI head can move its next read. Notify from the table so
-- writers from the previous release wake the new worker during a rollout. PostgreSQL folds
-- repeat notifications within a transaction. Keep failure backoff on the head row so a
-- successor honors it. The added columns require a catalog lock and rewrite no rows.

alter table pull_request_heads
  add column ci_reconcile_retry_at timestamptz,
  add column ci_reconcile_read_failures integer not null default 0,
  add column ci_reconcile_workflow_failures integer not null default 0;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (ci_reconcile_retry_at, ci_reconcile_read_failures, ci_reconcile_workflow_failures)
      on pull_request_heads to dispatch_reader;
  end if;
end
$$;

create function ci_reconcile_reset_retry() returns trigger language plpgsql as $$
begin
  new.ci_reconcile_retry_at := null;
  new.ci_reconcile_read_failures := 0;
  new.ci_reconcile_workflow_failures := 0;
  return new;
end $$;

-- Sort after pull_request_heads_ci_version so NEW includes the version of a same-SHA reopen.
create trigger pull_request_heads_ci_version_reset_retry
  before update of head_sha, ci_head_version, state, opened_at on pull_request_heads
  for each row when (
    (old.head_sha, old.ci_head_version, old.state) is distinct from (new.head_sha, new.ci_head_version, new.state))
  execute function ci_reconcile_reset_retry();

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
     old.ci_read_sha, old.ci_read_whole_sha, old.ci_gave_up_sha, old.ci_record_expires_at, old.read_via,
     old.ci_reconcile_retry_at)
    is distinct from
    (new.repo, new.number, new.head_sha, new.state, new.event_at, new.ci_head_version, new.ci_read_version,
     new.ci_read_sha, new.ci_read_whole_sha, new.ci_gave_up_sha, new.ci_record_expires_at, new.read_via,
     new.ci_reconcile_retry_at))
  execute function ci_reconcile_notify();

create trigger ci_reconcile_notify_delete after delete on pull_request_heads
  for each row
  execute function ci_reconcile_notify();
