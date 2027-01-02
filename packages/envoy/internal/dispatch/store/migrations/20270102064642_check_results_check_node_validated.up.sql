-- 20270102064642_check_results_check_node_validated.up.sql
--
-- Every stored check result keeps to check_results_check_node (20270102064641): each row stored
-- before it names a document and no revision. So the check becomes valid.
--
-- It reads the heap once. Locks: SHARE UPDATE EXCLUSIVE on check_results for the scan; reads and
-- writes do not conflict with it. A rollback is an image rollback.
set local lock_timeout = '3s';

alter table public.check_results validate constraint check_results_check_node;
