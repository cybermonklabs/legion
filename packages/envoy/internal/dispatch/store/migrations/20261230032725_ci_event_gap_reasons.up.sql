-- ci_event_gaps.reason says who wrote a gap row and why: the CI intake writes the reason of its
-- finding (retention_prefix, consumer_recreated, oldest_uncommitted or stream_recreated), and
-- `envoy-dispatch ci-purge` writes ci_purge. A null reason is a row written before this column, by
-- the release before, or by hand.
-- The intake reads it (delivery's uncoveredCIGaps) to tell the row of a purge whose mark failed from
-- a marker row it closed itself, and an open marker row from an open row of a lost prefix.
-- The column is nullable with no default, so the statement rewrites no row; it takes ACCESS
-- EXCLUSIVE on ci_event_gaps for the catalog change alone. The release before writes no reason, and
-- the intake of this release reads such a row as it read every row before.
-- The read role dispatch_reader reads each column a migration grants it (20261227104800 and the
-- migrations before it); the reason is a word of the intake's or ci-purge's, no key or token, so it
-- is granted here, where a deployment has that role.
-- Rollback: run the .down.sql beside this file; dropping the column drops its grant.
alter table ci_event_gaps add column reason text;
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (reason) on public.ci_event_gaps to dispatch_reader;
end
$$;
