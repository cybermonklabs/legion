-- 20270101052005_artifacts_role_check_validated.up.sql
--
-- Every stored document keeps to artifacts_role_check (20270101052004), since 20270101052003 stops where one does not. So
-- the check becomes valid: no later write of a stored row can meet a refusal of its role.
--
-- It reads the heap once: 278 MB on production on 1 January 2027.
--
-- Locks: SHARE UPDATE EXCLUSIVE on artifacts for the scan. Reads and writes do not conflict with it.
--
-- A rollback is an image rollback.
set local lock_timeout = '3s';

alter table public.artifacts validate constraint artifacts_role_check;
