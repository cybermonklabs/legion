-- 20270101052005_artifacts_role_check_validated.up.sql
--
-- Every stored document keeps to artifacts_role_check (20270101052004), so the check becomes valid: no later write of a
-- stored row can meet a refusal of its role.
--
-- It reads the heap once: 278 MB on production on 1 January 2027, where no row had another role. Elsewhere it fails where a
-- document of the role decisions has another slug than decisions-md, and the release before keeps serving. In one update,
-- set that document's role to null and, where it is an issue's decisions document, its slug to decisions-md. Then migrate
-- again.
--
-- Locks: SHARE UPDATE EXCLUSIVE on artifacts for the scan. Reads and writes do not conflict with it.
--
-- A rollback is an image rollback.
set local lock_timeout = '3s';

alter table public.artifacts validate constraint artifacts_role_check;
