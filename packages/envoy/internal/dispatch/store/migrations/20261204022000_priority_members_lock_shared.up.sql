-- 20261204022000_priority_members_lock_shared.up.sql — priority_members_lock takes its one key,
-- (hashtext('dispatch-priority-members'), 0), in two modes.
--
-- A transaction that set dispatch.dependency_locks to 'tree' (set_config(..., true), which a
-- rollback to an earlier savepoint reverts and the next transaction on the connection never sees)
-- takes the key shared: a write of this build sets it once its dependency rounds hold the tree
-- lock of every tree its recompute reads, and only where its fleet read found no earlier build
-- live or arriving, so those tree locks order two such recomputes that share rows, and two of
-- them on unrelated trees do not wait on each other here. Every other caller takes the key
-- exclusively, as before: an earlier build's write, a write of this build beside an earlier build
-- (whose writes take no tree lock and can move an ancestor out of a tree the write holds), a
-- batch of the boot fill (store.FillPriorityMembers), cmd/dispatch-seed and SQL from outside the
-- server. A null or an empty setting is no marker.
--
-- Catalog-only: one create or replace function, so the pre-deploy census reads, rewrites and
-- refuses no row, and the migration locks no existing table.
set local lock_timeout = '500ms';

create or replace function priority_members_lock() returns void language plpgsql as $$
begin
  if pg_catalog.current_setting('dispatch.dependency_locks', true) = 'tree' then
    perform pg_catalog.pg_advisory_xact_lock_shared(pg_catalog.hashtext('dispatch-priority-members'), 0);
  else
    perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-priority-members'), 0);
  end if;
end $$;
