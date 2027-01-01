-- 20261231220301_check_results_role_rule_validated.up.sql
--
-- Every stored check result keeps to check_results_role_check now, so the check becomes valid: no later write of a stored
-- row can meet a refusal of its role.
--
-- It reads the heap once and no TOAST. On production the same scan read 120,052 blocks, 938 MB, in 2.2 s, 0.4 s of it
-- waiting on disk, and found no row of 626,685 that the check refuses. Elsewhere it fails where such a row is stored, and
-- the release before keeps serving.
--
-- Locks: SHARE UPDATE EXCLUSIVE on check_results for the scan. Reads and writes do not conflict with it. ANALYZE and other
-- DDL wait for it, and a routine autovacuum skips the table meanwhile.
--
-- A rollback is an image rollback.
set local lock_timeout = '3s';

alter table public.check_results validate constraint check_results_role_check;
