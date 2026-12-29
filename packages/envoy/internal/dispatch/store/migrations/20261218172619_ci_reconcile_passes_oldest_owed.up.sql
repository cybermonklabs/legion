-- 20261218172619_ci_reconcile_passes_oldest_owed.up.sql
--
-- What a CI reconcile pass found owed a CI read, kept in its own row so every Dispatch process can
-- serve it: only the process holding the ci-reconcile lease runs the pass, and only it knows the
-- heads the pass waits on, so no other process can read the backlog from pull_request_heads alone.
-- Each process's database sampler (store.DBSampler) reads the three columns of the newest row whose
-- owed_read_at is set and serves envoy_dispatch_ci_oldest_unread_head_seconds and
-- envoy_dispatch_ci_unread_undated_heads from them.
--
--   owed_read_at          when the pass's read of the heads it owes a read answered (the
--                         database's now() of that statement, cireconcile's owedHeadsQuery); null
--                         where the pass ended before it read any head, a limit in force or a CI
--                         record writer it could not bind, so such a pass reads as not measured,
--                         never as nothing owed.
--   oldest_owed_event_at  the oldest event_at of the dated heads that read found owed; null where
--                         it found none dated.
--   owed_undated          how many heads that read found owed with no event_at, whose age is not
--                         known; 0 where it found none, null where the pass did not read.
--
-- The pass writes all three when it ends (cireconcile's updatePass), so a row still running holds
-- none of them. Nullable columns with no default: the alter writes no row, and the release before
-- this one, which names none of them in its insert, update, prune or reads, serves beside it
-- unchanged and leaves them null in the rows it writes (cmd/dispatch/README.md, "Database
-- migrations"). The runner's lock_timeout bounds the wait for the table's lock, which the alter
-- holds to its commit; the passes are the table's one writer, one row every five minutes.
alter table ci_reconcile_passes
    add column owed_read_at timestamptz,
    add column oldest_owed_event_at timestamptz,
    -- A count of the open pull requests' heads one pass's read owed, far inside a 32-bit integer,
    -- as the table's other counts (heads, heads_known) are.
    -- squawk-ignore prefer-bigint-over-int
    add column owed_undated integer;

-- A database that ran 20261224052013 before this file gets no grant of these columns from it. A new
-- database runs this file first, where the role can be absent.
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (oldest_owed_event_at, owed_read_at, owed_undated)
      on public.ci_reconcile_passes to dispatch_reader;
  end if;
end
$$;
