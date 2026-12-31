-- Record an empty GitHub readiness census separately from complete coverage.
-- Keep the retry deadline for a failed census visible to all replicas.
-- Both nullable columns leave rows written by the previous release readable by either release.
-- Wake the backstop when a repository or a delivery gap is recorded.

alter table merge_window_repositories
  add column github_readiness_empty_at timestamptz,
  add column github_readiness_retry_at timestamptz;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (github_readiness_empty_at, github_readiness_retry_at)
      on merge_window_repositories to dispatch_reader;
  end if;
end
$$;

create function merge_window_readiness_backstop_notify() returns trigger language plpgsql as $$
begin
  perform pg_notify('dispatch_merge_window_readiness_backstop', '');
  return null;
end $$;

revoke execute on function merge_window_readiness_backstop_notify() from public;

create trigger merge_window_readiness_backstop_gap
  after insert on merge_window_event_gaps
  for each row execute function merge_window_readiness_backstop_notify();

create trigger merge_window_readiness_backstop_repository
  after insert on merge_window_repositories
  for each row execute function merge_window_readiness_backstop_notify();
