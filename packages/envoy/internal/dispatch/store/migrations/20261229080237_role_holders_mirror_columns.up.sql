-- 20261229080237_role_holders_mirror_columns.up.sql — role holders keep their claims when only their keys change.
--
-- role_holders_mirror writes each saved row of issue_role_holders into issue_role_session_holders, and clears claim,
-- works_step and daemon_proven there, since an earlier build that saves a holder names none of them. An update that sets a
-- holder's key alone is no such save. So the trigger now runs only for an insert, a delete, or an update that names a
-- column which such a build sets.
--
-- The trigger's function stays as it is, and a rollback is an image rollback: the release before names every column that
-- it changes. daemon_proven of issue_role_holders is not in the list, since no build reads or writes it any more and a
-- trigger that names a column keeps a later release from dropping it. This waits at most half a second for the saves of
-- issue_role_holders, holds the next ones back until it commits, and lets every read go on.
set local lock_timeout = '500ms';

create or replace trigger role_holders_mirror
  after insert or update of issue_key, role, session, recorded_at or delete on public.issue_role_holders
  for each row execute function public.role_holders_mirror();
