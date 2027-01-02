-- 20270101190518_going_requests_lease_ends_at.up.sql
--
-- going_requests.lease_ends_at is the end of a short answer's lease after its server last renewed
-- it, and null until the first renewal. The first lease ends at the node's ends_at, the run's first
-- deadline, which going_requests.ends_at copies. A run is live while coalesce(lease_ends_at, the
-- node's ends_at) is ahead. A renewal writes this column alone, so the copy stays the graph's fact,
-- and a run that a release before this one started, with no lease_ends_at, ends at its node's ends_at.
--
-- Additive: a nullable column with no default rewrites no row, and the release before writes none.
set local lock_timeout = '500ms';
alter table going_requests add column lease_ends_at timestamptz;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (lease_ends_at) on going_requests to dispatch_reader;
  end if;
end
$$;
