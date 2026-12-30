-- Preserve the first push awaiting a readiness census and the push claimed by a running census.
-- A later push can become due while the claimed push remains owed until coverage completes.
-- The nullable columns allow old and new workers to overlap during deploy.

alter table merge_window_repositories
  add column github_readiness_push_at timestamptz,
  add column github_readiness_census_push_at timestamptz,
  add column github_readiness_census_failures bigint;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (github_readiness_push_at, github_readiness_census_push_at, github_readiness_census_failures)
      on merge_window_repositories to dispatch_reader;
  end if;
end
$$;
