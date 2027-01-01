-- 20261231220300_check_results_older_than_role_rule.up.sql
--
-- 20261202192055 refuses the role controller for a check result. Its check is not valid, so a result that was stored
-- before kept that role. PostgreSQL applies the check to each later write of the row, whichever column it changes. So no
-- write of such a result went through any more, and the key fill stopped there. The check now takes that role from a
-- result that is older than 20261202192055. The row keeps its role, because a read at a past time takes the role from the
-- row as it stands.
--
-- Locks. The change takes ACCESS EXCLUSIVE on check_results until commit. It reads no row, because the check stays not
-- valid. Each read and write of the table waits behind it, so the wait for the lock ends after half a second: the runner
-- then tries again.
--
-- The release before stores no such result, so a rollback is an image rollback.
set local lock_timeout = '500ms';

alter table public.check_results
  -- squawk-ignore ban-drop-constraint
  drop constraint check_results_role_check,
  add constraint check_results_role_check
    check (role = '' or (role ~ '^[a-z][a-z0-9-]{0,31}$'
      and (role <> 'controller' or created_at < '2026-12-02 19:20:55+00'))) not valid;
