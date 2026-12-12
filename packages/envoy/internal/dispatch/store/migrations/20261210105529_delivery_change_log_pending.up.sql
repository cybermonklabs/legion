-- replaces: 20261210105529_delivery_change_log_pending.up.sql sha256:b2a539b3f1ebdfe4cb42ea9a81260f8959d54c8ff531b7db69433c52118d074e
-- 20261210105529_delivery_change_log_pending.up.sql
--
-- The delivery intake's change rows go to the change log's outbox on this build's connections, so
-- no write of this build waits inside its transaction for the change log's lock (6900, 0).
--
-- Each delivery table's trigger (0100's delivery_pull_requests_changed, delivery_runs_changed,
-- delivery_run_jobs_changed and delivery_session_groups_changed) and the settings trigger
-- (0156's delivery_settings_changed) log a change through one shared function,
-- delivery_change_log. Until now that function took 6900 and inserted into delivery_changes. The
-- writers that fire those triggers are a pull request's, a run's and the settings' one-statement
-- writes, a run's jobs write, the issue.deployed marker, the unfetchable markers, the attribution
-- updates, the repository rename pass and the session-group writes. Each held 6900 from its
-- trigger to its commit, and waited for it inside its transaction while another session held it.
--
-- Every build's writes fire the same triggers, so the outbox cannot be chosen for one build by
-- changing a trigger. The function chooses by a session setting instead. A connection whose
-- dispatch.change_log is 'pending' records the change with delivery_change_log_pending
-- (20261117100001). That function inserts one pending row and notifies 'delivery_changes', which
-- Postgres delivers at the writer's commit, and it takes no lock. Every connection of this build
-- sends that setting in its startup message (store.ChangeLogSetting). Any other connection keeps
-- the body as 0100 wrote it, unchanged: the lock, the insert into delivery_changes and the notify.
-- The build before this one sends no such setting, so its writes keep the direct insert and its
-- wait, and a roll changes nothing for them. current_setting(..., true) answers null for a setting
-- no session has defined, so such a connection takes the old branch.
--
-- The drain (delivery_changes_drain, 20261127133240) moves these rows into delivery_changes as it
-- moves the Legion kinds' rows. It moves the same columns, kind, run_kind, repo, ref, t_old and
-- t_new, stamps at from the database clock under 6900, and notifies 'delivery_changes'. A pending
-- row's id is drawn at its insert, so seq follows the order the drains move rows in. Every seq is
-- still drawn under 6900, so no reader's cursor skips a row. The settings trigger's own notifies,
-- 'dispatch_delivery_settings' and 'delivery_freshness' (0156), are statements of the trigger and
-- not of this function, so they are unchanged.
--
-- delivery_changes_pending's kind check admitted the five Legion and eval kinds alone. It is
-- dropped by the name Postgres generated for the inline check, delivery_changes_pending_kind_check,
-- and added again under that name, admitting the ten kinds delivery_changes admits
-- (20261117100001). The new list admits every kind the old one did, so no stored row can fail it.
-- It is added `not valid`, as 20261117100001 adds the log's widened check: the add changes the
-- catalogue alone and still refuses every row written or updated after it. Nothing validates it
-- later, because there is nothing to validate. The build before this one writes none of the new
-- kinds into the outbox, so the widening is an expand step.
--
-- This migration locks delivery_changes_pending alone (ACCESS EXCLUSIVE, for the catalogue
-- change), for milliseconds (0073's reason). Replacing a function locks no table. It reads no row.
-- The check is replaced in the same transaction with a strict superset of its admitted kinds;
-- ACCESS EXCLUSIVE prevents other sessions from writing while the check is absent.
-- squawk-ignore ban-drop-constraint
alter table delivery_changes_pending drop constraint delivery_changes_pending_kind_check;
alter table delivery_changes_pending add constraint delivery_changes_pending_kind_check check (
  kind in ('pull_request', 'run', 'run_job', 'session_group', 'settings', 'issue_facts',
           'eval_readings', 'eval_versions', 'eval_days', 'issue_filings')
) not valid;

create or replace function delivery_change_log(p_kind text, p_run_kind text, p_repo text, p_ref text, p_old timestamptz, p_new timestamptz)
returns void language plpgsql as $$
begin
  if current_setting('dispatch.change_log', true) = 'pending' then
    perform delivery_change_log_pending(p_kind, p_run_kind, p_repo, p_ref, p_old, p_new);
    return;
  end if;
  perform pg_advisory_xact_lock(6900, 0);
  insert into delivery_changes (kind, run_kind, repo, ref, t_old, t_new)
    values (p_kind, p_run_kind, p_repo, p_ref, p_old, p_new);
  perform pg_notify('delivery_changes', '');
end $$;
