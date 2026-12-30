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
-- The first statement also guards older tools that read this SQL from an external directory:
-- retirement must be recorded, and either this transaction carries the Go drain's local attestation
-- or no other user transaction is open in this database. That observation waits for nothing.
--
-- Locks: ACCESS EXCLUSIVE on owner_lock_legacy_mark, which no release from the rollback floor on
-- reads or writes. None on server_processes or dashboard_builds.
--
-- No .down.sql: no release from the rollback floor on, legion-envoy-v56.2.3, uses the three.
do $owner_lock_gate_guard$
begin
  if not exists (select from public.schema_migrations where version = 20261221082654) then
    raise exception 'owner-lock gate removal requires recorded retirement 20261221082654'
      using errcode = '55000';
  end if;
  if pg_catalog.current_setting('dispatch.owner_lock_gate_drained', true) is distinct from 'on'
    and exists (
      select from pg_catalog.pg_locks l
      join pg_catalog.pg_stat_activity a on a.pid = l.pid
      where l.locktype = 'virtualxid' and l.mode = 'ExclusiveLock' and l.granted
        and l.pid <> pg_catalog.pg_backend_pid()
        and a.datname = pg_catalog.current_database() and a.usesysid is not null
    ) then
    raise exception 'owner-lock gate removal has no completed transaction drain and another user transaction is open'
      using errcode = '55000',
        hint = 'Use the current Dispatch migration runner, or let every other user transaction in this database finish before retrying.';
  end if;
end
$owner_lock_gate_guard$;

-- Called only by the owner_lock body that 20261221082654 replaced. No such call is left here: the store's drain waited for it, or the guard above found no other open transaction.
-- squawk-ignore ban-drop-function
drop function public.owner_lock_fleet(double precision, double precision);
-- Called only by owner_lock_fleet, dropped above.
-- squawk-ignore ban-drop-function
drop function public.owner_lock_fleet_read(double precision, double precision);
-- legion-envoy-v40.49.0 stopped using owner_lock_legacy_mark.
-- squawk-ignore ban-drop-table
drop table public.owner_lock_legacy_mark;
