-- Record the PR-checks history imports of the delivery reconcile as fixed ranges, so a settings
-- save never restarts one: PutSettings queues the 28 days before a repository's first save, and
-- the import walks a range in one-hour windows (delivery.Reconcile.backfillChecksRuns).
-- Keep delivery_reconcile_progress: the release before writes it during a rolling release, and the
-- PR-checks catch-up of 20261225065300 still bounds its listing by the progress stored there, which
-- this release no longer advances.
create table delivery_check_history (
    repo text not null,
    workflow_path text not null,
    starts_at timestamptz not null,
    ends_at timestamptz not null,
    through timestamptz not null,
    automatic boolean not null,
    primary key (repo, workflow_path, starts_at, ends_at),
    constraint delivery_check_history_progress check (starts_at <= through and through <= ends_at),
    -- An empty range is only the record that a repository configured before this table counts as
    -- having had its first save.
    constraint delivery_check_history_range check (starts_at < ends_at or automatic)
);

-- The newly created table is empty and cannot yet be read by a server.
-- squawk-ignore require-concurrent-index-creation
create unique index delivery_check_history_automatic_repo
    on delivery_check_history (lower(repo)) where automatic;

-- Resume the one observed backfill without widening its original range.
insert into delivery_check_history (repo, workflow_path, starts_at, ends_at, through, automatic)
select split_part(scope, ' ', 1), substr(scope, strpos(scope, ' ') + 1),
       date_trunc('second', began_at) - interval '672 hours', date_trunc('second', began_at),
       greatest(date_trunc('second', began_at) - interval '672 hours',
                least(date_trunc('second', through), date_trunc('second', began_at))), true
from delivery_reconcile_progress
where step = 'backfill/runs/pr_checks' and began_at is not null;

-- Previously configured repositories with no recorded backfill are already enrolled.
-- An empty range records that fact without asserting that any history was imported.
insert into delivery_check_history (repo, workflow_path, starts_at, ends_at, through, automatic)
select deploy_repo, pr_checks_workflow_path, date_trunc('second', updated_at),
       date_trunc('second', updated_at), date_trunc('second', updated_at), true
from delivery_settings where singleton
on conflict do nothing;

-- delivery_runs.run_status and delivery_runs.run_updated_at are GitHub's status and updated_at of
-- the stored attempt, as the last ordered write of a PR-checks run stored them: the intake stores a
-- PR-checks run from its webhook envelope, and the history import and the catch-up from GitHub's
-- answer, only where it is newer than the row (delivery.upsertCheckRun), and these two order two
-- snapshots of one attempt. Rows stored before are not backfilled: upsertCheckRun ranks a row with
-- completed_at as completed, and one with no status below every status. The release before names its
-- insert columns and never names these, so it keeps working beside this release; the trigger below
-- keeps an ordered row's order against its writes. The nullable columns have no default, so the add
-- rewrites no stored row and holds ACCESS EXCLUSIVE on delivery_runs for the catalog write alone.
alter table delivery_runs add column run_status text, add column run_updated_at timestamptz;

-- The release before writes a PR-checks run without the order of delivery.upsertCheckRun (its
-- intake, its five-minute listing and its catch-up write through its not-older guard, and the
-- release before that with no guard), so during a rolling release or after an image rollback it
-- could lower a stored attempt, clear a stored completion, or put an older snapshot of an attempt
-- over the one an envelope stored. This trigger orders every writer of a pr_checks row that stays a
-- pr_checks row. Returning null skips that row's update, also within insert ... on conflict do
-- update, whose affected-row count then reads 0:
--   1. an update to a lower attempt, or to no attempt, of a row holding an attempt is skipped;
--   2. an update that clears the completion of the stored attempt is skipped;
--   3. a row an ordered write stored holds run_status. An update that leaves run_status and
--      run_updated_at as stored but changes a run fact comes from a writer that does not order
--      snapshots: for the stored attempt it is skipped, unless it completes the attempt the row
--      holds running, the one snapshot of an attempt that no other can follow; for a later attempt,
--      and for that completion, the facts are kept and run_status and run_updated_at are cleared,
--      so the next ordered write compares with the stored completion alone.
-- delivery.upsertCheckRun never makes an update rules 1 and 2 skip. Within one attempt it writes only
-- a snapshot whose run_status or run_updated_at differs from the stored one, so rule 3 never skips
-- it. Its write of a later attempt whose run_status and run_updated_at happen to equal the stored
-- ones meets rule 3 as a write without order would: it is kept, with run_status and run_updated_at
-- cleared, and the next ordered write of that attempt meets the row as one a writer without order
-- stored.
-- create trigger holds SHARE ROW EXCLUSIVE on delivery_runs, which the add above already holds as
-- ACCESS EXCLUSIVE.
create function delivery_runs_keep_newer_check_run() returns trigger language plpgsql as $$
begin
  if old.run_attempt is not null and (new.run_attempt is null or new.run_attempt < old.run_attempt) then
    return null;
  end if;
  if new.run_attempt is not distinct from old.run_attempt and old.completed_at is not null and new.completed_at is null then
    return null;
  end if;
  if old.run_status is not null
    and new.run_status is not distinct from old.run_status
    and new.run_updated_at is not distinct from old.run_updated_at
    and (new.run_attempt, new.started_at, new.completed_at, new.conclusion, new.head_sha, new.created_at,
         new.head_commit_at, new.pr_number, new.url, new.head_branch, new.event)
      is distinct from (old.run_attempt, old.started_at, old.completed_at, old.conclusion, old.head_sha, old.created_at,
         old.head_commit_at, old.pr_number, old.url, old.head_branch, old.event) then
    if new.run_attempt is not distinct from old.run_attempt and not (old.completed_at is null and new.completed_at is not null) then
      return null;
    end if;
    new.run_status := null;
    new.run_updated_at := null;
  end if;
  return new;
end;
$$;

create trigger delivery_runs_keep_newer_check_run before update on delivery_runs
  for each row when (old.kind = 'pr_checks' and new.kind = 'pr_checks')
  execute function delivery_runs_keep_newer_check_run();

-- CREATE OR REPLACE keeps the trigger bound to this function. A write that changes only the order
-- columns, which no view of the delivery timeline shows, logs no change, as 20261225063150 made it
-- for the workflow path and the attempt of the jobs-unfetchable mark.
create or replace function delivery_runs_changed() returns trigger language plpgsql as $$
declare
  ignored constant text[] := array['jobs_complete', 'jobs_final_attempt', 'jobs_final_digest', 'workflow_path',
    'jobs_unfetchable_attempt', 'jobs_unfetchable_attempt_at', 'run_status', 'run_updated_at'];
begin
  if tg_op = 'INSERT' then
    perform delivery_change_log('run', new.kind, new.repo, new.run_id::text, null, greatest(new.head_commit_at, new.started_at));
  elsif tg_op = 'DELETE' then
    perform delivery_change_log('run', old.kind, old.repo, old.run_id::text, greatest(old.head_commit_at, old.started_at), null);
  elsif (to_jsonb(old) - ignored) is distinct from (to_jsonb(new) - ignored) then
    perform delivery_change_log('run', new.kind, new.repo, new.run_id::text,
      greatest(old.head_commit_at, old.started_at), greatest(new.head_commit_at, new.started_at));
  end if;
  return null;
end $$;
