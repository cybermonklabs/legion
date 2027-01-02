-- 20270103000000_drop_delivery_record.up.sql
--
-- Drops the settings of the removed delivery pages, their record of pull requests, CI runs and deploys, and the log of its
-- changes. delivery_pull_requests goes in the next file, because its key to issues locks that busy table too. It loses its
-- triggers here: the delete of an issue still updates it, and the triggers would write to tables that are gone.
--
-- deploys, issue_facts and issue_filings stay. Each loses a key or a trigger, which is a change of the catalog alone. The
-- file takes every lock at once or none, and the runner tries again where another transaction holds one.
--
-- No .down.sql: no release at or above the rollback floor reads or writes these tables.
set local lock_timeout = '1s';
lock table public.deploys, public.issue_facts, public.issue_filings, public.delivery_pull_requests,
  public.pull_request_deploys, public.delivery_run_jobs, public.delivery_run_warnings, public.delivery_runs,
  public.delivery_session_group_members, public.delivery_session_groups, public.delivery_settings,
  public.delivery_reconcile_progress, public.delivery_changes, public.delivery_changes_pending
  in access exclusive mode nowait;

drop trigger issue_facts_changed on public.issue_facts;
drop trigger issue_filings_changed on public.issue_filings;
drop trigger delivery_forget_title_only_keys on public.delivery_pull_requests;
drop trigger delivery_pull_requests_changed on public.delivery_pull_requests;
drop trigger delivery_pull_requests_mirror on public.delivery_pull_requests;
alter table public.delivery_pull_requests drop constraint delivery_pull_requests_deploy_id_fkey;

-- legion-envoy-vRECORD-CODE stopped using pull_request_deploys.
-- squawk-ignore ban-drop-table
drop table public.pull_request_deploys;

-- legion-envoy-vRECORD-CODE stopped using delivery_run_jobs.
-- squawk-ignore ban-drop-table
drop table public.delivery_run_jobs;

-- legion-envoy-vRECORD-CODE stopped using delivery_run_warnings.
-- squawk-ignore ban-drop-table
drop table public.delivery_run_warnings;

-- legion-envoy-vRECORD-CODE stopped using delivery_runs.
-- squawk-ignore ban-drop-table
drop table public.delivery_runs;

-- legion-envoy-vRECORD-CODE stopped using delivery_session_group_members.
-- squawk-ignore ban-drop-table
drop table public.delivery_session_group_members;

-- legion-envoy-vRECORD-CODE stopped using delivery_session_groups.
-- squawk-ignore ban-drop-table
drop table public.delivery_session_groups;

-- legion-envoy-vRECORD-CODE stopped using delivery_settings.
-- squawk-ignore ban-drop-table
drop table public.delivery_settings;

-- legion-envoy-vRECORD-CODE stopped using delivery_reconcile_progress.
-- squawk-ignore ban-drop-table
drop table public.delivery_reconcile_progress;

-- legion-envoy-vRECORD-CODE stopped using delivery_changes.
-- squawk-ignore ban-drop-table
drop table public.delivery_changes;

-- legion-envoy-vRECORD-CODE stopped using delivery_changes_pending.
-- squawk-ignore ban-drop-table
drop table public.delivery_changes_pending;

-- legion-envoy-vRECORD-CODE stopped using issue_facts_changed.
-- squawk-ignore ban-drop-function
drop function public.issue_facts_changed();

-- legion-envoy-vRECORD-CODE stopped using issue_filings_changed.
-- squawk-ignore ban-drop-function
drop function public.issue_filings_changed();

-- legion-envoy-vRECORD-CODE stopped using delivery_forget_title_only_keys.
-- squawk-ignore ban-drop-function
drop function public.delivery_forget_title_only_keys();

-- legion-envoy-vRECORD-CODE stopped using delivery_pull_requests_changed.
-- squawk-ignore ban-drop-function
drop function public.delivery_pull_requests_changed();

-- legion-envoy-vRECORD-CODE stopped using delivery_mirror_attribution.
-- squawk-ignore ban-drop-function
drop function public.delivery_mirror_attribution();

-- legion-envoy-vRECORD-CODE stopped using delivery_mirror_deploy.
-- squawk-ignore ban-drop-function
drop function public.delivery_mirror_deploy();

-- legion-envoy-vRECORD-CODE stopped using delivery_run_jobs_changed.
-- squawk-ignore ban-drop-function
drop function public.delivery_run_jobs_changed();

-- legion-envoy-vRECORD-CODE stopped using delivery_runs_changed.
-- squawk-ignore ban-drop-function
drop function public.delivery_runs_changed();

-- legion-envoy-vRECORD-CODE stopped using delivery_runs_invalidate_workflow_job_proof.
-- squawk-ignore ban-drop-function
drop function public.delivery_runs_invalidate_workflow_job_proof();

-- legion-envoy-vRECORD-CODE stopped using delivery_session_groups_changed.
-- squawk-ignore ban-drop-function
drop function public.delivery_session_groups_changed();

-- legion-envoy-vRECORD-CODE stopped using delivery_settings_changed.
-- squawk-ignore ban-drop-function
drop function public.delivery_settings_changed();

-- legion-envoy-vRECORD-CODE stopped using delivery_change_log.
-- squawk-ignore ban-drop-function
drop function public.delivery_change_log(text, text, text, text, timestamptz, timestamptz);

-- legion-envoy-vRECORD-CODE stopped using delivery_change_log_pending.
-- squawk-ignore ban-drop-function
drop function public.delivery_change_log_pending(text, text, text, text, timestamptz, timestamptz);

-- legion-envoy-vRECORD-CODE stopped using delivery_changes_drain.
-- squawk-ignore ban-drop-function
drop function public.delivery_changes_drain(integer);
