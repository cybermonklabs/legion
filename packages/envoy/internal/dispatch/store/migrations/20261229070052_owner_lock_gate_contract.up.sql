-- 20261229070052_owner_lock_gate_contract.up.sql
--
-- Drops the two functions and the table that 20261221082654_owner_lock_gate_retired kept for calls
-- of the public.owner_lock body that it replaced. public.owner_lock keeps its arguments and its
-- answer columns, and the triggers that refuse owner-lock protocol 0 stay.
--
-- A call of the replaced body runs on after the retirement commits, and still needs all three. So
-- before this migration takes a relation lock, the store drains a finite cohort of transactions
-- (awaitOwnerLockGateDrain in owner_lock_gate_contract.go). It uses the earliest recorded migration
-- transaction that started after retirement's transaction as a conservative commit bound, or its
-- own start when no such row exists. A transaction begun at or before that bound counts, and one
-- whose start PostgreSQL hides counts too. After five minutes it names what remains and applies
-- nothing. A visible transaction begun after the bound does not hold up an already upgraded database.
-- Only versions that run under the migration key supply that bound: they waited for the key that
-- retirement held until it committed. Deferred index versions take another key and are left out.
--
-- Locks: ACCESS EXCLUSIVE on owner_lock_legacy_mark, which no release from the rollback floor on
-- reads or writes. None on server_processes or dashboard_builds.
--
-- No .down.sql: no release from the rollback floor on, legion-envoy-v56.2.3, uses the three.
drop function public.owner_lock_fleet(double precision, double precision);
drop function public.owner_lock_fleet_read(double precision, double precision);
-- legion-envoy-v40.49.0 stopped using owner_lock_legacy_mark.
-- squawk-ignore ban-drop-table
drop table public.owner_lock_legacy_mark;
