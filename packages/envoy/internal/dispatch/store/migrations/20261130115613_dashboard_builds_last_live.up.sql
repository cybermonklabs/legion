-- replaces: 20261130115613_dashboard_builds_last_live.up.sql sha256:d80fabf7c2ed0b06bb96e73abf0ec764cd7733d0c37f100aba4a46ad579df934
-- replaces: 20261130115613_dashboard_builds_last_live.up.sql sha256:ac3a60ae36fcd6f122e3ffad619b8fd5b63d2b6d8586e32a80f68398d03c66c7
-- replaces: 20261130115613_dashboard_builds_last_live.up.sql sha256:5a23de3985606ee5f68637f416408bf4472c78421b31c5fbd581d69ddc812cb4
-- replaces: 20261130115613_dashboard_builds_last_live.up.sql sha256:78386febb20767451b3ee4c413081cbb443203ec629a27c02839376c4287b442
-- replaces: 20261130115613_dashboard_builds_last_live.up.sql sha256:c43ce968c1d93102f5d49ce2a23d38dcf2e0383ea4b66e8860035fbc4970a85e
-- replaces: 20261130115613_dashboard_builds_last_live.up.sql sha256:b90d85a59fd232c461159c708fe253b2888c0827a47dc26073db392a53a0d27f
alter table dashboard_builds add column last_live_at timestamptz;

create function dashboard_builds_last_live() returns trigger language plpgsql as $$
begin
  update dashboard_builds b set last_live_at = greatest(b.last_live_at, now())
  from (select distinct dashboard_build from gone where dashboard_build <> '') left_registry
  where b.build = left_registry.dashboard_build;
  return null;
end;
$$;

create trigger server_processes_last_live after delete on server_processes
  referencing old table as gone
  for each statement execute function dashboard_builds_last_live();

