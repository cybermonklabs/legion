set local lock_timeout = '3s';

alter table merge_window_repositories add column verification_heads_recovered_at timestamptz;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (verification_heads_recovered_at) on merge_window_repositories to dispatch_reader;
  end if;
end
$$;
